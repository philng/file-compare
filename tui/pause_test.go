package tui

import (
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/philng/file-compare/engine"
	"github.com/philng/file-compare/internal/fakeff"
)

// p pauses after the file in progress: the screen says it's coming, then
// that it's paused (with a notification), and p again carries on.
func TestPauseAfterFileKey(t *testing.T) {
	f := setup(t)
	mk(t, filepath.Join(f.o, "c.mkv"), 100000)
	mk(t, filepath.Join(f.o, "d.mkv"), 100000)
	var notes []string
	old := notifySend
	notifySend = func(title, body string) error { notes = append(notes, title+": "+body); return nil }
	t.Cleanup(func() { notifySend = old })

	m, _ := press(t, f.encodeModel(t), "enter", "enter", "enter", "e")
	m = gotoSetting(t, m, "Quality search")
	m, _ = press(t, m, "enter", "esc", "enter")
	t.Setenv(fakeff.EnvSlowMS, "150")
	model, cmd := m.Update(key("y"))
	m = model.(Model)
	if m.step != stepEncoding {
		t.Fatalf("step %d\n%s", m.step, screen(m))
	}
	next := func() {
		t.Helper()
		msg := runCmd(cmd, time.Minute)
		if msg == nil {
			t.Fatal("encode stopped sending")
		}
		var model tea.Model
		model, cmd = m.Update(msg)
		m = model.(Model)
	}
	for m.enc.current == nil {
		next()
	}
	if !strings.Contains(screen(m), "p pause after this file") {
		t.Errorf("no pause key:\n%s", screen(m))
	}
	m, _ = press(t, m, "p")
	if req, _ := engine.ReadPause(f.n); req == nil || req.Mode != engine.PauseAfterFile || req.By != "app" {
		t.Fatalf("request %+v", req)
	}
	if !strings.Contains(screen(m), "Pausing once this file is done") {
		t.Errorf("no pending pause:\n%s", screen(m))
	}
	first := m.enc.current.Name()
	for !m.enc.paused {
		next()
		if m.step != stepEncoding {
			t.Fatalf("finished without pausing:\n%s", screen(m))
		}
	}
	if s := screen(m); !strings.Contains(s, "Paused after "+first) || !strings.Contains(s, "p resume") {
		t.Errorf("not shown as paused:\n%s", s)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "Finished "+first+" and paused") {
		t.Errorf("notifications %q", notes)
	}
	time.Sleep(100 * time.Millisecond)
	if m.pausedFor() < 100*time.Millisecond {
		t.Errorf("paused for %s", m.pausedFor())
	}
	m, _ = press(t, m, "p")
	if req, _ := engine.ReadPause(f.n); req != nil {
		t.Error("p didn't resume")
	}
	for m.step == stepEncoding {
		next()
	}
	if m.enc.runErr != nil || m.enc.paused || m.enc.pausedTotal < 100*time.Millisecond {
		t.Errorf("after: err %v, paused %v, total %s", m.enc.runErr, m.enc.paused, m.enc.pausedTotal)
	}
}

// P pauses at once where the system can; p calls a pending pause off.
func TestPauseNowKeyAndCallOff(t *testing.T) {
	f := setup(t)
	mk(t, filepath.Join(f.o, "c.mkv"), 100000)
	m, _ := press(t, f.encodeModel(t), "enter", "enter", "enter", "e")
	m.step, m.enc.cancel = stepEncoding, func(error) {}
	m, _ = press(t, m, "P")
	req, _ := engine.ReadPause(f.n)
	if engine.PauseNowSupported {
		if req == nil || req.Mode != engine.PauseNow || !strings.Contains(screen(m), "Pausing as soon as") {
			t.Fatalf("P: %+v\n%s", req, screen(m))
		}
	} else if req != nil || !strings.Contains(screen(m), "isn't available on Windows") {
		t.Fatalf("P on Windows: %+v\n%s", req, screen(m))
	}
	if !engine.PauseNowSupported {
		m, _ = press(t, m, "p")
	}
	m, _ = press(t, m, "p")
	if req, _ := engine.ReadPause(f.n); req != nil || m.enc.pauseAsked != "" || strings.Contains(screen(m), "Pausing") {
		t.Errorf("not called off: %+v\n%s", req, screen(m))
	}
	// A pause asked for elsewhere shows who asked.
	model, _ := m.Update(encodeEventMsg{engine.EncodeEvent{Kind: engine.EncodePauseRequest, Paused: true, Stage: string(engine.PauseAfterFile), Note: "dashboard"}})
	m = model.(Model)
	if !strings.Contains(screen(m), "asked from the dashboard") {
		t.Errorf("who asked not shown:\n%s", screen(m))
	}
}
