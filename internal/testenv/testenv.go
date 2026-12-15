// Package testenv sets up the environment test binaries share.
package testenv

import (
	"os"
	"path/filepath"
	"runtime"
)

// longName pads the temp folder so paths on Linux and macOS are a little
// longer than on Windows CI, whose temp folder is C:\Users\RUNNER~1\AppData\Local\Temp
// (37 characters with the separator, against 5 for /tmp/).
const longName = "as-long-as-windows-temp"

// LongTempDir points the process's temp folder (and so t.TempDir) at a
// deeply nested folder, so screens that show paths are tested with paths
// long enough to wrap, as they do on Windows. Call it from TestMain before
// m.Run and call the returned function when done. On Windows it does
// nothing: its temp paths are long already.
func LongTempDir() (cleanup func(), err error) {
	if runtime.GOOS == "windows" {
		return func() {}, nil
	}
	root, err := os.MkdirTemp("", "filecompare-tests-")
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(root, longName)
	if err := os.Mkdir(dir, 0o755); err != nil {
		_ = os.RemoveAll(root)
		return nil, err
	}
	old, had := os.LookupEnv("TMPDIR")
	if err := os.Setenv("TMPDIR", dir); err != nil {
		_ = os.RemoveAll(root)
		return nil, err
	}
	return func() {
		if had {
			_ = os.Setenv("TMPDIR", old)
		} else {
			_ = os.Unsetenv("TMPDIR")
		}
		_ = os.RemoveAll(root)
	}, nil
}
