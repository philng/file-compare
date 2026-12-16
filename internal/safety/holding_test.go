package safety

import (
	"path/filepath"
	"testing"
)

func TestHolding(t *testing.T) {
	dir := t.TempDir()
	if _, ok := Holding(dir); ok {
		t.Error("held with no lock")
	}
	unlock, _, err := Lock("filecompare encode", dir)
	if err != nil {
		t.Fatal(err)
	}
	if h, ok := Holding(dir); !ok || h.What != "filecompare encode" {
		t.Errorf("held %v by %+v", ok, h)
	}
	// Left by a run on this machine that has ended.
	origAlive := processAlive
	processAlive = func(int) bool { return false }
	if _, ok := Holding(dir); ok {
		t.Error("a dead run's lock counts as held")
	}
	processAlive = origAlive
	unlock()
	if _, ok := Holding(filepath.Join(dir)); ok {
		t.Error("held after unlock")
	}
}
