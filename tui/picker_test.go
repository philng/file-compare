package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func pickerAt(t *testing.T, v string, mustExist bool) picker {
	t.Helper()
	p := newPicker("", mustExist)
	p.setValue(v)
	return p
}

func send(p picker, keys ...string) (picker, bool) {
	var ok bool
	for _, k := range keys {
		p, _, ok = p.update(key(k))
	}
	return p, ok
}

func tree(t *testing.T) string {
	root := t.TempDir()
	for _, d := range []string{"Movies", "Music", "Shows/S01", ".hidden"} {
		os.MkdirAll(filepath.Join(root, d), 0o755)
	}
	os.WriteFile(filepath.Join(root, "file.txt"), nil, 0o644)
	return root
}

func TestPickerListsOnlyVisibleFolders(t *testing.T) {
	root := tree(t)
	p := pickerAt(t, root+sep, true)
	if got := strings.Join(p.entries, ","); got != "Movies,Music,Shows" {
		t.Errorf("entries %s", got)
	}
}

func TestPickerTabCompletion(t *testing.T) {
	root := tree(t)
	p := pickerAt(t, filepath.Join(root, "m"), true) // case-insensitive prefix
	if len(p.entries) != 2 {
		t.Fatalf("entries %v", p.entries)
	}
	p, _ = send(p, "tab") // common prefix of Movies/Music is "M"
	if p.input.Value() != filepath.Join(root, "M") {
		t.Errorf("got %s", p.input.Value())
	}
	p.setValue(filepath.Join(root, "Sh"))
	p, _ = send(p, "tab")
	if p.input.Value() != filepath.Join(root, "Shows")+sep {
		t.Errorf("got %s", p.input.Value())
	}
	if strings.Join(p.entries, ",") != "S01" {
		t.Errorf("entries after completion %v", p.entries)
	}
}

func TestPickerArrowNavigation(t *testing.T) {
	root := tree(t)
	p := pickerAt(t, root+sep, true)
	p, _ = send(p, "down", "down", "right") // Shows
	if p.input.Value() != filepath.Join(root, "Shows")+sep {
		t.Fatalf("got %s", p.input.Value())
	}
	p, _ = send(p, "left")
	if p.value() != filepath.Clean(root) {
		t.Errorf("left went to %s", p.value())
	}
	p, _ = send(p, "up", "up", "up") // clamps at top
	if p.cursor != 0 {
		t.Errorf("cursor %d", p.cursor)
	}
}

func TestPickerTypingFilters(t *testing.T) {
	root := tree(t)
	p := pickerAt(t, root+sep, true)
	p, _ = send(p, "M", "u")
	if strings.Join(p.entries, ",") != "Music" {
		t.Errorf("entries %v", p.entries)
	}
	p, _ = send(p, "backspace", "backspace")
	if len(p.entries) != 3 {
		t.Errorf("entries %v", p.entries)
	}
}

func TestPickerValidation(t *testing.T) {
	root := tree(t)
	if _, ok := send(pickerAt(t, filepath.Join(root, "file.txt"), false), "enter"); ok {
		t.Error("file accepted as folder")
	}
	if _, ok := send(pickerAt(t, filepath.Join(root, "new-out"), false), "enter"); !ok {
		t.Error("output folder that does not exist yet should be allowed")
	}
	if _, ok := send(pickerAt(t, filepath.Join(root, "new-out"), true), "enter"); ok {
		t.Error("missing source folder accepted")
	}
	p, ok := send(pickerAt(t, root+sep, true), "enter")
	if !ok || p.value() != filepath.Clean(root) {
		t.Errorf("trailing separator not cleaned: %s", p.value())
	}
}

func TestExpandHome(t *testing.T) {
	home, err := os.UserHomeDir()
	if err != nil {
		t.Skip(err)
	}
	if got := expandHome("~" + sep + "x"); got != filepath.Join(home, "x") {
		t.Errorf("got %s", got)
	}
	if got := expandHome("/abs"); got != "/abs" {
		t.Errorf("got %s", got)
	}
}
