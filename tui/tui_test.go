package tui

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/exp/teatest/v2"

	"github.com/philng/file-compare/engine"
	"github.com/philng/file-compare/internal/safety"
	"github.com/philng/file-compare/internal/settings"
)

func mk(t *testing.T, p string, n int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, bytes.Repeat([]byte("x"), n), 0o644); err != nil {
		t.Fatal(err)
	}
}

type fixture struct {
	o, n, out string
	store     *settings.Store
}

func setup(t *testing.T) fixture {
	base := t.TempDir()
	f := fixture{
		o: filepath.Join(base, "original"), n: filepath.Join(base, "new"), out: filepath.Join(base, "output"),
		store: &settings.Store{Path: filepath.Join(base, "config", "settings.json")},
	}
	mk(t, filepath.Join(f.o, "a.mp4"), 1000)
	mk(t, filepath.Join(f.n, "a.mkv"), 200) // AV1 kept
	mk(t, filepath.Join(f.o, "b.mkv"), 1000)
	mk(t, filepath.Join(f.n, "b.mkv"), 950) // original kept
	mk(t, filepath.Join(f.o, "c.mkv"), 10)  // missing AV1
	return f
}

func (f fixture) model() Model {
	return New(Config{Original: f.o, New: f.n, Output: f.out, Store: f.store, Options: engine.DefaultOptions()})
}

func key(s string) tea.KeyPressMsg {
	switch s {
	case "enter":
		return tea.KeyPressMsg{Code: tea.KeyEnter}
	case "esc":
		return tea.KeyPressMsg{Code: tea.KeyEscape}
	case "tab":
		return tea.KeyPressMsg{Code: tea.KeyTab}
	case "right":
		return tea.KeyPressMsg{Code: tea.KeyRight}
	case "left":
		return tea.KeyPressMsg{Code: tea.KeyLeft}
	case "up":
		return tea.KeyPressMsg{Code: tea.KeyUp}
	case "down":
		return tea.KeyPressMsg{Code: tea.KeyDown}
	case "space":
		return tea.KeyPressMsg{Code: tea.KeySpace, Text: " "}
	case "backspace":
		return tea.KeyPressMsg{Code: tea.KeyBackspace}
	case "ctrl+c":
		return tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}
	case "ctrl+t":
		return tea.KeyPressMsg{Code: 't', Mod: tea.ModCtrl}
	}
	r := []rune(s)[0]
	return tea.KeyPressMsg{Code: r, Text: s}
}

// press sends keys and runs the app's own commands synchronously (plan
// building and run events), feeding their messages back until things
// settle. Timer commands such as cursor blink are dropped. Quit stops it.
func press(t *testing.T, m tea.Model, keys ...string) (Model, bool) {
	t.Helper()
	quit := false
	for _, k := range keys {
		var cmd tea.Cmd
		m, cmd = m.Update(key(k))
		queue := []tea.Cmd{cmd}
		for len(queue) > 0 && !quit {
			c := queue[0]
			queue = queue[1:]
			if c == nil {
				continue
			}
			msg := runCmd(c, waitLimit(m.(Model)))
			switch msg := msg.(type) {
			case tea.QuitMsg:
				quit = true
			case tea.BatchMsg:
				queue = append(queue, msg...)
			case planMsg, eventMsg, doneMsg, encodePlanMsg, encodeEventMsg, encodeDoneMsg, estimateDoneMsg, toolsMsg, ffProgressMsg, ffDoneMsg, queuePlanMsg:
				var next tea.Cmd
				m, next = m.Update(msg)
				queue = append(queue, next)
			}
		}
	}
	return m.(Model), quit
}

// waitLimit is how long press waits for a command. While background work
// runs (scanning, moving, encoding, estimating) the next message can
// take a while on a slow machine, such as a Windows runner starting the fake
// ffmpeg many times; otherwise slow commands are timers and are dropped.
func waitLimit(m Model) time.Duration {
	switch m.step {
	case stepRunning, stepEncoding:
		return 2 * time.Minute
	case stepPreview:
		if m.plan == nil && m.planErr == nil {
			return 2 * time.Minute
		}
	case stepEncodeSetup:
		if m.enc.plan == nil && m.enc.planErr == nil || !m.enc.ff.checked || m.enc.ff.busy {
			return 2 * time.Minute
		}
	}
	return 2 * time.Second
}

// runCmd runs a command, giving up after limit (slow timer commands).
func runCmd(c tea.Cmd, limit time.Duration) tea.Msg {
	ch := make(chan tea.Msg, 1)
	go func() { ch <- c() }()
	select {
	case msg := <-ch:
		return msg
	case <-time.After(limit):
		return nil
	}
}

