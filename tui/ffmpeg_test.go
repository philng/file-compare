package tui

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/philng/file-compare/engine"
	"github.com/philng/file-compare/internal/fakeff"
	"github.com/philng/file-compare/internal/fftools"
)

// noFFmpegModel is the app with an ffmpeg that doesn't exist and the given
// way of getting one.
func (f fixture) noFFmpegModel(t *testing.T, setupFF SetupFFmpegFunc) Model {
	t.Helper()
	t.Setenv(fakeff.EnvEnable, "1")
	t.Setenv(fakeff.EnvLog, filepath.Join(t.TempDir(), "ff.log"))
	missing := filepath.Join(t.TempDir(), "no-ffmpeg")
	return New(Config{Original: f.o, New: f.n, Output: f.out, Store: f.store, Options: engine.DefaultOptions(),
		Encode: engine.EncodeOptions{FFmpeg: missing, FFprobe: missing, MinSizeBytes: -1, LeanBitsPerPixel: -1}, SetupFFmpeg: setupFF})
}

func TestEncodeScreenDownloadsFFmpeg(t *testing.T) {
	f := setup(t)
	mk(t, filepath.Join(f.o, "c.mkv"), 100000)
	called := 0
	m, _ := press(t, f.noFFmpegModel(t, func(ctx context.Context, progress func(done, total int64)) (fftools.Tools, error) {
		called++
		progress(30, 60)
		progress(60, 60)
		return fftools.Tools{FFmpeg: fakeFFmpeg, FFprobe: fakeFFmpeg, Source: fftools.SourceManaged}, nil
	}), "enter", "enter", "enter", "e")
	s := screen(m)
	if m.step != stepEncodeSetup || !strings.Contains(s, "Can't encode yet") || !strings.Contains(s, "Download a suitable ffmpeg") {
		t.Fatalf("no download offered:\n%s", s)
	}
	// Nothing can start without ffmpeg.
	m, _ = press(t, m, "enter", "t")
	if m.step != stepEncodeSetup || m.enc.confirm {
		t.Fatalf("started without ffmpeg: step %d, confirm %v", m.step, m.enc.confirm)
	}

	m, _ = press(t, m, "d")
	if called != 1 || m.enc.ff.busy || m.needsFFmpeg() {
		t.Fatalf("called %d, busy %v, err %v", called, m.enc.ff.busy, m.enc.ff.err)
	}
	if m.enc.opts.FFmpeg != fakeFFmpeg || m.cfg.Encode.FFmpeg != fakeFFmpeg {
		t.Errorf("new ffmpeg not used: %q", m.enc.opts.FFmpeg)
	}
	if s := screen(m); !strings.Contains(s, "To encode") {
		t.Fatalf("encode screen not back:\n%s", s)
	}
	m, _ = press(t, m, "enter", "y")
	if m.step != stepEncodeDone || m.enc.runErr != nil {
		t.Fatalf("step %d, err %v:\n%s", m.step, m.enc.runErr, screen(m))
	}
	if _, err := os.Stat(filepath.Join(f.n, "c.mkv")); err != nil {
		t.Errorf("not encoded with the downloaded ffmpeg: %v", err)
	}
}

func TestEncodeScreenFFmpegDownloadFails(t *testing.T) {
	f := setup(t)
	m, _ := press(t, f.noFFmpegModel(t, func(context.Context, func(int64, int64)) (fftools.Tools, error) {
		return fftools.Tools{}, errors.New("the ffmpeg archive is not the expected file")
	}), "enter", "enter", "enter", "e", "d")
	if s := screen(m); !strings.Contains(s, "Download failed") || !strings.Contains(s, "not the expected file") {
		t.Errorf("failure not shown:\n%s", s)
	}
	m, _ = press(t, m, "esc")
	if m.step != stepPreview {
		t.Errorf("esc: step %d", m.step)
	}
}

func TestEncodeScreenWithoutSetupShowsHint(t *testing.T) {
	f := setup(t)
	m, _ := press(t, f.noFFmpegModel(t, nil), "enter", "enter", "enter", "e", "d")
	s := screen(m)
	if !strings.Contains(s, "Can't encode yet") || strings.Contains(s, "Download a suitable") || !strings.Contains(s, "needs an ffmpeg") {
		t.Errorf("screen:\n%s", s)
	}
}

func TestEncodeScreenWithWorkingFFmpegOffersNothing(t *testing.T) {
	f := setup(t)
	m, _ := press(t, f.encodeModel(t), "enter", "enter", "enter", "e")
	if !m.enc.ff.checked || m.needsFFmpeg() || strings.Contains(screen(m), "Can't encode yet") {
		t.Errorf("checked %v, err %v:\n%s", m.enc.ff.checked, m.enc.ff.err, screen(m))
	}
}
