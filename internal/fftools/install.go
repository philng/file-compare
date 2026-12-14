package fftools

import (
	"archive/tar"
	"archive/zip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/ulikunitz/xz"
)

// InstallOptions tune Install.
type InstallOptions struct {
	// From installs from archives already on disk instead of downloading
	// them; each is matched to the pin by its SHA-256.
	From []string
	// Client downloads the archive; nil means http.DefaultClient, which
	// honours HTTPS_PROXY.
	Client *http.Client
	// Progress, if set, is called as the download goes, with the bytes so
	// far and the total (-1 when the server doesn't say).
	Progress func(done, total int64)
	// Verify, if set, runs on the extracted programs before they are
	// marked installed. An error discards the install.
	Verify func(ctx context.Context, t Tools) error
}

// wanted are the files taken from a build's archive: the two programs and
// the licence, which the GPL asks to travel with them.
func wanted() []string { return []string{Exe("ffmpeg"), Exe("ffprobe"), "LICENSE.txt"} }

// Install downloads pin's archives (or reads opts.From), checks each
// SHA-256, extracts ffmpeg and ffprobe into Root()/pin.Name and makes that
// the installed copy. Nothing counts as installed until every step has
// worked, so an interrupted install leaves the previous one (or none) in
// use. Older builds are removed afterwards.
func Install(ctx context.Context, pin Pin, opts InstallOptions) (Tools, error) {
	root, err := Root()
	if err != nil {
		return Tools{}, fmt.Errorf("finding filecompare's data folder: %w", err)
	}
	if err := os.MkdirAll(root, 0o755); err != nil {
		return Tools{}, err
	}
	work, err := os.MkdirTemp(root, ".install-")
	if err != nil {
		return Tools{}, err
	}
	defer func() { _ = os.RemoveAll(work) }()

	sources, err := matchFrom(pin, opts.From)
	if err != nil {
		return Tools{}, err
	}
	pw := &progressWriter{total: totalSize(ctx, pin, sources, opts.Client), fn: opts.Progress}
	staged := filepath.Join(work, pin.Name)
	found := map[string]bool{}
	for i, a := range pin.Archives {
		archive := filepath.Join(work, fmt.Sprintf("archive%d.%s", i, a.Format))
		if err := fetch(ctx, a, sources[i], opts.Client, pw, archive); err != nil {
			return Tools{}, err
		}
		if err := extract(archive, a.Format, staged, found); err != nil {
			return Tools{}, fmt.Errorf("unpacking %s: %w", path.Base(a.URL), err)
		}
	}
	for _, p := range []string{Exe("ffmpeg"), Exe("ffprobe")} {
		if !found[p] {
			return Tools{}, fmt.Errorf("unpacking %s: the download has no %s", pin.Name, p)
		}
	}
	t := Tools{FFmpeg: filepath.Join(staged, Exe("ffmpeg")), FFprobe: filepath.Join(staged, Exe("ffprobe")), Source: SourceManaged}
	if opts.Verify != nil {
		if err := opts.Verify(ctx, t); err != nil {
			return Tools{}, fmt.Errorf("the downloaded ffmpeg failed its check: %w", err)
		}
	}

	dest := filepath.Join(root, pin.Name)
	if err := os.RemoveAll(dest); err != nil {
		return Tools{}, err
	}
	if err := os.Rename(staged, dest); err != nil {
		return Tools{}, err
	}
	if err := writeAtomic(filepath.Join(root, installedFile), []byte(pin.Name+"\n")); err != nil {
		return Tools{}, err
	}
	removeOthers(root, pin.Name)
	t.FFmpeg, t.FFprobe = filepath.Join(dest, Exe("ffmpeg")), filepath.Join(dest, Exe("ffprobe"))
	return t, nil
}

// matchFrom pairs local files with the pin's archives by their SHA-256.
// With no files, every archive is downloaded (empty names).
func matchFrom(pin Pin, from []string) ([]string, error) {
	sources := make([]string, len(pin.Archives))
	if len(from) == 0 {
		return sources, nil
	}
	for _, f := range from {
		sum, err := fileSHA256(f)
		if err != nil {
			return nil, err
		}
		matched := false
		for i, a := range pin.Archives {
			if strings.EqualFold(sum, a.SHA256) {
				sources[i], matched = f, true
			}
		}
		if !matched {
			return nil, fmt.Errorf("%s is not one of the expected files (SHA-256 %s); nothing was installed", f, sum)
		}
	}
	for i, a := range pin.Archives {
		if sources[i] == "" {
			return nil, fmt.Errorf("also give %s (download it from %s)", path.Base(a.URL), a.URL)
		}
	}
	return sources, nil
}