// screen is the rendered view without colours.
func screen(m Model) string { return ansi.Strip(m.render()) }

func TestFullRunMovesWinners(t *testing.T) {
	f := setup(t)
	m, _ := press(t, f.model(), "enter", "enter", "enter")
	if m.step != stepPreview || m.Plan() == nil {
		t.Fatalf("step %d, plan %v, err %v", m.step, m.Plan(), m.planErr)
	}
	s := screen(m)
	for _, want := range []string{"a.mp4", "b.mkv", "c.mkv", "AV1", "original", "missing AV1", "Pairs: 2", "Compression", "80.0%", "5.0%", "AV1 compression: 42.5%"} {
		if !strings.Contains(s, want) {
			t.Errorf("preview missing %q:\n%s", want, s)
		}
	}
	m, _ = press(t, m, "r")
	if !strings.Contains(screen(m), "y/n") {
		t.Fatal("no confirmation shown")
	}
	m, _ = press(t, m, "y")
	if m.step != stepDone {
		t.Fatalf("step %d", m.step)
	}
	if info, err := os.Stat(filepath.Join(f.out, "a.mkv")); err != nil || info.Size() != 200 {
		t.Error("AV1 file not moved")
	}
	if info, err := os.Stat(filepath.Join(f.out, "b.mkv")); err != nil || info.Size() != 1000 {
		t.Error("original not moved")
	}
	if _, err := os.Stat(filepath.Join(f.out, "c.mkv")); err == nil {
		t.Error("missing-AV1 file moved without include-missing")
	}
	s = screen(m)
	if !strings.Contains(s, "Done.") || !strings.Contains(s, "Moved 2 files") || !strings.Contains(s, "filecompare-report-") ||
		!strings.Contains(s, "Log:") || !strings.Contains(s, ".jsonl") {
		t.Errorf("done screen:\n%s", s)
	}
	if !strings.Contains(m.reportText(), "c.mkv") {
		t.Error("report view should list the missing file")
	}
	// Sources untouched.
	// Winners left their folders; the losing copies stayed.
	if _, err := os.Stat(filepath.Join(f.n, "a.mkv")); err == nil {
		t.Error("AV1 winner still in New")
	}
	if info, err := os.Stat(filepath.Join(f.n, "b.mkv")); err != nil || info.Size() != 950 {
		t.Error("losing AV1 copy changed")
	}
}

func TestLockedFolderStopsRunAndSaysWhy(t *testing.T) {
	f := setup(t)
	unlock, _, err := safety.Lock("filecompare encode", f.n)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	m, _ := press(t, f.model(), "enter", "enter", "enter", "r", "y")
	if m.step != stepDone {
		t.Fatalf("step %d", m.step)
	}
	if s := screen(m); !strings.Contains(s, "Stopped:") || !strings.Contains(s, "in use") {
		t.Errorf("done screen:\n%s", s)
	}
	if _, err := os.Stat(filepath.Join(f.n, "a.mkv")); err != nil {
		t.Error("moved despite the lock")
	}
}

func TestConfirmNoDoesNothing(t *testing.T) {
	f := setup(t)
	m, _ := press(t, f.model(), "enter", "enter", "enter", "r", "n")
	if m.step != stepPreview {
		t.Fatalf("step %d", m.step)
	}
	if _, err := os.Stat(f.out); err == nil {
		t.Error("output created after declining")
	}
}

func TestDryRunCopiesNothing(t *testing.T) {
	f := setup(t)
	m, _ := press(t, f.model(), "enter", "enter", "enter", "d")
	if m.step != stepDone || !strings.Contains(screen(m), "Dry run finished") || !strings.Contains(screen(m), "Would move 2 files") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	entries, _ := os.ReadDir(f.out)
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), "filecompare-dryrun-") {
			t.Errorf("dry run wrote %s", e.Name())
		}
	}
	// Back to preview rebuilds the plan.
	m, _ = press(t, m, "enter")
	if m.step != stepPreview || m.Plan() == nil || m.Plan().DryRun != true {
		t.Error("did not return to preview")
	}
}

