package engine

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// queueCRF is a folder's settings: a fixed CRF, nothing skipped for
// being small or lean (the test files are tiny).
func queueCRF(crf int) EncodeOptions {
	o := fixedCRF(crf)
	o.MinSizeBytes, o.LeanBitsPerPixel = 0, 0
	return o
}

func queueFolders(t *testing.T, names ...string) (base string) {
	t.Helper()
	base = t.TempDir()
	for _, n := range names {
		makeFile(t, filepath.Join(base, n, "a.mkv"), 100)
		makeFile(t, filepath.Join(base, n, "b.mkv"), 100)
	}
	return base
}

// Folders are added at the end, with absolute paths and without the
// programs; the same pair can't wait twice, and a bad folder is refused.
func TestQueueAdd(t *testing.T) {
	base := queueFolders(t, "one", "two")
	q := OpenQueue(filepath.Join(t.TempDir(), "queue"))
	t.Chdir(base)
	opts := fixedCRF(30)
	opts.FFmpeg = "/somewhere/ffmpeg"
	e1, err := q.Add(QueueAdd{Original: "one", New: "one-av1", Options: opts, By: "command line"})
	if err != nil {
		t.Fatal(err)
	}
	if e1.ID != "1" || e1.Original != filepath.Join(base, "one") || e1.New != filepath.Join(base, "one-av1") || e1.Status != QueueWaiting {
		t.Errorf("entry %+v", e1)
	}
	if e1.Options.FFmpeg != "" || e1.Options.CRF != 30 || e1.Mode == "" {
		t.Errorf("options %+v, mode %q", e1.Options, e1.Mode)
	}
	if _, err := q.Add(QueueAdd{Original: "two", New: "two-av1", Options: DefaultEncodeOptions()}); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Add(QueueAdd{Original: filepath.Join(base, "one"), New: "one-av1", Options: opts}); err == nil || !strings.Contains(err.Error(), "already in the queue") {
		t.Errorf("same folders twice: %v", err)
	}
	if _, err := q.Add(QueueAdd{Original: "missing", New: "x", Options: opts}); err == nil {
		t.Error("missing Original accepted")
	}
	if _, err := q.Add(QueueAdd{Original: "two", New: "two/inside", Options: opts}); err == nil {
		t.Error("New inside Original accepted")
	}
	es, err := q.Entries()
	if err != nil || len(es) != 2 || es[0].ID != "1" || es[1].ID != "2" || es[1].Options.CRF != DefaultEncodeOptions().CRF {
		t.Fatalf("entries %+v, %v", es, err)
	}
	if q.Waiting() != 2 {
		t.Errorf("waiting %d", q.Waiting())
	}
	// Removing and adding again gives a new number.
	if err := q.Remove("#1"); err != nil {
		t.Fatal(err)
	}
	if e, _ := q.Add(QueueAdd{Original: "one", New: "one-av1", Options: opts}); e.ID != "3" {
		t.Errorf("id %q", e.ID)
	}
	if err := q.Remove("9"); err == nil {
		t.Error("removed a folder that isn't there")
	}
}

