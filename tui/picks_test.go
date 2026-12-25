package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/philng/file-compare/engine"
)

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// Every file starts ticked; space leaves one out, and only the ticked
// files are encoded.
func TestPickFilesToEncode(t *testing.T) {
	f := setup(t)
	for _, n := range []string{"c.mkv", "d.mkv", "e.mkv"} {
		mk(t, filepath.Join(f.o, n), 100000)
	}
	m, _ := press(t, f.encodeModel(t), "enter", "enter", "enter", "e")
	if s := screen(m); !strings.Contains(s, "> [x] encode") || !strings.Contains(s, "To encode: 3 (") || !strings.Contains(s, "space tick") {
		t.Fatalf("setup:\n%s", s)
	}
	m, _ = press(t, m, "down", "space")
	s := screen(m)
	if !strings.Contains(s, "> [ ] leave") || !strings.Contains(s, "To encode: 2 of 3 (") {
		t.Errorf("d not left out:\n%s", s)
	}

	// The ticks survive the settings page and going back to the preview.
	m, _ = press(t, m, "s", "esc", "esc", "e")
	if n := len(m.ticked()); n != 2 {
		t.Fatalf("%d ticked after coming back", n)
	}

	// Space on a file that is skipped anyway does nothing.
	m, _ = press(t, m, "up", "up", "up", "space")
	if n := len(m.ticked()); n != 2 {
		t.Errorf("%d ticked after space on a skipped file", n)
	}

	m, _ = press(t, m, "enter")
	if s := screen(m); !strings.Contains(s, "Encode 2 files into") {
		t.Errorf("question:\n%s", s)
	}
	m, _ = press(t, m, "y")
	if m.step != stepEncodeDone || !exists(filepath.Join(f.n, "c.mkv")) || exists(filepath.Join(f.n, "d.mkv")) || !exists(filepath.Join(f.n, "e.mkv")) {
		t.Errorf("step %d; c %v d %v e %v", m.step, exists(filepath.Join(f.n, "c.mkv")), exists(filepath.Join(f.n, "d.mkv")), exists(filepath.Join(f.n, "e.mkv")))
	}
}

func TestTickAllOrNone(t *testing.T) {
	f := setup(t)
	mk(t, filepath.Join(f.o, "c.mkv"), 100000)
	mk(t, filepath.Join(f.o, "d.mkv"), 100000)
	m, _ := press(t, f.encodeModel(t), "enter", "enter", "enter", "e", "c")
	if s := screen(m); len(m.ticked()) != 0 || strings.Contains(s, "enter start") || !strings.Contains(s, "To encode: 0 of 2") {
		t.Errorf("none:\n%s", s)
	}
	m, _ = press(t, m, "enter", "t") // nothing to start or estimate
	if m.step != stepEncodeSetup || m.enc.confirm {
		t.Errorf("started with nothing ticked: step %d", m.step)
	}
	m, _ = press(t, m, "space", "c") // one ticked, then all
	if n := len(m.ticked()); n != 2 {
		t.Errorf("%d ticked", n)
	}
}

// An estimate covers the ticked files, and says so when they change.
func TestEstimateTickedFiles(t *testing.T) {
	f := setup(t)
	mk(t, filepath.Join(f.o, "c.mkv"), 100000)
	mk(t, filepath.Join(f.o, "d.mkv"), 110000)
	m, _ := press(t, f.encodeModel(t), "enter", "enter", "enter", "e", "space", "t")
	if s := screen(m); m.enc.estimate == nil || m.enc.estimate.Files != 1 || !strings.Contains(s, "Estimated for the ticked file:") || strings.Contains(s, "ticks changed") {
		t.Fatalf("estimate:\n%s", s)
	}
	if len(m.enc.plan.Queued()) != 2 || len(m.ticked()) != 1 {
		t.Errorf("after the estimate %d listed, %d ticked", len(m.enc.plan.Queued()), len(m.ticked()))
	}
	m, _ = press(t, m, "space")
	if s := screen(m); !strings.Contains(s, "The ticks changed since this estimate") {
		t.Errorf("stale estimate:\n%s", s)
	}
}

// a queues just the ticked files, and the queue encodes just those.
func TestQueueTickedFiles(t *testing.T) {
	f := setup(t)
	mk(t, filepath.Join(f.o, "c.mkv"), 100000)
	mk(t, filepath.Join(f.o, "d.mkv"), 100000)
	m, q := f.queueModel(t)
	m, _ = press(t, m, "enter", "enter", "enter", "e", "space", "a", "u")
	es, err := q.Entries()
	if err != nil || len(es) != 1 || len(es[0].Options.Only) != 1 {
		t.Fatalf("entries %+v, %v", es, err)
	}
	if s := screen(m); !strings.Contains(s, "only 1 pick: d.mkv") {
		t.Errorf("queue screen:\n%s", s)
	}
	m, _ = press(t, m, "enter")
	if m.step != stepEncodeDone || exists(filepath.Join(f.n, "c.mkv")) || !exists(filepath.Join(f.n, "d.mkv")) {
		t.Errorf("step %d; c %v d %v", m.step, exists(filepath.Join(f.n, "c.mkv")), exists(filepath.Join(f.n, "d.mkv")))
	}
	// The queue's picks don't stick to the encode screen.
	m, _ = press(t, m, "enter", "e")
	if m.enc.plan == nil || m.enc.plan.Options.Only != nil {
		t.Errorf("plan after the queue: %+v", m.enc.plan)
	}
}

// A long list scrolls with the cursor and stays within its rows.
func TestJobListScrolls(t *testing.T) {
	plan := &engine.EncodePlan{}
	for i := range 50 {
		plan.Jobs = append(plan.Jobs, &engine.EncodeJob{Status: engine.EncodeQueued, Source: &engine.FileEntry{Rel: fmt.Sprintf("f%02d.mkv", i)}})
	}
	m := Model{width: 100}
	m.enc.plan = plan
	for _, c := range []struct {
		cursor     int
		has, hasnt string
	}{{0, "more", "above"}, {25, "above", "f00.mkv"}, {49, "above", "more"}} {
		m.enc.picks.cursor = c.cursor
		s := m.jobList(10)
		if n := strings.Count(s, "\n") + 1; n > 10 || n < 8 {
			t.Errorf("cursor %d: %d lines", c.cursor, n)
		}
		if !strings.Contains(s, fmt.Sprintf("f%02d.mkv", c.cursor)) || !strings.Contains(s, c.has) || strings.Contains(s, c.hasnt) {
			t.Errorf("cursor %d:\n%s", c.cursor, s)
		}
	}
}
