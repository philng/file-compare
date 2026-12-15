package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/philng/file-compare/engine"
	"github.com/philng/file-compare/internal/fakeff"
)

// fakeFFmpeg is the fake ffmpeg/ffprobe (see internal/fakeff), built once.
var fakeFFmpeg string

func TestMain(m *testing.M) {
	os.Exit(fakeff.MainWithBuild(m.Run, &fakeFFmpeg))
}

func (f fixture) encodeModel(t *testing.T) Model {
	t.Helper()
	exe := fakeFFmpeg
	t.Setenv(fakeff.EnvEnable, "1")
	t.Setenv(fakeff.EnvLog, filepath.Join(t.TempDir(), "ff.log"))
	return New(Config{Original: f.o, New: f.n, Output: f.out, Store: f.store, Options: engine.DefaultOptions(),
		// The test files are tiny: don't skip them as small or lean.
		Encode: engine.EncodeOptions{FFmpeg: exe, FFprobe: exe, MinSizeBytes: -1, LeanBitsPerPixel: -1}})
}

func TestEncodeScreenEncodesMissingFiles(t *testing.T) {
	f := setup(t)
	mk(t, filepath.Join(f.o, "c.mkv"), 100000)
	mk(t, filepath.Join(f.o, "d.mkv"), 100000)
	m, _ := press(t, f.encodeModel(t), "enter", "enter", "enter")
	if !strings.Contains(screen(m), "encode missing AV1") {
		t.Errorf("preview does not offer encoding:\n%s", screen(m))
	}
	m, _ = press(t, m, "e")
	if m.step != stepEncodeSetup || m.enc.plan == nil {
		t.Fatalf("step %d, err %v", m.step, m.enc.planErr)
	}
	s := screen(m)
	for _, want := range []string{"To encode: ", "c.mkv", "d.mkv", "skip", "Already done", "Preset: ", "small", "VMAF 93"} {
		if !strings.Contains(s, want) {
			t.Errorf("setup missing %q:\n%s", want, s)
		}
	}
	if n := len(m.enc.plan.Queued()); n != 2 {
		t.Fatalf("queued %d", n)
	}
	m, _ = press(t, m, "enter")
	if !strings.Contains(screen(m), "y/n") {
		t.Fatal("no confirmation")
	}
	m, _ = press(t, m, "y")
	if m.step != stepEncodeDone {
		t.Fatalf("step %d", m.step)
	}
	s = screen(m)
	if !strings.Contains(s, "Search log: ") {
		t.Errorf("no search log on the done screen:\n%s", s)
	}
	if !strings.Contains(m.encodeReportText(), "checked on every 5th frame") {
		t.Errorf("no quality check on the done screen:\n%s", m.encodeReportText())
	}
	if !strings.Contains(s, "Encoding finished.") || !strings.Contains(m.encodeReportText(), "d.mkv") || !strings.Contains(m.encodeReportText(), "VMAF") {
		t.Errorf("done screen:\n%s\n%s", s, m.encodeReportText())
	}
	for _, name := range []string{"c.mkv", "d.mkv"} {
		if _, err := os.Stat(filepath.Join(f.n, name)); err != nil {
			t.Errorf("%s not encoded", name)
		}
	}
	// enter goes on to the comparison, which now pairs them.
	m, _ = press(t, m, "enter")
	if m.step != stepPreview || m.Plan() == nil || engine.Summarize(m.Plan()).MissingNew != 0 {
		t.Errorf("step %d, plan %+v", m.step, m.Plan())
	}
}

