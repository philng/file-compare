package tui

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
)

// The encode screens serve New's dashboard, show its address as a link,
// and open it with d, from the setup, the running and the done screens.
func TestDashboardLink(t *testing.T) {
	f := setup(t)
	mk(t, filepath.Join(f.o, "c.mkv"), 100000)
	const url = "http://127.0.0.1:8484/"
	var served []string
	var opened []string
	base := f.encodeModel(t)
	base.cfg.ServeDashboard = func(root string) (string, error) { served = append(served, root); return url, nil }
	base.cfg.OpenURL = func(u string) error { opened = append(opened, u); return nil }

	m, _ := press(t, base, "enter", "enter", "enter", "e")
	if len(served) != 1 || served[0] != f.n {
		t.Fatalf("served %v", served)
	}
	s := m.View().Content
	if !strings.Contains(screen(m), "Dashboard: "+url) || !strings.Contains(screen(m), "d open in the browser") {
		t.Errorf("setup screen:\n%s", screen(m))
	}
	// A terminal hyperlink (OSC 8) to the address.
	if !strings.Contains(s, "\x1b]8;") || !strings.Contains(s, url) {
		t.Errorf("no hyperlink in %q", s)
	}
	m, _ = press(t, m, "d")
	if len(opened) != 1 || opened[0] != url {
		t.Errorf("opened %v", opened)
	}
	// Running: d opens it, and doesn't stop anything.
	m.step, m.enc.cancel = stepEncoding, func(error) {}
	if !strings.Contains(screen(m), "Dashboard: "+url) {
		t.Errorf("running screen:\n%s", screen(m))
	}
	m, _ = press(t, m, "d")
	if len(opened) != 2 || m.enc.stopKey != "" {
		t.Errorf("running d: opened %v, stop %q", opened, m.enc.stopKey)
	}
	// Done screen.
	m.step = stepEncodeDone
	mm, _ := m.Update(tea.WindowSizeMsg{Width: 100, Height: 40})
	m = mm.(Model)
	if !strings.Contains(screen(m), "Dashboard: "+url) {
		t.Errorf("done screen:\n%s", screen(m))
	}
	// A browser that can't open says so.
	m.cfg.OpenURL = func(string) error { return errors.New("no browser to open here") }
	m, _ = press(t, m, "d")
	if !strings.Contains(screen(m), "Couldn't open the browser: no browser to open here") {
		t.Errorf("open error not shown:\n%s", screen(m))
	}
}

// When it can't be served, the screens say how to serve it by hand.
func TestDashboardLinkUnavailable(t *testing.T) {
	f := setup(t)
	mk(t, filepath.Join(f.o, "c.mkv"), 100000)
	base := f.encodeModel(t)
	base.cfg.ServeDashboard = func(string) (string, error) { return "", errors.New("port in use") }
	m, _ := press(t, base, "enter", "enter", "enter", "e")
	if s := screen(m); !strings.Contains(s, "Dashboard: filecompare dashboard --serve") || !strings.Contains(s, "Couldn't serve it here: port in use") {
		t.Errorf("fallback:\n%s", s)
	}
}
