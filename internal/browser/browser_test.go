package browser

import (
	"os/exec"
	"strings"
	"testing"
)

func TestOpen(t *testing.T) {
	oldGOOS, oldLook, oldStart := goos, lookPath, start
	t.Cleanup(func() { goos, lookPath, start = oldGOOS, oldLook, oldStart })
	lookPath = func(n string) (string, error) { return "/bin/" + n, nil }
	var ran []*exec.Cmd
	start = func(c *exec.Cmd) error { ran = append(ran, c); return nil }
	const url = "http://127.0.0.1:8484/?a=1&b=2"
	for os, want := range map[string]string{
		"windows": "/bin/rundll32 url.dll,FileProtocolHandler " + url,
		"darwin":  "/bin/open " + url,
		"linux":   "/bin/xdg-open " + url,
	} {
		goos, ran = os, nil
		if err := Open(url); err != nil {
			t.Fatal(err)
		}
		if got := ran[0].Path + " " + strings.Join(ran[0].Args[1:], " "); got != want {
			t.Errorf("%s: %s", os, got)
		}
	}
	if err := Open("file:///etc/passwd"); err == nil {
		t.Error("opened a file address")
	}
	lookPath = func(string) (string, error) { return "", exec.ErrNotFound }
	if err := Open(url); err == nil {
		t.Error("no browser, no error")
	}
}