func TestThresholdAndIncludeMissingSettings(t *testing.T) {
	f := setup(t)
	m, _ := press(t, f.model(), "enter", "enter", "enter")
	if engine.Summarize(m.Plan()).KeptOriginal != 1 {
		t.Fatal("expected b.mkv to keep the original at 15%")
	}
	if s := screen(m); !strings.Contains(s, "s settings") || strings.Contains(s, "threshold ·") {
		t.Errorf("preview help:\n%s", s)
	}
	// b: 1000 vs 950 is 5.3% larger; at 5% the AV1 file wins.
	m = gotoSetting(t, m, "Threshold")
	for i := 0; i < 10; i++ {
		m, _ = press(t, m, "-")
	}
	m, _ = press(t, m, "esc")
	if m.step != stepPreview || m.opts.ThresholdPercent != 5 || engine.Summarize(m.Plan()).KeptOriginal != 0 {
		t.Errorf("step %d threshold %g, summary %+v", m.step, m.opts.ThresholdPercent, engine.Summarize(m.Plan()))
	}
	m = gotoSetting(t, m, "Threshold")
	m, _ = press(t, m, "+")
	m = gotoSetting(t, m, "Originals with no AV1")
	m, _ = press(t, m, "enter", "esc")
	if m.opts.ThresholdPercent != 6 || !m.opts.IncludeMissing || m.Plan().Decisions[2].Winner == nil {
		t.Error("copy missing not applied")
	}
	saved, _ := f.store.Load()
	if saved.ThresholdPercent != 6 || !saved.IncludeMissing {
		t.Errorf("settings not saved: %+v", saved)
	}
}

func TestRemembersFolders(t *testing.T) {
	f := setup(t)
	press(t, f.model(), "enter", "enter", "enter")
	m := New(Config{Store: f.store})
	o, n, out := m.Dirs()
	if o != f.o || n != f.n || out != f.out {
		t.Errorf("got %s %s %s", o, n, out)
	}
	if got := m.picker.value(); got != f.o {
		t.Errorf("picker starts at %s", got)
	}
}

func TestPickerRejectsMissingFolderAndEscGoesBack(t *testing.T) {
	f := setup(t)
	m := New(Config{Original: filepath.Join(f.o, "nope"), Store: f.store})
	m, _ = press(t, m, "enter")
	if m.step != stepOriginal || !strings.Contains(screen(m), "Folder not found") {
		t.Fatalf("screen:\n%s", screen(m))
	}
	m.picker.setValue(f.o)
	m, _ = press(t, m, "enter")
	if m.step != stepNew {
		t.Fatal("did not advance")
	}
	m, _ = press(t, m, "esc")
	if m.step != stepOriginal {
		t.Fatal("esc did not go back")
	}
}

func TestOutputMayNotExistButSourceInsideIsAnError(t *testing.T) {
	f := setup(t)
	m := New(Config{Original: f.o, New: f.n, Output: filepath.Join(f.o, "inside"), Store: f.store})
	m, _ = press(t, m, "enter", "enter", "enter")
	if m.step != stepPreview || m.planErr == nil || !strings.Contains(screen(m), "Error:") {
		t.Fatalf("expected plan error, screen:\n%s", screen(m))
	}
	m, _ = press(t, m, "esc")
	if m.step != stepOutput {
		t.Error("esc should return to the output picker")
	}
}

func TestQuitKeys(t *testing.T) {
	f := setup(t)
	if _, quit := press(t, f.model(), "q"); quit {
		t.Error("q should type into the picker, not quit")
	}
	if _, quit := press(t, f.model(), "ctrl+c"); !quit {
		t.Error("ctrl+c should quit")
	}
	if _, quit := press(t, f.model(), "enter", "enter", "enter", "q"); !quit {
		t.Error("q should quit from preview")
	}
}

func TestWindowResize(t *testing.T) {
	f := setup(t)
	m, _ := press(t, f.model(), "enter", "enter", "enter")
	mm, _ := m.Update(tea.WindowSizeMsg{Width: 60, Height: 15})
	if s := mm.(Model).render(); !strings.Contains(s, "a.mp4") {
		t.Errorf("small window lost rows:\n%s", s)
	}
	if s := mm.(Model).render(); strings.Contains(s, "Compression") {
		t.Errorf("60 columns should drop Compression:\n%s", s)
	}
	// Keep says which copy stays, so there's no column repeating its size
	// (Kept) or the saving (Saved), at any width.
	for _, w := range []int{80, 140} {
		mm, _ := m.Update(tea.WindowSizeMsg{Width: w, Height: 30})
		s := mm.(Model).render()
		if !strings.Contains(s, "Compression") || !strings.Contains(s, "a.mp4") || !strings.Contains(s, "80.0%") {
			t.Errorf("%d columns should show Compression:\n%s", w, s)
		}
		if strings.Contains(s, "Kept") || strings.Contains(s, "Saved") {
			t.Errorf("%d columns should have no Kept or Saved column:\n%s", w, s)
		}
	}
}

