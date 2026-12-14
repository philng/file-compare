package fftools

import (
	"archive/tar"
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/ulikunitz/xz"
)

type entry struct{ name, body string }

func buildEntries(programs ...string) []entry {
	es := []entry{{"build/LICENSE.txt", "GPL"}, {"build/doc/faq.html", "<p>"}}
	for _, p := range programs {
		es = append(es, entry{"build/bin/" + Exe(p), "#!" + p})
	}
	return es
}

func tarXZ(t *testing.T, es []entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	xw, err := xz.NewWriter(&buf)
	if err != nil {
		t.Fatal(err)
	}
	tw := tar.NewWriter(xw)
	for _, e := range es {
		if err := tw.WriteHeader(&tar.Header{Name: e.name, Mode: 0o755, Size: int64(len(e.body)), Typeflag: tar.TypeReg}); err != nil {
			t.Fatal(err)
		}
		if _, err := tw.Write([]byte(e.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := xw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func zipped(t *testing.T, es []entry) []byte {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, e := range es {
		w, err := zw.Create(e.name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(e.body)); err != nil {
			t.Fatal(err)
		}
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func hash(b []byte) string {
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

// serve returns a pin for data served by a test server.
func serve(t *testing.T, name, format string, data []byte) Pin {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(data)
	}))
	t.Cleanup(srv.Close)
	return Pin{Name: name, URL: srv.URL + "/" + name + "." + format, SHA256: hash(data), Format: format}
}

func TestInstallTarXZ(t *testing.T) {
	data := t.TempDir()
	t.Setenv(EnvDataDir, data)
	old := filepath.Join(data, "ffmpeg", "old-build")
	if err := os.MkdirAll(old, 0o755); err != nil {
		t.Fatal(err)
	}
	pin := serve(t, "new-build", "tar.xz", tarXZ(t, buildEntries("ffmpeg", "ffprobe", "ffplay")))
	var calls int
	var lastDone, lastTotal int64
	verified := false
	got, err := Install(context.Background(), pin, InstallOptions{
		Progress: func(done, total int64) { calls++; lastDone, lastTotal = done, total },
		Verify: func(_ context.Context, tl Tools) error {
			verified = true
			if _, err := os.Stat(tl.FFmpeg); err != nil {
				t.Errorf("verify got a missing ffmpeg: %v", err)
			}
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !verified || calls == 0 || lastDone != lastTotal {
		t.Errorf("verified %v, progress calls %d (%d of %d)", verified, calls, lastDone, lastTotal)
	}
	m, name, ok := Managed()
	if !ok || name != "new-build" || m != got {
		t.Errorf("Managed = %+v %q %v; Install returned %+v", m, name, ok, got)
	}
	dir := filepath.Join(data, "ffmpeg", "new-build")
	entries, _ := os.ReadDir(dir)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if want := []string{"LICENSE.txt", Exe("ffmpeg"), Exe("ffprobe")}; strings.Join(names, ",") != strings.Join(want, ",") {
		t.Errorf("installed files %v, want %v", names, want)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Error("old build not removed")
	}
	if rest, _ := filepath.Glob(filepath.Join(data, "ffmpeg", ".install-*")); len(rest) != 0 {
		t.Errorf("temp folders left: %v", rest)
	}
}

func TestInstallZipFromFile(t *testing.T) {
	t.Setenv(EnvDataDir, t.TempDir())
	b := zipped(t, buildEntries("ffmpeg", "ffprobe"))
	archive := filepath.Join(t.TempDir(), "build.zip")
	if err := os.WriteFile(archive, b, 0o644); err != nil {
		t.Fatal(err)
	}
	pin := Pin{Name: "zip-build", URL: "http://127.0.0.1:1/never-used.zip", SHA256: hash(b), Format: "zip"}
	if _, err := Install(context.Background(), pin, InstallOptions{From: archive}); err != nil {
		t.Fatal(err)
	}
	if _, name, ok := Managed(); !ok || name != "zip-build" {
		t.Errorf("not installed: %q %v", name, ok)
	}
}

// failures must leave the earlier install in use and nothing half-done.
func TestInstallFailuresKeepThePreviousInstall(t *testing.T) {
	good := tarXZ(t, buildEntries("ffmpeg", "ffprobe"))
	cases := map[string]func(t *testing.T) (Pin, InstallOptions){
		"checksum mismatch": func(t *testing.T) (Pin, InstallOptions) {
			p := serve(t, "bad", "tar.xz", good)
			p.SHA256 = strings.Repeat("0", 64)
			return p, InstallOptions{}
		},
		"no ffprobe": func(t *testing.T) (Pin, InstallOptions) {
			return serve(t, "bad", "tar.xz", tarXZ(t, buildEntries("ffmpeg"))), InstallOptions{}
		},
		"verify fails": func(t *testing.T) (Pin, InstallOptions) {
			return serve(t, "bad", "tar.xz", good), InstallOptions{Verify: func(context.Context, Tools) error { return errors.New("no libvmaf") }}
		},
		"not found": func(t *testing.T) (Pin, InstallOptions) {
			srv := httptest.NewServer(http.NotFoundHandler())
			t.Cleanup(srv.Close)
			return Pin{Name: "bad", URL: srv.URL + "/x.tar.xz", SHA256: hash(good), Format: "tar.xz"}, InstallOptions{}
		},
		"connection dropped": func(t *testing.T) (Pin, InstallOptions) {
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Length", "100000")
				_, _ = w.Write(good[:len(good)/2])
				w.(http.Flusher).Flush()
				conn, _, err := w.(http.Hijacker).Hijack()
				if err == nil {
					conn.Close()
				}
			}))
			t.Cleanup(srv.Close)
			return Pin{Name: "bad", URL: srv.URL + "/x.tar.xz", SHA256: hash(good), Format: "tar.xz"}, InstallOptions{}
		},
		"not an archive": func(t *testing.T) (Pin, InstallOptions) {
			return serve(t, "bad", "tar.xz", []byte("<html>rate limited</html>")), InstallOptions{}
		},
	}
	for name, setup := range cases {
		t.Run(name, func(t *testing.T) {
			dir := install(t, "previous", "ffmpeg", "ffprobe")
			pin, opts := setup(t)
			if _, err := Install(context.Background(), pin, opts); err == nil {
				t.Fatal("no error")
			}
			if m, n, ok := Managed(); !ok || n != "previous" || m.FFmpeg != filepath.Join(dir, Exe("ffmpeg")) {
				t.Errorf("previous install not kept: %+v %q %v", m, n, ok)
			}
			root := filepath.Dir(dir)
			entries, _ := os.ReadDir(root)
			for _, e := range entries {
				if e.Name() != "previous" && e.Name() != "installed" {
					t.Errorf("left behind: %s", e.Name())
				}
			}
		})
	}
}

func TestInstallCancelled(t *testing.T) {
	t.Setenv(EnvDataDir, t.TempDir())
	pin := serve(t, "b", "tar.xz", tarXZ(t, buildEntries("ffmpeg", "ffprobe")))
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := Install(ctx, pin, InstallOptions{}); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v", err)
	}
	if _, _, ok := Managed(); ok {
		t.Error("installed after cancel")
	}
}

func TestRemove(t *testing.T) {
	install(t, "b", "ffmpeg", "ffprobe")
	if err := Remove(); err != nil {
		t.Fatal(err)
	}
	if _, _, ok := Managed(); ok {
		t.Error("still installed")
	}
	if got := Resolve("", ""); got.Source != SourcePath {
		t.Errorf("Resolve after remove: %+v", got)
	}
}

// The ffmpeg users install must be the one CI tests with.
func TestPinsMatchMiseToml(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "mise.toml"))
	if err != nil {
		t.Fatal(err)
	}
	section := string(b)[strings.Index(string(b), `[tools."github:BtbN/FFmpeg-Builds"]`):]
	m := regexp.MustCompile(`version = "([^"]+)"`).FindStringSubmatch(section)
	if m == nil || m[1] != BuildTag {
		t.Errorf("mise.toml pins %v, pins.go pins %s", m, BuildTag)
	}
	patterns := map[string]string{}
	for _, pm := range regexp.MustCompile(`(?m)^([a-z0-9-]+) = \{ asset_pattern = "([^"]+)" \}`).FindAllStringSubmatch(section, -1) {
		patterns[pm[1]] = pm[2]
	}
	for misePlatform, goPlatform := range map[string]string{"linux-x64": "linux/amd64", "linux-arm64": "linux/arm64", "windows-x64": "windows/amd64"} {
		p := pins[goPlatform]
		asset := filepath.Base(p.URL)
		if ok, _ := filepath.Match(patterns[misePlatform], asset); !ok {
			t.Errorf("%s: asset %s doesn't match mise.toml's %q", goPlatform, asset, patterns[misePlatform])
		}
	}
	for plat, p := range pins {
		if !regexp.MustCompile(`^[0-9a-f]{64}$`).MatchString(p.SHA256) || !strings.HasPrefix(p.URL, "https://github.com/BtbN/FFmpeg-Builds/releases/download/"+BuildTag+"/") ||
			!strings.HasSuffix(p.URL, "/"+p.Name+"."+p.Format) {
			t.Errorf("%s: bad pin %+v", plat, p)
		}
	}
	for _, plat := range []string{"linux/amd64", "linux/arm64", "windows/amd64", "windows/arm64"} {
		goos, goarch, _ := strings.Cut(plat, "/")
		if _, ok := PinFor(goos, goarch); !ok {
			t.Errorf("no pin for %s", plat)
		}
	}
	if _, ok := PinFor("darwin", "arm64"); ok {
		t.Error("macOS has a pin; update UnsupportedHint")
	}
}
