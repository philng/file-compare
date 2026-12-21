package tui

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/philng/file-compare/engine"
	"github.com/philng/file-compare/internal/fakeff"
)

// queueModel is encodeModel with a queue of its own.
func (f fixture) queueModel(t *testing.T) (Model, *engine.Queue) {
	t.Helper()
	m := f.encodeModel(t)
	q := engine.OpenQueue(filepath.Join(t.TempDir(), "queue"))
	m.cfg.Queue = q
	return m, q
}

// queueFolder makes a folder of two files to queue, encoded at a fixed
// CRF with nothing skipped for being tiny.
func queueFolder(t *testing.T, q *engine.Queue, dir string, crf int) {
	t.Helper()
	mk(t, filepath.Join(dir, "x.mkv"), 100000)
	mk(t, filepath.Join(dir, "y.mkv"), 100000)
	o := engine.DefaultEncodeOptions()
	o.TargetVMAF, o.CRF, o.MinSizeBytes, o.LeanBitsPerPixel = 0, crf, 0, 0
	if _, err := q.Add(engine.QueueAdd{Original: dir, New: dir + "-av1", Options: o, By: "command line"}); err != nil {
		t.Fatal(err)
	}
}

// a on the encode screen adds its folders with the settings shown; u
// lists the queue, where x removes a folder.
func TestQueueAddFromEncodeScreen(t *testing.T) {
	f := setup(t)
	m, q := f.queueModel(t)
	m, _ = press(t, m, "enter", "enter", "enter", "e")
	if s := screen(m); !strings.Contains(s, "a add to queue") || !strings.Contains(s, "u queue") {
		t.Errorf("no queue keys:\n%s", s)
	}
	m, _ = press(t, m, "a")
	if s := screen(m); !strings.Contains(s, "Added to the queue as #1 (1 waiting)") {
		t.Errorf("no note:\n%s", s)
	}
	es, _ := q.Entries()
	if len(es) != 1 || es[0].Original != f.o || es[0].New != f.n || es[0].Output != f.out || es[0].AddedBy != "app" || es[0].Mode != m.enc.opts.Mode() {
		t.Fatalf("entries %+v", es)
	}
	m, _ = press(t, m, "a")
	if s := screen(m); !strings.Contains(s, "already in the queue") {
		t.Errorf("added twice:\n%s", s)
	}
	m, _ = press(t, m, "u")
	if m.step != stepQueue {
		t.Fatalf("step %d", m.step)
	}
	s := screen(m)
	for _, want := range []string{"Encoding queue", "> #1   waiting", "→", m.enc.opts.Mode(), "enter run the queue here", "x remove"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q:\n%s", want, s)
		}
	}
	m, _ = press(t, m, "x")
	if s := screen(m); !strings.Contains(s, "Removed #1.") || !strings.Contains(s, "The queue is empty") {
		t.Errorf("after x:\n%s", s)
	}
	m, _ = press(t, m, "esc")
	if m.step != stepEncodeSetup {
		t.Errorf("esc went to step %d", m.step)
	}
}

// enter on the queue screen encodes every waiting folder in turn with its
// own settings, including one added while the queue runs, and ends on the
// last folder's done screen.
func TestQueueRunInApp(t *testing.T) {
	f := setup(t)
	m, q := f.queueModel(t)
	base := t.TempDir()
	one, two, three := filepath.Join(base, "one"), filepath.Join(base, "two"), filepath.Join(base, "three")
	queueFolder(t, q, one, 30)
	queueFolder(t, q, two, 40)
	m, _ = press(t, m, "enter", "enter", "enter", "e", "u")

	model, cmd := m.Update(key("enter"))
	m = model.(Model)
	if !m.queueRunning() || m.step != stepEncoding {
		t.Fatalf("not running: step %d\n%s", m.step, screen(m))
	}
	if _, ok := q.Runner(); !ok {
		t.Error("the app doesn't hold the queue")
	}
	if s := screen(m); !strings.Contains(s, "Queue folder 1: #1 · 1 more waiting") {
		t.Errorf("no queue line:\n%s", s)
	}
	added := false
	for m.step != stepEncodeDone || m.queueRunning() {
		msg := runCmd(cmd, time.Minute)
		if msg == nil {
			t.Fatalf("queue run stopped sending\n%s", screen(m))
		}
		if !added && m.step == stepEncoding && m.enc.current != nil {
			queueFolder(t, q, three, 35) // added from elsewhere while it runs
			added = true
		}
		model, cmd = m.Update(msg)
		m = model.(Model)
	}
	if _, ok := q.Runner(); ok {
		t.Error("the queue is still held after the run")
	}
	s := screen(m)
	if !strings.Contains(s, "Queue: 3 folders finished this run; none left waiting.") {
		t.Errorf("done screen:\n%s", s)
	}
	if m.dirs[0] != three {
		t.Errorf("done screen is for %s", m.dirs[0])
	}
	for _, p := range []string{filepath.Join(one+"-av1", "x.mkv"), filepath.Join(two+"-av1", "y.mkv"), filepath.Join(three+"-av1", "x.mkv")} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("not encoded: %s", p)
		}
	}
	es, _ := q.Entries()
	for _, e := range es {
		if e.Status != engine.QueueDone || e.Summary.Encoded != 2 {
			t.Errorf("%s: %s", e.Name(), e.StatusText())
		}
	}
	b, _ := os.ReadFile(os.Getenv(fakeff.EnvLog))
	for _, crf := range []string{"-crf 30", "-crf 40", "-crf 35"} {
		if !strings.Contains(strings.ReplaceAll(string(b), "\x1f", " "), crf) {
			t.Errorf("no encode at %s", crf)
		}
	}
	// u shows the finished queue; enter on the done screen compares the
	// last folder.
	m, _ = press(t, m, "u")
	if s := screen(m); strings.Count(s, "done: 2 encoded") != 3 {
		t.Errorf("queue after the run:\n%s", s)
	}
	m, _ = press(t, m, "esc", "enter")
	if m.step != stepPreview || m.queue.ran {
		t.Errorf("step %d, ran %v", m.step, m.queue.ran)
	}
}