func fileSHA256(name string) (string, error) {
	f, err := os.Open(name)
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// totalSize is the bytes to fetch, for progress: file sizes, or the sizes
// the server reports. -1 when any is unknown.
func totalSize(ctx context.Context, pin Pin, sources []string, client *http.Client) int64 {
	if client == nil {
		client = http.DefaultClient
	}
	var total int64
	for i, a := range pin.Archives {
		if sources[i] != "" {
			st, err := os.Stat(sources[i])
			if err != nil {
				return -1
			}
			total += st.Size()
			continue
		}
		if len(pin.Archives) == 1 {
			return -1 // the GET's Content-Length is used instead
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodHead, a.URL, nil)
		if err != nil {
			return -1
		}
		resp, err := client.Do(req)
		if err != nil {
			return -1
		}
		_ = resp.Body.Close()
		if resp.StatusCode != http.StatusOK || resp.ContentLength <= 0 {
			return -1
		}
		total += resp.ContentLength
	}
	return total
}

// Remove deletes every installed build. Afterwards Resolve falls back to
// PATH.
func Remove() error {
	root, err := Root()
	if err != nil {
		return err
	}
	return os.RemoveAll(root)
}

// fetch copies an archive (from local file src, or downloaded when src is
// empty) to dst, hashing it on the way, and fails unless the hash matches.
func fetch(ctx context.Context, a Archive, src string, client *http.Client, pw *progressWriter, dst string) error {
	var r io.Reader
	if src != "" {
		f, err := os.Open(src)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		r = f
	} else {
		if client == nil {
			client = http.DefaultClient
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, a.URL, nil)
		if err != nil {
			return err
		}
		resp, err := client.Do(req)
		if err != nil {
			return fmt.Errorf("downloading ffmpeg: %w", err)
		}
		defer func() { _ = resp.Body.Close() }()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("downloading ffmpeg from %s: %s", a.URL, resp.Status)
		}
		if pw.total < 0 && resp.ContentLength > 0 && pw.done == 0 {
			pw.total = resp.ContentLength
		}
		r = resp.Body
	}
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	h := sha256.New()
	_, err = io.Copy(io.MultiWriter(out, h, pw), contextReader{ctx, r})
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("downloading ffmpeg: %w", err)
	}
	if got := hex.EncodeToString(h.Sum(nil)); !strings.EqualFold(got, a.SHA256) {
		return fmt.Errorf("%s is not the expected file (SHA-256 %s, expected %s); nothing was installed", path.Base(a.URL), got, a.SHA256)
	}
	return nil
}

type progressWriter struct {
	done, total int64
	fn          func(done, total int64)
}

func (p *progressWriter) Write(b []byte) (int, error) {
	p.done += int64(len(b))
	if p.fn != nil {
		p.fn(p.done, p.total)
	}
	return len(b), nil
}

// contextReader stops a copy when ctx is cancelled.
type contextReader struct {
	ctx context.Context
	r   io.Reader
}

func (c contextReader) Read(b []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(b)
}

// extract writes the wanted files from the archive, wherever they sit in
// it, flat into dir, and records them in found.
func extract(archive, format, dir string, found map[string]bool) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	want := map[string]bool{}
	for _, w := range wanted() {
		want[w] = true
	}
	write := func(name string, r io.Reader) error {
		base := path.Base(strings.ReplaceAll(name, `\`, "/"))
		if !want[base] || found[base] {
			return nil
		}
		found[base] = true
		f, err := os.OpenFile(filepath.Join(dir, base), os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o755)
		if err != nil {
			return err
		}
		if _, err := io.Copy(f, r); err != nil {
			_ = f.Close()
			return err
		}
		return f.Close()
	}
	switch format {
	case "zip":
		zr, err := zip.OpenReader(archive)
		if err != nil {
			return err
		}
		defer func() { _ = zr.Close() }()
		for _, f := range zr.File {
			if f.FileInfo().IsDir() {
				continue
			}
			rc, err := f.Open()
			if err != nil {
				return err
			}
			err = write(f.Name, rc)
			_ = rc.Close()
			if err != nil {
				return err
			}
		}
	case "tar.xz":
		f, err := os.Open(archive)
		if err != nil {
			return err
		}
		defer func() { _ = f.Close() }()
		// BtbN compresses with a 256 MiB dictionary (xz -9e); the
		// library's default limit is 128 MiB. The archive's hash was
		// checked first, so this can't be abused for memory.
		xr, err := xz.ReaderConfig{DictCap: 512 << 20}.NewReader(f)
		if err != nil {
			return err
		}
		tr := tar.NewReader(xr)
		for {
			h, err := tr.Next()
			if errors.Is(err, io.EOF) {
				break
			}
			if err != nil {
				return err
			}
			if h.Typeflag != tar.TypeReg {
				continue
			}
			if err := write(h.Name, tr); err != nil {
				return err
			}
		}
	default:
		return fmt.Errorf("unknown archive format %q", format)
	}
	return nil
}

func writeAtomic(name string, b []byte) error {
	tmp := name + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, name)
}

// removeOthers deletes builds other than keep. Errors are ignored: on
// Windows a build that is running can't be deleted, and it does no harm.
func removeOthers(root, keep string) {
	entries, err := os.ReadDir(root)
	if err != nil {
		return
	}
	for _, e := range entries {
		if e.IsDir() && e.Name() != keep && !strings.HasPrefix(e.Name(), ".") {
			_ = os.RemoveAll(filepath.Join(root, e.Name()))
		}
	}
}
