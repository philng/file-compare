//go:build windows

package engine

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// On Windows a pause at once can't be asked for, and one written by hand
// (or from another computer) waits for the file in progress.
func TestPauseNowOnWindows(t *testing.T) {
	dir := t.TempDir()
	if err := RequestPause(dir, PauseNow, "app"); !errors.Is(err, ErrPauseNowUnsupported) {
		t.Errorf("pause now: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, PauseFile), []byte(`{"mode":"now"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if req, _ := ReadPause(dir); req == nil || req.Mode != PauseAfterFile {
		t.Errorf("request %+v", req)
	}
}