// End to end through a real Bubble Tea program, in a roomy window and in
// the classic 80×24 terminal, where long paths wrap and rows run short.
func TestProgramEndToEnd(t *testing.T) {
	for _, size := range []struct{ w, h int }{{120, 40}, {80, 24}} {
		t.Run(fmt.Sprintf("%dx%d", size.w, size.h), func(t *testing.T) {
			f := setup(t)
			tm := teatest.NewTestModel(t, f.model(), teatest.WithInitialTermSize(size.w, size.h))
			teatest.WaitFor(t, tm.Output(), func(b []byte) bool { return bytes.Contains(b, []byte("Step 1 of 3")) },
				teatest.WithDuration(5*time.Second))
			for i := 0; i < 3; i++ {
				tm.Send(key("enter"))
			}
			teatest.WaitFor(t, tm.Output(), func(b []byte) bool { return bytes.Contains(b, []byte("dry run")) },
				teatest.WithDuration(5*time.Second))
			tm.Send(key("r"))
			tm.Send(key("y"))
			teatest.WaitFor(t, tm.Output(), func(b []byte) bool { return bytes.Contains(b, []byte("Done.")) },
				teatest.WithDuration(10*time.Second))
			tm.Send(key("q"))
			final := tm.FinalModel(t, teatest.WithFinalTimeout(5*time.Second)).(Model)
			if s := engine.Summarize(final.Plan()); s.Moved != 2 {
				t.Errorf("moved %d", s.Moved)
			}
		})
	}
}

func TestWarningsShownAndToggled(t *testing.T) {
	f := setup(t)
	if err := os.Symlink(filepath.Join(f.o, "a.mp4"), filepath.Join(f.n, "linked.mkv")); err != nil {
		t.Skip(err)
	}
	m, _ := press(t, f.model(), "enter", "enter", "enter")
	s := screen(m)
	if !strings.Contains(s, "1 item(s) were skipped while scanning") || !strings.Contains(s, "skipped items") {
		t.Fatalf("preview:\n%s", s)
	}
	m, _ = press(t, m, "w")
	if !m.showWarnings || !strings.Contains(screen(m), "Symlinked file skipped") {
		t.Fatalf("warnings view:\n%s", screen(m))
	}
	m, _ = press(t, m, "w")
	if m.showWarnings || !strings.Contains(screen(m), "a.mp4") {
		t.Error("w should toggle back to the table")
	}
	m, _ = press(t, m, "d")
	if !strings.Contains(m.reportText(), "Skipped while scanning, not compared (1)") {
		t.Errorf("results view:\n%s", m.reportText())
	}
}

func TestSummaryWrapsToWidth(t *testing.T) {
	if got := joinWrapped([]string{"aaa", "bb", "cccc"}, " · ", 9); got != "aaa · bb\ncccc" {
		t.Errorf("%q", got)
	}
	if got := joinWrapped([]string{"aaa", "bb"}, " · ", 0); got != "aaa · bb" {
		t.Errorf("no limit: %q", got)
	}
	f := setup(t)
	m, _ := press(t, f.model(), "enter", "enter", "enter")
	mm, _ := m.Update(tea.WindowSizeMsg{Width: 80, Height: 30})
	s := mm.(Model).render()
	if !strings.Contains(s, "Pairs: 2") || !strings.Contains(s, "saves ") {
		t.Errorf("summary cut short at 80 columns:\n%s", s)
	}
	for _, line := range strings.Split(summaryLine(engine.Summarize(m.Plan()), 80), "\n") {
		if w := lipgloss.Width(line); w > 80 {
			t.Errorf("summary line %d wide: %q", w, line)
		}
	}
}

// Lines wider than the terminal wrap instead of being cut off: the
// terminal doesn't wrap the app's screen (PowerShell showed it first).
func TestViewWrapsToTerminalWidth(t *testing.T) {
	long := keyStyle.Render("enter") + " " + dimStyle.Render(strings.Repeat("word ", 30))
	got := fitWidth("short\n"+long, 40)
	lines := strings.Split(got, "\n")
	if len(lines) < 4 || lines[0] != "short" {
		t.Fatalf("%q", got)
	}
	for _, l := range lines {
		if w := lipgloss.Width(l); w > 40 {
			t.Errorf("line %d cells wide: %q", w, l)
		}
	}
	if plain := ansi.Strip(strings.Join(lines[1:], " ")); strings.Count(plain, "word") != 30 || !strings.HasPrefix(plain, "enter word") {
		t.Errorf("text lost: %q", plain)
	}
	if fitWidth(long, 0) != long {
		t.Error("width 0 (unknown) changed the text")
	}

	// A real screen at 50 columns: every line fits.
	f := setup(t)
	m, _ := press(t, f.encodeModel(t), "enter", "enter", "enter", "e")
	model, _ := m.Update(tea.WindowSizeMsg{Width: 50, Height: 40})
	for _, l := range strings.Split(model.View().Content, "\n") {
		if w := lipgloss.Width(l); w > 50 {
			t.Errorf("encode screen line %d cells wide: %q", w, ansi.Strip(l))
		}
	}
}

