package tui

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/philng/file-compare/engine"
)

func TestComparePresetsScreen(t *testing.T) {
	f := setup(t)
	mk(t, filepath.Join(f.o, "show", "e1.mkv"), 100000)
	mk(t, filepath.Join(f.o, "show", "e2.mkv"), 101000)
	mk(t, filepath.Join(f.o, "show", "e3.mkv"), 102000)
	m, _ := press(t, f.encodeModel(t), "enter", "enter", "enter", "e")
	if !strings.Contains(screen(m), "test presets") {
		t.Errorf("encode setup does not offer the preset test:\n%s", screen(m))
	}
	m, _ = press(t, m, "t")
	if m.step != stepPresetsSetup || m.pre.groups == nil {
		t.Fatalf("step %d, err %v", m.step, m.pre.groupErr)
	}
	gs := m.pre.groups
	s := screen(m)
	if len(gs) < 2 || !strings.Contains(s, "batch groups") || !strings.Contains(s, "[x] show/e2.mkv") {
		t.Fatalf("setup:\n%s", s)
	}
	// The show group is the biggest, so it's first; try another episode,
	// and leave every other group out.
	if gs[0].Key == "" || len(gs[0].Files) != 3 {
		t.Fatalf("first group %+v", gs[0])
	}
	m, _ = press(t, m, "right")
	if !strings.Contains(screen(m), "[x] show/e3.mkv") {
		t.Errorf("other file:\n%s", screen(m))
	}
	for i := 1; i < len(gs); i++ {
		m, _ = press(t, m, "down", " ")
	}
	if got := engine.PickedFiles(m.pre.groups); len(got) != 1 || !strings.HasSuffix(got[0], "e3.mkv") {
		t.Fatalf("picked %v\n%s", got, screen(m))
	}
	if !strings.Contains(screen(m), "not tested") {
		t.Errorf("untested groups not shown:\n%s", screen(m))
	}
	// Presets: fast and small by default; add strict, then take small out.
	if !strings.Contains(screen(m), "[x] fast") || !strings.Contains(screen(m), "[ ] strict") {
		t.Errorf("presets:\n%s", screen(m))
	}
	m, _ = press(t, m, "3", "2")
	if got := m.pre.presets; len(got) != 2 || got[0] != engine.PresetFast || got[1] != engine.PresetStrict {
		t.Errorf("presets %v", got)
	}
	m, _ = press(t, m, "enter")
	if !strings.Contains(screen(m), "Test 2 presets") {
		t.Fatal("no confirmation")
	}
	m, _ = press(t, m, "y")
	if m.step != stepPresetsDone {
		t.Fatalf("step %d\n%s", m.step, screen(m))
	}
	r := m.presetsReportText()
	for _, want := range []string{"Presets compared."} {
		if !strings.Contains(screen(m), want) {
			t.Errorf("done screen missing %q:\n%s", want, screen(m))
		}
	}
	for _, want := range []string{"show/e3.mkv", "fast", "strict", "Whole folder", "not included", m.clipsDir()} {
		if !strings.Contains(r, want) {
			t.Errorf("results missing %q:\n%s", want, r)
		}
	}
	if clips, _ := filepath.Glob(filepath.Join(f.n, engine.ClipsFolder, "e3-*.mkv")); len(clips) == 0 {
		t.Error("no clips saved")
	}
	// The whole-folder estimate comes first, above the tested files.
	if !strings.HasPrefix(r, "Whole folder") || strings.Index(r, "Tested files:") < strings.Index(r, "of encoding") {
		t.Errorf("whole-folder estimate not first:\n%s", r)
	}
	if strings.Contains(r, "small") {
		t.Errorf("small was taken out:\n%s", r)
	}
	// 3 picks strict and returns to the encode setup, whose scan ignores
	// the clips in New.
	m, _ = press(t, m, "3")
	if m.step != stepEncodeSetup || m.enc.preset != engine.PresetStrict || m.enc.plan == nil {
		t.Fatalf("step %d, preset %s", m.step, m.enc.preset)
	}
	// The encode screen shows the comparison's whole-folder estimate for
	// the chosen preset, and says when the preset wasn't compared.
	if s := screen(m); !strings.Contains(s, "Estimated for the whole folder: about") || !strings.Contains(s, "of encoding") {
		t.Errorf("no folder estimate on the encode screen:\n%s", s)
	}
	m, _ = press(t, m, "p") // fast, which was compared too
	if !strings.Contains(screen(m), "Estimated for the whole folder") {
		t.Errorf("no estimate for fast:\n%s", screen(m))
	}
	m, _ = press(t, m, "p") // small, which wasn't
	if !strings.Contains(screen(m), "No estimate for small") {
		t.Errorf("small:\n%s", screen(m))
	}
	for _, j := range m.enc.plan.Jobs {
		if strings.Contains(j.Note, engine.ClipsFolder) {
			t.Errorf("clips counted as encoded: %s", j.Note)
		}
	}
}

func TestComparePresetsScreenBackAndEmpty(t *testing.T) {
	f := setup(t)
	m, _ := press(t, f.encodeModel(t), "enter", "enter", "enter", "e", "t")
	m, _ = press(t, m, "esc")
	if m.step != stepEncodeSetup {
		t.Fatalf("esc: step %d", m.step)
	}
	// Nothing picked: enter does nothing.
	m, _ = press(t, m, "t")
	for range m.pre.groups {
		m, _ = press(t, m, " ", "down")
	}
	m, _ = press(t, m, "enter")
	if m.pre.confirm || m.step != stepPresetsSetup {
		t.Errorf("started with nothing picked")
	}
}
