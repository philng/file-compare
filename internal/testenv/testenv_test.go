package testenv

import (
	"os"
	"runtime"
	"strings"
	"testing"
)

func TestLongTempDir(t *testing.T) {
	before := os.TempDir()
	cleanup, err := LongTempDir()
	if err != nil {
		t.Fatal(err)
	}
	dir := os.TempDir()
	if runtime.GOOS == "windows" {
		if dir != before {
			t.Errorf("temp folder changed on Windows: %s", dir)
		}
	} else {
		if !strings.Contains(dir, longName) || len(dir) < 40 {
			t.Errorf("temp folder not long enough: %s", dir)
		}
		if st, err := os.Stat(dir); err != nil || !st.IsDir() {
			t.Errorf("temp folder missing: %v", err)
		}
	}
	cleanup()
	if got := os.TempDir(); got != before {
		t.Errorf("temp folder not restored: %s, want %s", got, before)
	}
	if runtime.GOOS != "windows" {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("long temp folder not removed: %v", err)
		}
	}
}
