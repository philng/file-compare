package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"strings"

	"github.com/philng/file-compare/engine"
	"github.com/philng/file-compare/internal/fftools"
)

const setupUsage = `Usage: filecompare setup-ffmpeg [options]

Downloads a static ffmpeg and ffprobe with SVT-AV1 and VMAF (roughly 100 MB)
for filecompare to use, checks its SHA-256 and installs it in filecompare's
own data folder. Nothing is put on your PATH and no other ffmpeg is changed.
encode, compare-presets and the app use this copy unless --ffmpeg is given.
Works on Linux, Windows and macOS (x64 and ARM).

Options:
`

// pinOverride lets tests install from a local server.
var pinOverride *fftools.Pin

// verifyTools is the check every install must pass: SVT-AV1, VMAF and both
// VMAF models encode uses.
func verifyTools(ctx context.Context, t fftools.Tools) error {
	o := engine.DefaultEncodeOptions()
	o.FFmpeg, o.FFprobe = t.FFmpeg, t.FFprobe
	if err := engine.CheckTools(ctx, o); err != nil {
		return err
	}
	return engine.CheckVMAF(ctx, t.FFmpeg)
}

// fileList is a repeatable flag of file names.
type fileList []string

func (f *fileList) String() string     { return strings.Join(*f, ", ") }
func (f *fileList) Set(v string) error { *f = append(*f, v); return nil }

func runSetupFFmpeg(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("filecompare setup-ffmpeg", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprint(stderr, setupUsage)
		fs.PrintDefaults()
	}
	status := fs.Bool("status", false, "show which ffmpeg filecompare uses and whether it can encode")
	remove := fs.Bool("remove", false, "delete the copy setup-ffmpeg installed")
	var from fileList
	fs.Var(&from, "from", "install from this downloaded `archive` instead of downloading (repeat for each file; each must be an expected file)")
	force := fs.Bool("force", false, "download and install again even if already installed")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 0 {
		fs.Usage()
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	switch {
	case *status:
		return setupStatus(ctx, stdout)
	case *remove:
		if err := fftools.Remove(); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		fmt.Fprintln(stdout, "Removed filecompare's ffmpeg. "+fftools.Resolve("", "").Describe()+" will be used.")
		return 0
	}

	pin, ok := fftools.CurrentPin()
	if pinOverride != nil {
		pin, ok = *pinOverride, true
	}
	if !ok {
		fmt.Fprintln(stderr, fftools.UnsupportedHint())
		return 1
	}
	if t, name, ok := fftools.Managed(); ok && name == pin.Name && !*force {
		if err := verifyTools(ctx, t); err == nil {
			fmt.Fprintf(stdout, "Already installed: %s\n", t.FFmpeg)
			return 0
		}
	}

	live := interactive()
	if len(from) > 0 {
		fmt.Fprintf(stdout, "Installing ffmpeg from %s…\n", strings.Join(from, ", "))
	} else {
		fmt.Fprintf(stdout, "Downloading ffmpeg (%s) from:\n", pin.Name)
		for _, a := range pin.Archives {
			fmt.Fprintf(stdout, "  %s\n", a.URL)
		}
	}
	last := -1
	t, err := fftools.Install(ctx, pin, fftools.InstallOptions{
		From:   from,
		Verify: verifyTools,
		Progress: func(done, total int64) {
			if !live || total <= 0 {
				return
			}
			if pct := int(done * 100 / total); pct != last {
				last = pct
				fmt.Fprintf(stdout, "\r  %3d%%  %s of %s", pct, engine.HumanSize(done), engine.HumanSize(total))
			}
		},
	})
	if live && last >= 0 {
		fmt.Fprint(stdout, "\r\033[K")
	}
	if err != nil {
		if ctx.Err() != nil {
			fmt.Fprintln(stderr, "Stopped; nothing was installed.")
			return 130
		}
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	fmt.Fprintf(stdout, "Installed and checked (SVT-AV1 and VMAF work): %s\n", t.FFmpeg)
	fmt.Fprintln(stdout, "filecompare will use it from now on. It is not on your PATH, so other programs are unaffected.")
	fmt.Fprintf(stdout, "ffmpeg is GPL software; this build is by %s.\n", pin.Builder)
	return 0
}

func setupStatus(ctx context.Context, stdout io.Writer) int {
	t := fftools.Resolve("", "")
	path := t.FFmpeg
	if p, err := exec.LookPath(t.FFmpeg); err == nil {
		path = p
	}
	fmt.Fprintf(stdout, "Using:   %s\n", t.Describe())
	fmt.Fprintf(stdout, "ffmpeg:  %s\n", path)
	if out, err := exec.CommandContext(ctx, t.FFmpeg, "-version").Output(); err == nil {
		line, _, _ := strings.Cut(string(out), "\n")
		fmt.Fprintf(stdout, "Version: %s\n", strings.TrimSpace(line))
	}
	if err := verifyTools(ctx, t); err != nil {
		fmt.Fprintf(stdout, "Status:  can't encode: %v\n", err)
		if errors.Is(err, engine.ErrTools) {
			fmt.Fprintln(stdout, fftools.FixHint())
		}
		return 1
	}
	fmt.Fprintln(stdout, "Status:  ready (SVT-AV1 and VMAF work)")
	return 0
}
