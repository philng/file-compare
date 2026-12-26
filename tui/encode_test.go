package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/philng/file-compare/engine"
	"github.com/philng/file-compare/internal/fakeff"
	"github.com/philng/file-compare/internal/testenv"
)

// fakeFFmpeg is the fake ffmpeg/ffprobe (see internal/fakeff), built once.
var fakeFFmpeg string

func TestMain(m *testing.M) {
	// Long temp paths everywhere, as on Windows, so screens that show
	// paths are tested with paths that wrap.
	cleanup, err := testenv.LongTempDir()
	if err != nil {
		panic(err)
	}
	code := fakeff.MainWithBuild(m.Run, &fakeFFmpeg)
	cleanup()
	os.Exit(code)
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
	if !strings.Contains(s, "Dashboard file: ") {
		t.Errorf("no dashboard on the done screen:\n%s", s)
	}
	if !strings.Contains(m.encodeReportText(), "checked on every 11th frame") {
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

// gotoSetting opens the settings page (if needed) and moves to the row
// labelled label.
func gotoSetting(t *testing.T, m Model, label string) Model {
	t.Helper()
	if m.step != stepSettings {
		m, _ = press(t, m, "s")
	}
	for range settingRows {
		if settingRows[m.settingsRow].label == label {
			return m
		}
		m, _ = press(t, m, "down")
	}
	t.Fatalf("no setting %q", label)
	return m
}

// The encode screen keeps only actions; its settings are on the settings
// page, where each change is saved at once.
func TestEncodeSettingsPage(t *testing.T) {
	f := setup(t)
	m, _ := press(t, f.encodeModel(t), "enter", "enter", "enter", "e")
	if m.enc.preset != engine.PresetSmall || m.enc.opts.Preset != 4 || m.enc.opts.TargetVMAF != 93 || m.enc.opts.FilmGrain != 8 {
		t.Fatalf("defaults %+v", m.enc.opts)
	}
	s := screen(m)
	if !strings.Contains(s, "s settings") || strings.Contains(s, "preset ·") || strings.Contains(s, "batch ·") {
		t.Errorf("encode screen help:\n%s", s)
	}
	m, _ = press(t, m, "+", "p", "b") // no longer settings here
	if m.enc.opts.TargetVMAF != 93 || m.enc.preset != engine.PresetSmall || !m.enc.opts.Batch {
		t.Errorf("encode screen changed a setting: %+v", m.enc.opts)
	}

	m = gotoSetting(t, m, "VMAF target")
	if s := screen(m); !strings.Contains(s, "Settings") || !strings.Contains(s, "Worst 5% floor") || !strings.Contains(s, "Quality check") {
		t.Fatalf("settings page:\n%s", s)
	}
	m, _ = press(t, m, "right")
	if m.enc.opts.TargetVMAF != 93.5 {
		t.Errorf("vmaf %v", m.enc.opts.TargetVMAF)
	}
	m = gotoSetting(t, m, "Worst 5% floor")
	m, _ = press(t, m, "right") // floor up = margin down
	if m.enc.opts.LowVMAFMargin != 4.5 || !strings.Contains(screen(m), "89 (target − 4.5)") {
		t.Errorf("margin %v:\n%s", m.enc.opts.LowVMAFMargin, screen(m))
	}
	m = gotoSetting(t, m, "CRF cap")
	m, _ = press(t, m, "left")
	m = gotoSetting(t, m, "Time budget cap")
	m, _ = press(t, m, "left")
	m = gotoSetting(t, m, "Speed")
	m, _ = press(t, m, "right") // auto → 0, then up to 4
	m, _ = press(t, m, "right", "right", "right", "right")
	if !m.enc.opts.FixedSpeed || m.enc.opts.Preset != 4 {
		t.Errorf("speed %d fixed %v", m.enc.opts.Preset, m.enc.opts.FixedSpeed)
	}
	m = gotoSetting(t, m, "Film grain")
	for range 9 {
		m, _ = press(t, m, "left")
	}
	if m.enc.opts.FilmGrain != engine.FilmGrainKeep {
		t.Errorf("grain %d", m.enc.opts.FilmGrain)
	}
	m = gotoSetting(t, m, "Temporal filtering")
	m, _ = press(t, m, "enter")
	if m.enc.opts.TemporalFilter || !strings.Contains(screen(m), "off (keeping the real grain)") {
		t.Errorf("temporal filtering %v\n%s", m.enc.opts.TemporalFilter, screen(m))
	}
	m = gotoSetting(t, m, "Batch similar files")
	m, _ = press(t, m, "enter")
	m = gotoSetting(t, m, "Quality check")
	m, _ = press(t, m, "left")
	if m.enc.opts.Batch || m.enc.opts.CheckEvery != 10 {
		t.Errorf("batch %v check %d", m.enc.opts.Batch, m.enc.opts.CheckEvery)
	}
	m = gotoSetting(t, m, "Also score VMAF v1")
	m, _ = press(t, m, "enter")

	// Saved as changes from the preset, and restored.
	saved, _ := f.store.Load()
	c := saved.Encode
	if saved.EncodePreset != "small" || saved.EncodeTargetVMAF != 93.5 || c.LowVMAFMargin == nil || *c.LowVMAFMargin != 4.5 ||
		c.MaxCRF == nil || *c.MaxCRF != 54 || c.MaxEncodeRatio == nil || *c.MaxEncodeRatio != 3.5 || c.Speed == nil || *c.Speed != 4 ||
		c.FilmGrain == nil || *c.FilmGrain != engine.FilmGrainKeep || !c.BatchOff || c.CheckEvery == nil || *c.CheckEvery != 10 || c.CheckV1 == nil || !*c.CheckV1 ||
		c.TemporalFilter == nil || *c.TemporalFilter {
		t.Errorf("saved %+v %+v", saved, c)
	}
	m2 := f.encodeModel(t)
	if o := m2.enc.opts; o.TargetVMAF != 93.5 || o.LowVMAFMargin != 4.5 || o.MaxCRF != 54 || o.Preset != 4 || !o.FixedSpeed || o.Batch || o.CheckEvery != 10 || !o.CheckV1 {
		t.Errorf("restored %+v", o)
	}

	// The search off greys out its settings and enables the fixed CRF.
	m = gotoSetting(t, m, "Quality search")
	m, _ = press(t, m, "enter")
	m = gotoSetting(t, m, "VMAF target")
	m, _ = press(t, m, "right")
	if m.enc.opts.TargetVMAF != 0 || !strings.Contains(screen(m), "(quality search is off)") {
		t.Errorf("search off: %v\n%s", m.enc.opts.TargetVMAF, screen(m))
	}
	m = gotoSetting(t, m, "Fixed CRF")
	m, _ = press(t, m, "left")
	if m.enc.opts.CRF != 29 {
		t.Errorf("crf %d", m.enc.opts.CRF)
	}

	// A preset resets the settings to its own; d does the same.
	m = gotoSetting(t, m, "Preset")
	m, _ = press(t, m, "enter")
	if o := m.enc.opts; m.enc.preset != engine.PresetStrict || o.TargetVMAF != 94 || o.FixedSpeed || !o.Batch || o.CheckEvery != 11 || o.CheckV1 {
		t.Errorf("strict %+v", o)
	}
	m = gotoSetting(t, m, "Film grain")
	m, _ = press(t, m, "right", "d")
	if m.enc.opts.FilmGrain != 8 || m.enc.preset != engine.PresetStrict {
		t.Errorf("d: grain %d, preset %s", m.enc.opts.FilmGrain, m.enc.preset)
	}

	// esc goes back to the encode screen, with a fresh plan.
	m, _ = press(t, m, "esc")
	if m.step != stepEncodeSetup || m.enc.plan == nil || !strings.Contains(screen(m), "Preset: strict") {
		t.Errorf("back: step %d\n%s", m.step, screen(m))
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
	m, _ = press(t, m, "enter", "e")
	m = gotoSetting(t, m, "Quality search")
	m, _ = press(t, m, "enter", "esc", "enter")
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
	// The running encode says how to watch it live.
	if !strings.Contains(screen(m), "Dashboard: filecompare dashboard --serve") {
		t.Errorf("no live dashboard line:\n%s", screen(m))
	}
	// One stray key doesn't stop it: esc asks, anything but y carries on.
	m, _ = press(t, m, "esc")
	if m.enc.stopKey != "esc" || !strings.Contains(screen(m), "Stop encoding (esc pressed)?") {
		t.Fatalf("no question:\n%s", screen(m))
	}
	m, _ = press(t, m, "n")
	if m.enc.stopKey != "" || m.enc.stopped != "" {
		t.Fatalf("n stopped it: %q", m.enc.stopped)
	}
	m, _ = press(t, m, "ctrl+c", "x")
	if m.enc.stopKey != "" || m.enc.stopped != "" {
		t.Fatalf("ctrl+c, x stopped it: %q", m.enc.stopped)
	}
	m, _ = press(t, m, "esc", "y")
	for m.step == stepEncoding {
		var next = runCmd(cmd, time.Minute)
		if next == nil {
			t.Fatal("no message after cancel")
		}
		model, cmd = m.Update(next)
		m = model.(Model)
	}
	if !strings.Contains(screen(m), "Stopped (esc, then y, at ") {
		t.Errorf("screen:\n%s", screen(m))
	}
	if _, err := os.Stat(filepath.Join(f.n, "c.mkv")); err == nil {
		t.Error("cancelled file kept")
	}
	for _, j := range m.enc.plan.Jobs {
		if j.Status == engine.EncodeCancelled && strings.HasPrefix(j.Note, "Encode cancelled") && !strings.Contains(j.Note, "(stopped in the app: esc, then y, at ") {
			t.Errorf("note %q doesn't say why", j.Note)
		}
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
	if strings.Contains(screen(m), "Live dashboard") {
		t.Error("an estimate doesn't update the dashboard as it goes")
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
		!strings.Contains(s, "Search log: "+filepath.Join(f.n, "filecompare-search-")) ||
		!strings.Contains(s, "Dashboard file: "+filepath.Join(f.n, engine.DashboardFile)) {
		t.Fatalf("estimate: step %d, err %v\n%s", m.step, m.enc.estimateErr, s)
	}
	if m.enc.plan == nil || len(m.enc.plan.Queued()) != 2 {
		t.Errorf("plan not rebuilt: %+v", m.enc.plan)
	}
	// Each file to encode shows its own estimated time in the list, the
	// untested one too.
	tall, _ := m.Update(tea.WindowSizeMsg{Width: 200, Height: 80})
	s = screen(tall.(Model))
	for _, name := range []string{"c.mkv", "d.mkv"} {
		row := regexp.MustCompile(`(?m)^[> ] \[x\] encode +[0-9.]+ [KMG]?B +(<1 min|~[0-9hm ]+(min|m)) +` + regexp.QuoteMeta(name) + `$`)
		if !row.MatchString(s) {
			t.Errorf("no estimated time for %s:\n%s", name, s)
		}
	}
	// And the encoding screen shows the file in progress's.
	enc := m
	enc.step, enc.enc.current, enc.enc.index, enc.enc.total = stepEncoding, m.enc.plan.Queued()[0], 1, 2
	if s := screen(enc); !regexp.MustCompile(`1/2  [cd]\.mkv  .* · estimated (<1 min|~[0-9hm ]+(min|m)) to encode`).MatchString(s) {
		t.Errorf("no estimated time while encoding:\n%s", s)
	}
	if _, err := os.Stat(filepath.Join(f.n, "c.mkv")); err == nil {
		t.Error("estimate encoded a file")
	}
	// Another setting clears the estimate.
	m = gotoSetting(t, m, "Batch similar files")
	m, _ = press(t, m, "enter", "esc")
	if m.enc.estimate != nil || strings.Contains(screen(m), "Estimated for the whole folder") {
		t.Error("stale estimate kept")
	}
}

// With a long list and a small window, the start question is still the
// last line on screen, and the screen fits the window.
func TestEncodeConfirmVisibleWithManyFiles(t *testing.T) {
	f := setup(t)
	for i := range 150 {
		mk(t, filepath.Join(f.o, fmt.Sprintf("show%03d.mkv", i)), 100000)
	}
	m, _ := press(t, f.encodeModel(t), "enter", "enter", "enter", "e")
	for _, size := range []tea.WindowSizeMsg{{Width: 60, Height: 24}, {Width: 120, Height: 40}} {
		model, _ := m.Update(size)
		m = model.(Model)
		m, _ = press(t, m, "enter")
		lines := strings.Split(m.View().Content, "\n")
		if len(lines) > size.Height {
			t.Errorf("%dx%d: %d lines on screen", size.Width, size.Height, len(lines))
		}
		if last := strings.Join(lines[max(0, len(lines)-3):], " "); !strings.Contains(last, "y/n") {
			t.Errorf("%dx%d: question not at the bottom:\n%s", size.Width, size.Height, m.View().Content)
		}
		if !strings.Contains(m.View().Content, "more") {
			t.Errorf("%dx%d: list not shortened", size.Width, size.Height)
		}
		m, _ = press(t, m, "n")
	}
}

func TestFitHeightKeepsTheBottom(t *testing.T) {
	var lines []string
	for i := range 50 {
		lines = append(lines, fmt.Sprintf("line %d", i))
	}
	got := strings.Split(fitHeight(strings.Join(lines, "\n"), 0, 10), "\n")
	if len(got) != 10 || got[0] != "line 0" || got[1] != "line 1" || got[9] != "line 49" || !strings.Contains(got[2], "41 lines hidden") {
		t.Errorf("got %q", got)
	}
	if s := "a\nb"; fitHeight(s, 0, 10) != s {
		t.Error("short screen changed")
	}
	// In a narrow window the mark is cut to fit on one row.
	narrow := strings.Split(fitHeight(strings.Join(lines, "\n"), 30, 10), "\n")
	if len(narrow) != 10 || ansi.StringWidth(narrow[2]) > 30 || !strings.Contains(narrow[2], "41 lines hidden") {
		t.Errorf("narrow: %q", narrow)
	}
}

func TestEncodeDoneScreenFitsSmallWindow(t *testing.T) {
	f := setup(t)
	mk(t, filepath.Join(f.o, "c.mkv"), 100000)
	mk(t, filepath.Join(f.o, "d.mkv"), 100000)
	m, _ := press(t, f.encodeModel(t), "enter", "enter", "enter", "e", "enter", "y")
	if m.step != stepEncodeDone {
		t.Fatalf("step %d", m.step)
	}
	for _, size := range []tea.WindowSizeMsg{{Width: 40, Height: 40}, {Width: 60, Height: 30}, {Width: 120, Height: 40}} {
		mm, _ := m.Update(size)
		s := mm.(Model).View().Content
		if !strings.Contains(s, "Dashboard file:") || !strings.Contains(s, "quit") || strings.Contains(s, "lines hidden") {
			t.Errorf("%dx%d: paths or key help off screen:\n%s", size.Width, size.Height, s)
		}
	}
}
