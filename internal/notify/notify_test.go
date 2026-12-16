package notify

import (
	"errors"
	"os/exec"
	"slices"
	"strings"
	"testing"
)

func fake(t *testing.T, os string, found bool) *[]*exec.Cmd {
	t.Helper()
	oldGOOS, oldLook, oldStart := goos, lookPath, start
	t.Cleanup(func() { goos, lookPath, start = oldGOOS, oldLook, oldStart })
	goos = os
	lookPath = func(name string) (string, error) {
		if !found {
			return "", exec.ErrNotFound
		}
		return "/bin/" + name, nil
	}
	var ran []*exec.Cmd
	start = func(c *exec.Cmd) error { ran = append(ran, c); return nil }
	return &ran
}

func hasEnv(c *exec.Cmd, kv string) bool { return slices.Contains(c.Env, kv) }

// The title and body only ever travel in the environment on Windows and
// macOS, so a file name can't become part of a script.
func TestCommands(t *testing.T) {
	const title, body = `Paused`, `after "x'; rm -rf /.mkv"`
	for _, tc := range []struct {
		os, prog string
		inArgs   bool
	}{{"windows", "powershell.exe", false}, {"darwin", "osascript", false}, {"linux", "notify-send", true}} {
		ran := fake(t, tc.os, true)
		if err := Send(title, body); err != nil {
			t.Fatal(err)
		}
		c := (*ran)[0]
		if !strings.HasSuffix(c.Path, tc.prog) || !hasEnv(c, envTitle+"="+title) || !hasEnv(c, envBody+"="+body) {
			t.Errorf("%s: %v env %v", tc.os, c.Args, c.Env[len(c.Env)-2:])
		}
		joined := strings.Join(c.Args, " ")
		if strings.Contains(joined, body) != tc.inArgs {
			t.Errorf("%s: body in the command line: %v", tc.os, c.Args)
		}
		if tc.inArgs && !slices.Contains(c.Args, "--") {
			t.Errorf("%s: no end of options before the text: %v", tc.os, c.Args)
		}
	}
	if !strings.Contains(windowsScript, "$env:"+envBody) || !strings.Contains(macScript, envBody) {
		t.Error("scripts don't read the text from the environment")
	}
}

func TestUnavailable(t *testing.T) {
	ran := fake(t, "linux", false)
	if err := Send("a", "b"); !errors.Is(err, ErrUnavailable) || len(*ran) != 0 {
		t.Errorf("headless: %v, ran %d", err, len(*ran))
	}
}