// Stopping the encode puts the folder back to waiting and ends the run.
func TestQueueRunStopped(t *testing.T) {
	f := setup(t)
	m, q := f.queueModel(t)
	base := t.TempDir()
	queueFolder(t, q, filepath.Join(base, "one"), 30)
	queueFolder(t, q, filepath.Join(base, "two"), 30)
	m, _ = press(t, m, "enter", "enter", "enter", "e", "u")
	t.Setenv(fakeff.EnvSlowMS, "300")
	model, cmd := m.Update(key("enter"))
	m = model.(Model)
	stopped := false
	for m.step != stepEncodeDone || m.queueRunning() {
		msg := runCmd(cmd, time.Minute)
		if msg == nil {
			t.Fatalf("stopped sending\n%s", screen(m))
		}
		var model tea.Model
		model, cmd = m.Update(msg)
		m = model.(Model)
		if !stopped && m.enc.current != nil {
			m, _ = press(t, m, "esc", "y")
			stopped = true
		}
	}
	if s := screen(m); !strings.Contains(s, "Queue: 0 folders finished this run; stopped: #1 is waiting again") {
		t.Errorf("done screen:\n%s", s)
	}
	es, _ := q.Entries()
	if es[0].Status != engine.QueueWaiting || es[1].Status != engine.QueueWaiting {
		t.Errorf("%+v", es)
	}
	if _, ok := q.Runner(); ok {
		t.Error("still held")
	}
}

// With the queue running elsewhere, the queue screen says so and offers
// no run, and the encode screen says a adds to it.
func TestQueueRunningElsewhere(t *testing.T) {
	f := setup(t)
	m, q := f.queueModel(t)
	queueFolder(t, q, filepath.Join(t.TempDir(), "one"), 30)
	unlock, err := q.LockRunner()
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	m, _ = press(t, m, "enter", "enter", "enter", "e")
	if s := screen(m); !strings.Contains(s, "The queue is running in another filecompare") {
		t.Errorf("setup:\n%s", s)
	}
	m, _ = press(t, m, "u")
	if s := screen(m); !strings.Contains(s, "Running in another filecompare") || strings.Contains(s, "run the queue here") {
		t.Errorf("queue screen:\n%s", s)
	}
	m, _ = press(t, m, "enter")
	if m.queueRunning() || !strings.Contains(screen(m), "already running") {
		t.Errorf("ran anyway:\n%s", screen(m))
	}
}

// Without a queue (no settings folder) the keys aren't offered.
func TestNoQueueNoKeys(t *testing.T) {
	f := setup(t)
	m, _ := press(t, f.encodeModel(t), "enter", "enter", "enter", "e", "u", "a")
	if s := screen(m); m.step != stepEncodeSetup || strings.Contains(s, "add to queue") {
		t.Errorf("step %d:\n%s", m.step, s)
	}
}

// A long queue shows the folders around the chosen one.
func TestQueueScreenScrolls(t *testing.T) {
	f := setup(t)
	m, q := f.queueModel(t)
	base := t.TempDir()
	for i := range 12 {
		queueFolder(t, q, filepath.Join(base, "f"+string(rune('a'+i))), 30)
	}
	m, _ = press(t, m, "enter", "enter", "enter", "e", "u")
	s := screen(m)
	if !strings.Contains(s, "> #1 ") || !strings.Contains(s, "below") || strings.Contains(s, "#12 ") {
		t.Errorf("top:\n%s", s)
	}
	for range 11 {
		m, _ = press(t, m, "down")
	}
	s = screen(m)
	if !strings.Contains(s, "> #12 ") || !strings.Contains(s, "above") || strings.Contains(s, "#1  ") {
		t.Errorf("bottom:\n%s", s)
	}
	if n := strings.Count(s, "\n"); n >= m.height {
		t.Errorf("%d lines in a %d-line window", n+1, m.height)
	}
}