// Adding from several processes at once loses nothing.
func TestQueueAddConcurrent(t *testing.T) {
	base := t.TempDir()
	q := OpenQueue(filepath.Join(t.TempDir(), "queue"))
	var wg sync.WaitGroup
	for i := range 12 {
		o := filepath.Join(base, "f"+string(rune('a'+i)))
		if err := os.MkdirAll(o, 0o755); err != nil {
			t.Fatal(err)
		}
		wg.Go(func() {
			if _, err := OpenQueue(q.Dir()).Add(QueueAdd{Original: o, New: o + "-av1", Options: DefaultEncodeOptions()}); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	es, _ := q.Entries()
	ids := map[string]bool{}
	for _, e := range es {
		ids[e.ID] = true
	}
	if len(es) != 12 || len(ids) != 12 {
		t.Errorf("%d entries, %d ids", len(es), len(ids))
	}
}

// On Windows a lock file that is just being deleted answers "access
// denied": that is waited out, but a lasting refusal is reported, and
// elsewhere it is an error at once.
func TestQueueLockDenied(t *testing.T) {
	p := filepath.Join(t.TempDir(), "queue.json.lock")
	denied := &fs.PathError{Op: "open", Path: p, Err: fs.ErrPermission}
	tries := 0
	passing := func() error {
		if tries++; tries < 3 {
			return denied
		}
		return nil
	}
	release, err := waitQueueLock(p, 5*time.Second, true, passing)
	if err != nil || tries != 3 {
		t.Fatalf("passing refusal: %v after %d tries", err, tries)
	}
	release()

	tries = 0
	lasting := func() error { tries++; return denied }
	if _, err := waitQueueLock(p, 50*time.Millisecond, true, lasting); !errors.Is(err, fs.ErrPermission) || tries < 2 {
		t.Errorf("lasting refusal: %v after %d tries", err, tries)
	}
	tries = 0
	if _, err := waitQueueLock(p, 5*time.Second, false, lasting); !errors.Is(err, fs.ErrPermission) || tries != 1 {
		t.Errorf("refusal off Windows: %v after %d tries", err, tries)
	}
}

// The queue runs its folders one after another with each one's own
// settings, picks up a folder added while it runs, and records each
// folder's summary.
func TestRunQueue(t *testing.T) {
	base := queueFolders(t, "one", "two", "three")
	q := OpenQueue(filepath.Join(t.TempDir(), "queue"))
	tools, _ := fakeOptions(t, fixedCRF(30))
	add := func(name string, crf int) {
		t.Helper()
		if _, err := q.Add(QueueAdd{Original: filepath.Join(base, name), New: filepath.Join(base, name+"-av1"), Options: queueCRF(crf)}); err != nil {
			t.Fatal(err)
		}
	}
	add("one", 30)
	add("two", 40)
	var order []string
	n, err := q.RunQueue(context.Background(), tools, func(ctx context.Context, f QueueFolder) error {
		if f.PlanErr != nil {
			t.Fatal(f.PlanErr)
		}
		if _, ok := q.Runner(); !ok {
			t.Error("no runner lock while running")
		}
		if es, _ := q.Entries(); es[f.Index-1].Status != QueueRunning {
			t.Errorf("folder %d not marked running", f.Index)
		}
		order = append(order, filepath.Base(f.Entry.Original))
		if f.Plan.Options.FFmpeg != tools.FFmpeg {
			t.Errorf("ffmpeg %q", f.Plan.Options.FFmpeg)
		}
		if f.Index == 1 {
			add("three", 35) // added while the queue runs
		}
		err := RunEncode(ctx, f.Plan, EncodeRunOptions{})
		for _, j := range f.Plan.Jobs {
			if j.CRF != f.Entry.Options.CRF {
				t.Errorf("%s: CRF %d, want the folder's %d", f.Entry.Original, j.CRF, f.Entry.Options.CRF)
			}
		}
		return err
	})
	if err != nil || n != 3 {
		t.Fatalf("finished %d, %v", n, err)
	}
	if strings.Join(order, ",") != "one,two,three" {
		t.Errorf("order %v", order)
	}
	if _, ok := q.Runner(); ok {
		t.Error("runner lock kept after the run")
	}
	es, _ := q.Entries()
	for _, e := range es {
		if e.Status != QueueDone || e.Summary == nil || e.Summary.Encoded != 2 || e.Finished.IsZero() {
			t.Errorf("%s: %+v", e.Name(), e)
		}
		if !strings.HasPrefix(e.StatusText(), "done: 2 encoded") {
			t.Errorf("status %q", e.StatusText())
		}
	}
	if _, err := os.Stat(filepath.Join(base, "three-av1", "a.mkv")); err != nil {
		t.Error("the folder added while running wasn't encoded")
	}
	// Finished folders are cleared; a done folder can be queued again.
	if err := q.Retry("1"); err != nil {
		t.Fatal(err)
	}
	if n, _ := q.ClearFinished(); n != 2 {
		t.Errorf("cleared %d", n)
	}
	if es, _ := q.Entries(); len(es) != 1 || es[0].Status != QueueWaiting {
		t.Errorf("after clearing: %+v", es)
	}
}

// A stopped encode goes back to waiting at its place and the run ends;
// the next run carries on with it first.
func TestRunQueueStopped(t *testing.T) {
	base := queueFolders(t, "one", "two")
	q := OpenQueue(filepath.Join(t.TempDir(), "queue"))
	tools, _ := fakeOptions(t, fixedCRF(30))
	for _, n := range []string{"one", "two"} {
		if _, err := q.Add(QueueAdd{Original: filepath.Join(base, n), New: filepath.Join(base, n+"-av1"), Options: queueCRF(30)}); err != nil {
			t.Fatal(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	n, err := q.RunQueue(ctx, tools, func(ctx context.Context, f QueueFolder) error {
		cancel()
		return RunEncode(ctx, f.Plan, EncodeRunOptions{})
	})
	if n != 0 || !errors.Is(err, context.Canceled) {
		t.Fatalf("finished %d, %v", n, err)
	}
	es, _ := q.Entries()
	if es[0].Status != QueueWaiting || !strings.Contains(es[0].Note, "carries on") || es[1].Status != QueueWaiting {
		t.Fatalf("after stopping: %+v", es)
	}
	var order []string
	if _, err := q.RunQueue(context.Background(), tools, func(ctx context.Context, f QueueFolder) error {
		order = append(order, filepath.Base(f.Entry.Original))
		return RunEncode(ctx, f.Plan, EncodeRunOptions{})
	}); err != nil {
		t.Fatal(err)
	}
	if strings.Join(order, ",") != "one,two" {
		t.Errorf("order %v", order)
	}
}

// A folder that can't be planned fails and the queue moves on; a
// missing ffmpeg stops the queue with the folder still waiting.
func TestRunQueueFailures(t *testing.T) {
	base := queueFolders(t, "one", "two")
	q := OpenQueue(filepath.Join(t.TempDir(), "queue"))
	tools, _ := fakeOptions(t, fixedCRF(30))
	for _, n := range []string{"one", "two"} {
		if _, err := q.Add(QueueAdd{Original: filepath.Join(base, n), New: filepath.Join(base, n+"-av1"), Options: queueCRF(30)}); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.RemoveAll(filepath.Join(base, "one")); err != nil {
		t.Fatal(err)
	}
	var planErrs int
	n, err := q.RunQueue(context.Background(), tools, func(ctx context.Context, f QueueFolder) error {
		if f.PlanErr != nil {
			planErrs++
			return f.PlanErr
		}
		return RunEncode(ctx, f.Plan, EncodeRunOptions{})
	})
	if err != nil || n != 2 || planErrs != 1 {
		t.Fatalf("finished %d, %v, plan errors %d", n, err, planErrs)
	}
	es, _ := q.Entries()
	if es[0].Status != QueueFailed || !strings.Contains(es[0].StatusText(), "does not exist") || es[1].Status != QueueDone {
		t.Errorf("%+v", es)
	}

	if err := q.Retry("2"); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(filepath.Join(base, "two-av1")); err != nil {
		t.Fatal(err)
	}
	tools.FFmpeg = filepath.Join(base, "no-ffmpeg")
	_, err = q.RunQueue(context.Background(), tools, func(ctx context.Context, f QueueFolder) error {
		return RunEncode(ctx, f.Plan, EncodeRunOptions{})
	})
	if !errors.Is(err, ErrTools) {
		t.Fatalf("missing ffmpeg: %v", err)
	}
	es, _ = q.Entries()
	if es[1].Status != QueueWaiting || !strings.Contains(es[1].Note, "ffmpeg") {
		t.Errorf("after a missing ffmpeg: %+v", es[1])
	}
}

// Only one runner at a time; a folder being encoded can't be removed; a
// folder left running by a runner that's gone goes back to waiting.
func TestQueueRunnerLock(t *testing.T) {
	base := queueFolders(t, "one")
	q := OpenQueue(filepath.Join(t.TempDir(), "queue"))
	if _, err := q.Add(QueueAdd{Original: filepath.Join(base, "one"), New: filepath.Join(base, "one-av1"), Options: queueCRF(30)}); err != nil {
		t.Fatal(err)
	}
	unlock, err := q.LockRunner()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := q.Claim(); err != nil {
		t.Fatal(err)
	}
	if _, err := q.Claim(); !errors.Is(err, ErrQueueEmpty) {
		t.Errorf("second claim: %v", err)
	}
	if _, err := q.RunQueue(context.Background(), EncodeOptions{}, nil); err == nil || !strings.Contains(err.Error(), "already running") {
		t.Errorf("second runner: %v", err)
	}
	if err := q.Remove("1"); err == nil || !strings.Contains(err.Error(), "being encoded") {
		t.Errorf("removed the running folder: %v", err)
	}
	if es, _ := q.Entries(); es[0].Status != QueueRunning {
		t.Errorf("status %s while the runner holds it", es[0].Status)
	}
	unlock() // as if the runner had died
	es, _ := q.Entries()
	if es[0].Status != QueueWaiting || !strings.Contains(es[0].Note, "interrupted") {
		t.Errorf("after the runner went: %+v", es[0])
	}
	if !strings.Contains(es[0].StatusText(), "waiting (interrupted") {
		t.Errorf("status %q", es[0].StatusText())
	}
}
