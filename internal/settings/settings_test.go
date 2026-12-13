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
	want := Settings{Original: "/a", New: "/b", Output: "/c", ThresholdPercent: 20, CopyMissing: true}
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
	t.Setenv("AV1COMPARE_CONFIG_DIR", "/tmp/x")
	if got := DefaultStore().Path; got != filepath.Join("/tmp/x", "settings.json") {
		t.Error(got)
	}
}
