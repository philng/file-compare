package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/philng/file-compare/engine"
	"github.com/philng/file-compare/internal/settings"
)

// queue add keeps each folder's own settings, list shows them, and run
// encodes the folders in order with those settings, reports and all.
func TestQueueCommand(t *testing.T) {
	t.Setenv("FILECOMPARE_CONFIG_DIR", t.TempDir())
	base := t.TempDir()
	one, two := filepath.Join(base, "one"), filepath.Join(base, "two")
	mk(t, filepath.Join(one, "a.mp4"), 100000)
	mk(t, filepath.Join(two, "b.mp4"), 100000)
	ff, log := fakeFF(t)
	var stdout, stderr bytes.Buffer
	if code := run([]string{"queue"}, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "The queue is empty") {
		t.Fatalf("empty list: exit %d, %s%s", code, stdout.String(), stderr.String())
	}
	stdout.Reset()
	if code := run(append([]string{"queue", "add", one, one + "-av1", "-crf", "30"}, tiny...), &stdout, &stderr); code != 0 {
		t.Fatalf("add: exit %d: %s", code, stderr.String())
	}
	if s := stdout.String(); !strings.Contains(s, "Added #1: "+one) || !strings.Contains(s, "fixed CRF 30") || !strings.Contains(s, "1 waiting") {
		t.Errorf("add output:\n%s", s)
	}
	if code := run(append([]string{"queue", "add", "-preset", "strict", "-crf", "40", two, two + "-av1"}, tiny...), &stdout, &stderr); code != 0 {
		t.Fatalf("add: exit %d: %s", code, stderr.String())
	}
	// A dry run or estimate isn't queued; a folder can't be queued twice.
	stderr.Reset()
	if code := run([]string{"queue", "add", one, one + "-other", "-n"}, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "real encodes") {
		t.Errorf("dry run queued: exit %d, %s", code, stderr.String())
	}
	stderr.Reset()
	if code := run([]string{"queue", "add", one, one + "-av1"}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "already in the queue") {
		t.Errorf("queued twice: exit %d, %s", code, stderr.String())
	}
	stdout.Reset()
	if code := run([]string{"queue", "list"}, &stdout, &stderr); code != 0 {
		t.Fatal(code)
	}
	if s := stdout.String(); !strings.Contains(s, "#1   waiting") || !strings.Contains(s, "-> "+two+"-av1") || !strings.Contains(s, "fixed CRF 40") || !strings.Contains(s, "2 waiting. filecompare queue run") {
		t.Errorf("list:\n%s", s)
	}

	stdout.Reset()
	if code := run(append([]string{"queue", "run"}, ff...), &stdout, &stderr); code != 0 {
		t.Fatalf("run: exit %d: %s\n%s", code, stderr.String(), stdout.String())
	}
	s := stdout.String()
	for _, want := range []string{"=== Queue folder 1 (1 more waiting): #1 " + one, "=== Queue folder 2: #2 " + two, "Encoded: CRF 30", "Encoded: CRF 40", "Queue finished: 2 folders"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
	if strings.Index(s, "#1 ") > strings.Index(s, "#2 ") {
		t.Error("ran out of order")
	}
	for _, p := range []string{filepath.Join(one+"-av1", "a.mkv"), filepath.Join(two+"-av1", "b.mkv")} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("not encoded: %s", p)
		}
	}
	if r, _ := filepath.Glob(filepath.Join(two+"-av1", "filecompare-encode-*.html")); len(r) != 1 {
		t.Errorf("reports %v", r)
	}
	if !strings.Contains(log(), "-crf 40") {
		t.Error("the second folder's CRF wasn't used")
	}
	stdout.Reset()
	run([]string{"queue"}, &stdout, &stderr)
	if s := stdout.String(); strings.Count(s, "done: 1 encoded, 0 skipped") != 2 {
		t.Errorf("list after the run:\n%s", s)
	}
	// Nothing left: run says so.
	stdout.Reset()
	if code := run(append([]string{"queue", "run"}, ff...), &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "No folder is waiting") {
		t.Errorf("empty run: exit %d, %s", code, stdout.String())
	}
	// retry, remove and clear.
	stdout.Reset()
	if code := run([]string{"queue", "retry", "#1"}, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "#1 is waiting again") {
		t.Errorf("retry: exit %d, %s %s", code, stdout.String(), stderr.String())
	}
	if code := run([]string{"queue", "clear"}, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "Cleared 1 finished") {
		t.Errorf("clear: exit %d, %s", code, stdout.String())
	}
	if code := run([]string{"queue", "remove", "1"}, &stdout, &stderr); code != 0 {
		t.Errorf("remove: exit %d, %s", code, stderr.String())
	}
	if es, _ := settings.DefaultQueue().Entries(); len(es) != 0 {
		t.Errorf("left: %+v", es)
	}
	stderr.Reset()
	if code := run([]string{"queue", "remove", "7"}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "no folder #7") {
		t.Errorf("remove missing: exit %d, %s", code, stderr.String())
	}
	if code := run([]string{"queue", "frobnicate"}, &stdout, &stderr); code != 2 {
		t.Errorf("unknown: exit %d", code)
	}
}

// A folder that can't be encoded fails, the queue goes on to the next one
// and the run exits 1; a missing ffmpeg stops the queue with the folders
// still waiting.
func TestQueueRunFailures(t *testing.T) {
	t.Setenv("FILECOMPARE_CONFIG_DIR", t.TempDir())
	base := t.TempDir()
	one, two := filepath.Join(base, "one"), filepath.Join(base, "two")
	mk(t, filepath.Join(one, "a.mp4"), 100000)
	mk(t, filepath.Join(two, "b.mp4"), 100000)
	ff, _ := fakeFF(t)
	var stdout, stderr bytes.Buffer
	for _, d := range []string{one, two} {
		if code := run(append([]string{"queue", "add", d, d + "-av1", "-crf", "30"}, tiny...), &stdout, &stderr); code != 0 {
			t.Fatal(stderr.String())
		}
	}
	if code := run([]string{"queue", "run", "-ffmpeg", filepath.Join(base, "nothing"), "-ffprobe", filepath.Join(base, "nothing")}, &stdout, &stderr); code != 1 || !strings.Contains(stdout.String(), "no suitable ffmpeg") {
		t.Errorf("missing ffmpeg: exit %d, %s", code, stdout.String())
	}
	if n := settings.DefaultQueue().Waiting(); n != 2 {
		t.Errorf("%d waiting after a missing ffmpeg", n)
	}
	if err := os.RemoveAll(one); err != nil {
		t.Fatal(err)
	}
	stdout.Reset()
	stderr.Reset()
	if code := run(append([]string{"queue", "run"}, ff...), &stdout, &stderr); code != 1 {
		t.Errorf("exit %d", code)
	}
	if !strings.Contains(stderr.String(), "does not exist") || !strings.Contains(stdout.String(), "Queue finished: 2 folders") {
		t.Errorf("output:\n%s\n%s", stdout.String(), stderr.String())
	}
	es, _ := settings.DefaultQueue().Entries()
	if len(es) != 2 || es[0].Status != engine.QueueFailed || es[1].Status != engine.QueueDone {
		t.Errorf("%+v", es)
	}
}
