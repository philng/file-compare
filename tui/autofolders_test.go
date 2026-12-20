package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/philng/file-compare/internal/settings"
)

func TestAutoFoldersNames(t *testing.T) {
	o := filepath.Join("media", "Movies")
	enc, merged := AutoFolders(o + string(filepath.Separator))
	if enc != o+"-encoded" || merged != o+"-merged" {
		t.Errorf("got %s %s", enc, merged)
	}
}

// autoModel starts the app with only the Original folder known.
func autoModel(f fixture) Model {
	return New(Config{Original: f.o, Store: f.store})
}

func TestAutoFoldersCreatedFromOriginal(t *testing.T) {
	f := setup(t)
	m := autoModel(f)
	m, _ = press(t, m, "ctrl+t")
	if !m.autoFolders || m.step != stepOriginal {
		t.Fatalf("ctrl+t did not switch modes: auto=%v step=%v", m.autoFolders, m.step)
	}
	sc := screen(m)
	if !strings.Contains(sc, f.o+"-encoded") || !strings.Contains(sc, f.o+"-merged") || !strings.Contains(sc, "choose all 3 folders") {
		t.Fatalf("picker should show the folders it will make, screen:\n%s", sc)
	}
	m, _ = press(t, m, "enter")
	if m.step != stepPreview || m.planErr != nil || m.plan == nil {
		t.Fatalf("one enter should reach the preview, step=%v err=%v\n%s", m.step, m.planErr, screen(m))
	}
	o, n, out := m.Dirs()
	if o != f.o || n != f.o+"-encoded" || out != f.o+"-merged" {
		t.Errorf("dirs %s %s %s", o, n, out)
	}
	for _, d := range []string{n, out} {
		if info, err := os.Stat(d); err != nil || !info.IsDir() {
			t.Errorf("%s was not created: %v", d, err)
		}
	}
	// Everything in Original is missing its AV1 copy in the new, empty folder.
	if got := len(m.plan.Decisions); got != 3 {
		t.Errorf("plan has %d decisions, want 3", got)
	}
	// esc from the preview goes back to the only picker.
	m, _ = press(t, m, "esc")
	if m.step != stepOriginal {
		t.Errorf("esc went to step %v, want the Original picker", m.step)
	}
}

func TestAutoFoldersRememberedAndToggledBack(t *testing.T) {
	f := setup(t)
	press(t, autoModel(f), "ctrl+t", "enter")
	s, _ := f.store.Load()
	if !s.AutoFolders {
		t.Fatal("mode not saved")
	}
	m := New(Config{Store: f.store})
	if !m.autoFolders {
		t.Fatal("mode not restored")
	}
	m, _ = press(t, m, "ctrl+t")
	if m.autoFolders || !strings.Contains(screen(m), "Step 1 of 3") {
		t.Fatalf("ctrl+t should return to three pickers, screen:\n%s", screen(m))
	}
	m, _ = press(t, m, "enter")
	if m.step != stepNew {
		t.Fatalf("three-folder mode should go on to the New picker, step=%v", m.step)
	}
	// ctrl+t does nothing past the first picker.
	m, _ = press(t, m, "ctrl+t")
	if m.autoFolders {
		t.Error("ctrl+t toggled on the New picker")
	}
	if s, _ := f.store.Load(); s.AutoFolders {
		t.Error("three-folder mode not saved")
	}
}

func TestExplicitFoldersOverrideRememberedAutoMode(t *testing.T) {
	f := setup(t)
	if err := f.store.Save(settings.Settings{AutoFolders: true}); err != nil {
		t.Fatal(err)
	}
	if m := f.model(); m.autoFolders {
		t.Error("folders given on the command line should mean three folders")
	}
}

func TestAutoFoldersErrorWhenAFileIsInTheWay(t *testing.T) {
	f := setup(t)
	mk(t, f.o+"-encoded", 1)
	m, _ := press(t, autoModel(f), "ctrl+t", "enter")
	if m.step != stepOriginal || !strings.Contains(screen(m), "could not create") {
		t.Fatalf("expected an error on the picker, step=%v screen:\n%s", m.step, screen(m))
	}
	if _, err := os.Stat(f.o + "-merged"); err == nil {
		t.Error("Merged folder made although Encoded failed")
	}
}