// A narrow window wraps the reports' wide lines instead of cutting off
// their last columns (the encode report's notes).
func TestReportWrapsInNarrowWindow(t *testing.T) {
	f := setup(t)
	m := f.model()
	model, _ := m.Update(tea.WindowSizeMsg{Width: 60, Height: 40})
	m = model.(Model)
	m.report.SetContent("File  CRF  speed  VMAF  worst 5%  Size  of original  Note: over the time budget 1h23m")
	view := ansi.Strip(m.report.View())
	if !strings.Contains(strings.Join(strings.Fields(view), ""), "timebudget1h23m") {
		t.Errorf("note cut off:\n%s", view)
	}
}

// Lists show the facts first, in aligned columns, and the file name last.
func TestListsPutInfoBeforeNames(t *testing.T) {
	f := setup(t)
	m, _ := press(t, f.model(), "enter", "enter", "enter")
	for _, w := range []int{60, 80, 120} {
		mm, _ := m.Update(tea.WindowSizeMsg{Width: w, Height: 20})
		s := screen(mm.(Model))
		var header, row string
		for _, l := range strings.Split(s, "\n") {
			if strings.Contains(l, "Keep") && strings.Contains(l, "File") {
				header = l
			}
			if strings.Contains(l, "a.mp4") {
				row = l
			}
		}
		if strings.Index(header, "Keep") > strings.Index(header, "Original") || strings.Index(header, "File") < strings.Index(header, "AV1") ||
			!strings.HasPrefix(strings.TrimSpace(row), "AV1") || ansi.StringWidth(header) > w {
			t.Errorf("%d columns: header %q, row %q", w, header, row)
		}
	}
	// The fake ffmpeg, as the list only shows with a suitable one.
	m, _ = press(t, f.encodeModel(t), "enter", "enter", "enter", "e")
	rows := 0
	for _, l := range strings.Split(screen(m), "\n") {
		for name, want := range map[string]string{"c.mkv": "> [x] encode", "a.mp4": "skip"} {
			if strings.Contains(l, name) {
				rows++
				if !strings.HasPrefix(strings.TrimSpace(l), want) {
					t.Errorf("encode list: %q", l)
				}
			}
		}
	}
	if rows != 2 {
		t.Errorf("%d rows in the encode list:\n%s", rows, screen(m))
	}
}

// The header and the window title name the release.
func TestHeaderShowsVersion(t *testing.T) {
	f := setup(t)
	for _, tc := range []struct{ version, want string }{
		{"0.4.6", "filecompare v0.4.6"},
		{"dev", "filecompare dev"},
		{"", "filecompare"},
	} {
		m := New(Config{Store: f.store, Version: tc.version})
		if first := strings.SplitN(screen(m), "\n", 2)[0]; !strings.HasPrefix(first, tc.want+"  keep the smaller") {
			t.Errorf("%q: header %q", tc.version, first)
		}
		if got := m.View().WindowTitle; got != tc.want {
			t.Errorf("%q: window title %q", tc.version, got)
		}
	}
}

// In a narrow, short window the paths on the done screen wrap over several
// lines; the report shrinks so the heading and the key help stay on screen.
func TestDoneScreenFitsSmallWindow(t *testing.T) {
	f := setup(t)
	m, _ := press(t, f.model(), "enter", "enter", "enter", "r", "y")
	if m.step != stepDone {
		t.Fatalf("step %d", m.step)
	}
	for _, size := range []tea.WindowSizeMsg{{Width: 50, Height: 40}, {Width: 80, Height: 30}, {Width: 120, Height: 40}} {
		mm, _ := m.Update(size)
		s := ansi.Strip(mm.(Model).View().Content)
		if !strings.Contains(s, "Done.") || !strings.Contains(s, "quit") || strings.Contains(s, "lines hidden") {
			t.Errorf("%dx%d: heading or key help off screen:\n%s", size.Width, size.Height, s)
		}
	}
}
