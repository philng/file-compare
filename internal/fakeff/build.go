package fakeff

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

// Build compiles the fake (cmd/fakeff) into dir and returns its path. Tests
// call it once from TestMain. It is a separate, plain binary rather than the
// test binary itself, so it starts quickly even when the tests run under
// the race detector.
func Build(dir string) (string, error) {
	exe := filepath.Join(dir, "fakeff")
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	goBin, err := exec.LookPath("go")
	if err != nil {
		goBin = filepath.Join(runtime.GOROOT(), "bin", "go")
	}
	cmd := exec.Command(goBin, "build", "-o", exe, "github.com/philng/file-compare/internal/fakeff/cmd/fakeff")
	cmd.Env = append(os.Environ(), "CGO_ENABLED=0")
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("building the fake ffmpeg: %v\n%s", err, out)
	}
	return exe, nil
}

// MainWithBuild builds the fake into a temporary folder, stores its path
// in *exe, runs the tests and cleans up. Use it as the body of TestMain.
func MainWithBuild(run func() int, exe *string) int {
	dir, err := os.MkdirTemp("", "fakeff-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer func() { _ = os.RemoveAll(dir) }()
	if *exe, err = Build(dir); err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	return run()
}
