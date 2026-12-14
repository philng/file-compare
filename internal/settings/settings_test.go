package settings

import (
	"os"
	"path/filepath"
	"testing"
)

func TestRoundTrip(t *testing.T) {
	s := &Store{Path: filepath.Join(t.TempDir(), "sub", "settings.json")}
	v, err := s.Load()
	if err != nil || v != (Settings{}) {
		t.Fatalf("empty load: %+v %v", v, err)
	}
	want := Settings{Original: "/a", New: "/b", Output: "/c", ThresholdPercent: 20, IncludeMissing: true}
	if err := s.Save(want); err != nil {
		t.Fatal(err)
	}
	got, err := s.Load()
	if err != nil || got != want {
		t.Fatalf("got %+v %v", got, err)
	}
}

func TestNilAndEmptyStore(t *testing.T) {
	var s *Store
	if _, err := s.Load(); err != nil {
		t.Error(err)
	}
	if err := (&Store{}).Save(Settings{Original: "x"}); err != nil {
		t.Error(err)
	}
}

func TestCorruptFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "settings.json")
	os.WriteFile(p, []byte("{nope"), 0o644)
	if _, err := (&Store{Path: p}).Load(); err == nil {
		t.Error("expected error")
	}
}

func TestDefaultStoreEnv(t *testing.T) {
	t.Setenv("FILECOMPARE_CONFIG_DIR", "/tmp/x")
	if got := DefaultStore().Path; got != filepath.Join("/tmp/x", "settings.json") {
		t.Error(got)
	}
}

func TestLegacySettingsAreRead(t *testing.T) {
	dir := t.TempDir()
	old := &Store{Path: filepath.Join(dir, "av1compare", "settings.json")}
	if err := old.Save(Settings{Original: "/old"}); err != nil {
		t.Fatal(err)
	}
	s := &Store{Path: filepath.Join(dir, "filecompare", "settings.json"), LegacyPath: old.Path}
	if v, _ := s.Load(); v.Original != "/old" {
		t.Errorf("legacy not read: %+v", v)
	}
	if err := s.Save(Settings{Original: "/new"}); err != nil {
		t.Fatal(err)
	}
	if v, _ := s.Load(); v.Original != "/new" {
		t.Errorf("new path not preferred: %+v", v)
	}
}

func TestDefaultStoreUsesNewNameWithLegacyFallback(t *testing.T) {
	t.Setenv("FILECOMPARE_CONFIG_DIR", "")
	s := DefaultStore()
	if s.Path != "" && (filepath.Base(filepath.Dir(s.Path)) != "filecompare" || filepath.Base(filepath.Dir(s.LegacyPath)) != "av1compare") {
		t.Errorf("paths %s %s", s.Path, s.LegacyPath)
	}
}
