// Package browser opens a web address in the default browser.
package browser

import (
	"errors"
	"os/exec"
	"runtime"
	"strings"
)

// Variables so tests can see what would run without opening anything.
var (
	goos     = runtime.GOOS
	lookPath = exec.LookPath
	start    = func(c *exec.Cmd) error {
		if err := c.Start(); err != nil {
			return err
		}
		go func() { _ = c.Wait() }()
		return nil
	}
)

// Command is the program that would open url here, or nil.
func Command(url string) *exec.Cmd {
	var name string
	var args []string
	switch goos {
	case "windows":
		// Not "cmd /c start", which would read & and ^ in the address.
		name, args = "rundll32", []string{"url.dll,FileProtocolHandler", url}
	case "darwin":
		name, args = "open", []string{url}
	default:
		name, args = "xdg-open", []string{url}
	}
	p, err := lookPath(name)
	if err != nil {
		return nil
	}
	return exec.Command(p, args...)
}

// Open opens an http or https address in the default browser, without
// waiting for it.
func Open(url string) error {
	if !strings.HasPrefix(url, "http://") && !strings.HasPrefix(url, "https://") {
		return errors.New("not a web address: " + url)
	}
	c := Command(url)
	if c == nil {
		return errors.New("no browser to open here")
	}
	return start(c)
}