func TestEncodeSettingsKeys(t *testing.T) {
	f := setup(t)
	m, _ := press(t, f.encodeModel(t), "enter", "enter", "enter", "e")
	if m.enc.preset != engine.PresetSmall || m.enc.opts.Preset != 6 || m.enc.opts.TargetVMAF != 93 || m.enc.opts.FilmGrain != 8 {
		t.Fatalf("defaults %+v", m.enc.opts)
	}
	m, _ = press(t, m, "+")
	if m.enc.opts.TargetVMAF != 93.5 {
		t.Errorf("vmaf %v", m.enc.opts.TargetVMAF)
	}
	m, _ = press(t, m, "s")
	if m.enc.opts.TargetVMAF != 0 || !strings.Contains(screen(m), "fixed CRF 30") {
		t.Errorf("search not off:\n%s", screen(m))
	}
	m, _ = press(t, m, "+") // better quality = lower CRF
	if m.enc.opts.CRF != 29 {
		t.Errorf("crf %d", m.enc.opts.CRF)
	}
	m, _ = press(t, m, "p") // switching preset keeps the search off
	if m.enc.preset != engine.PresetStrict || m.enc.opts.TargetVMAF != 0 || m.enc.opts.Preset != 6 {
		t.Errorf("strict %+v", m.enc.opts)
	}
	m, _ = press(t, m, "p") // and round to small
	if m.enc.preset != engine.PresetSmall || m.enc.opts.TargetVMAF != 0 {
		t.Errorf("after preset switch %+v", m.enc.opts)
	}
	m, _ = press(t, m, "p", "p") // strict, then small again
	m, _ = press(t, m, "b")
	if m.enc.opts.Batch {
		t.Error("batch not toggled")
	}

	// Choices are remembered.
	saved, _ := f.store.Load()
	if saved.EncodePreset != "small" || !saved.EncodeSearchOff {
		t.Errorf("saved %+v", saved)
	}
	m2 := f.encodeModel(t)
	if m2.enc.opts.TargetVMAF != 0 || m2.enc.preset != engine.PresetSmall {
		t.Errorf("restored %+v", m2.enc.opts)
	}

	m, _ = press(t, m, "esc")
	if m.step != stepPreview {
		t.Errorf("esc: step %d", m.step)
	}
}

func TestEncodeCancelAndErrors(t *testing.T) {
	f := setup(t)
	m, _ := press(t, f.encodeModel(t), "enter", "enter", "enter", "e")
	t.Setenv(fakeff.EnvNoSVT, "1")
	m, _ = press(t, m, "enter", "y")
	if m.step != stepEncodeDone || !strings.Contains(screen(m), "libsvtav1") {
		t.Errorf("missing encoder not reported:\n%s", screen(m))
	}
	if !strings.Contains(screen(m), "needs an ffmpeg") {
		t.Errorf("no hint on how to get ffmpeg:\n%s", screen(m))
	}

	// Cancelling marks the files stopped and leaves nothing behind.
	t.Setenv(fakeff.EnvNoSVT, "")
	t.Setenv(fakeff.EnvSlowMS, "3000")
	m, _ = press(t, m, "enter", "e", "s", "enter")
	model, cmd := m.Update(key("y"))
	m = model.(Model)
	if m.step != stepEncoding {
		t.Fatalf("step %d", m.step)
	}
	// Wait until ffmpeg is encoding the first file, then stop.
	for m.enc.current == nil {
		next := runCmd(cmd, time.Minute)
		if next == nil {
			t.Fatal("encode did not start")
		}
		model, cmd = m.Update(next)
		m = model.(Model)
	}
	m, _ = press(t, m, "esc")
	for m.step == stepEncoding {
		var next = runCmd(cmd, time.Minute)
		if next == nil {
			t.Fatal("no message after cancel")
		}
		model, cmd = m.Update(next)
		m = model.(Model)
	}
	if !strings.Contains(screen(m), "Stopped.") {
		t.Errorf("screen:\n%s", screen(m))
	}
	if _, err := os.Stat(filepath.Join(f.n, "c.mkv")); err == nil {
		t.Error("cancelled file kept")
	}
}

func TestEncodeUsesTheComparisonThreshold(t *testing.T) {
	f := setup(t)
	mk(t, filepath.Join(f.o, "c.mkv"), 100000)
	m0 := f.encodeModel(t)
	t.Setenv(fakeff.EnvVMAFBase, "101") // VMAF 93 at CRF 16: predicted margin 13.6%
	m0.opts.ThresholdPercent = 15
	m, _ := press(t, m0, "enter", "enter", "enter", "e", "enter", "y")
	if m.step != stepEncodeDone {
		t.Fatalf("step %d", m.step)
	}
	if r := m.encodeReportText(); !strings.Contains(r, "Not worth encoding") || !strings.Contains(r, "15% threshold") {
		t.Errorf("report:\n%s", r)
	}
	if s := screen(m); !strings.Contains(s, "1 not worth encoding") || !strings.Contains(s, "Report: ") {
		t.Errorf("done screen:\n%s", s)
	}
	if b, err := os.ReadFile(m.enc.htmlPath); err != nil || !strings.Contains(string(b), "Not worth encoding (1)") {
		t.Errorf("HTML report %q: %v", m.enc.htmlPath, err)
	}
	if _, err := os.Stat(filepath.Join(f.n, "c.mkv")); err == nil {
		t.Error("encoded a file that would lose")
	}

	m0.opts.ThresholdPercent = 5
	m, _ = press(t, m0, "enter", "enter", "enter", "e", "enter", "y")
	if _, err := os.Stat(filepath.Join(f.n, "c.mkv")); err != nil {
		t.Errorf("not encoded at a 5%% threshold:\n%s", m.encodeReportText())
	}
}

// t estimates the whole folder from one file per batch group, on the
// encoding screen with the search table, then shows the totals; v adds
// clips to watch.
func TestEncodeEstimateKeys(t *testing.T) {
	f := setup(t)
	mk(t, filepath.Join(f.o, "c.mkv"), 100000)
	mk(t, filepath.Join(f.o, "d.mkv"), 110000)
	m, _ := press(t, f.encodeModel(t), "enter", "enter", "enter", "e")
	if !strings.Contains(screen(m), "Press t to estimate") || !strings.Contains(screen(m), "clips to watch: off") {
		t.Fatalf("no estimate hint:\n%s", screen(m))
	}
	m, _ = press(t, m, "v")
	if !m.enc.clips || !strings.Contains(screen(m), "clips to watch: on") {
		t.Fatalf("clips not toggled:\n%s", screen(m))
	}
	model, cmd := m.Update(key("t"))
	m = model.(Model)
	if m.step != stepEncoding || !m.enc.estimating || !strings.Contains(screen(m), "Estimating the whole folder") {
		t.Fatalf("estimate not started: step %d\n%s", m.step, screen(m))
	}
	sawTable := false
	for m.enc.estimating {
		next := runCmd(cmd, time.Minute)
		if next == nil {
			t.Fatal("no message while estimating")
		}
		model, cmd = m.Update(next)
		m = model.(Model)
		if s := screen(m); strings.Contains(s, "worst 5%") && strings.Contains(s, "time/run") {
			sawTable = true
		}
	}
	if !sawTable {
		t.Error("search table not shown")
	}
	for cmd != nil { // the fresh plan
		next := runCmd(cmd, time.Minute)
		if next == nil {
			break
		}
		model, cmd = m.Update(next)
		m = model.(Model)
	}
	s := screen(m)
	if m.step != stepEncodeSetup || m.enc.estimateErr != nil || !strings.Contains(s, "Estimated for the whole folder") ||
		!strings.Contains(s, "from 1 tested files") || !strings.Contains(s, "Clips to watch: ") ||
		!strings.Contains(s, "time/run  file") || !strings.Contains(s, "  c.mkv") && !strings.Contains(s, "  d.mkv") ||
		!strings.Contains(s, "Search log: "+filepath.Join(f.n, "filecompare-search-")) {
		t.Fatalf("estimate: step %d, err %v\n%s", m.step, m.enc.estimateErr, s)
	}
	if m.enc.plan == nil || len(m.enc.plan.Queued()) != 2 {
		t.Errorf("plan not rebuilt: %+v", m.enc.plan)
	}
	if _, err := os.Stat(filepath.Join(f.n, "c.mkv")); err == nil {
		t.Error("estimate encoded a file")
	}
	// Another setting clears the estimate.
	m, _ = press(t, m, "b")
	if m.enc.estimate != nil || strings.Contains(screen(m), "Estimated for the whole folder") {
		t.Error("stale estimate kept")
	}
}
