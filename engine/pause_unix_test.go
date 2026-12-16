//go:build !windows

package engine

import (
	"context"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/philng/file-compare/internal/fakeff"
)

// A pause at once freezes the full encode where it is: no progress while
// paused, and the paused time is left out of the encode's.
func TestPauseNowFreezesEncode(t *testing.T) {
	fastPausePoll(t)
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeFile(t, filepath.Join(o, "a.mkv"), 100)
	opts, _ := fakeOptions(t, fixedCRF(30))
	t.Setenv(fakeff.EnvSlowMS, "100")
	plan, _ := BuildEncodePlan(o, n, "", opts)
	const hold = 3 * time.Second
	var mu sync.Mutex
	var paused, resumed bool
	var where string
	var pausedAt time.Time
	progressWhilePaused := 0
	err := RunEncode(context.Background(), plan, EncodeRunOptions{OnEvent: func(e EncodeEvent) {
		mu.Lock()
		defer mu.Unlock()
		switch e.Kind {
		case EncodeProgress:
			// A report ffmpeg wrote just before it was frozen may still
			// be read; none may come later while it is.
			if paused && !resumed && time.Since(pausedAt) > 300*time.Millisecond {
				progressWhilePaused++
			}
			if !paused {
				if err := RequestPause(n, PauseNow, "app"); err != nil {
					t.Error(err)
				}
			}
		case EncodePaused:
			if !paused {
				paused, where, pausedAt = true, e.Stage, time.Now()
				go func() { time.Sleep(hold); _ = ResumePause(n) }()
			}
		case EncodeResumed:
			resumed = true
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	j := plan.Jobs[0]
	if !paused || !resumed || where != "encode" || progressWhilePaused > 0 {
		t.Fatalf("paused %v in %q, resumed %v, %d progress reports while paused", paused, where, resumed, progressWhilePaused)
	}
	if j.Status != EncodeDone || j.FullEncodeTime >= hold || j.EncodeTime >= hold {
		t.Errorf("%s: full encode %s, file %s (paused for %s)", j.Status, j.FullEncodeTime, j.EncodeTime, hold)
	}
}

// During a search, the sample in progress finishes and the run holds
// before the next ffmpeg run; the pause isn't counted in the search's
// times, which decide the speed.
func TestPauseNowInSearch(t *testing.T) {
	fastPausePoll(t)
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 100000)
	opts, _ := fakeOptions(t, fakeDefaults())
	opts.AlwaysEncode = true
	plan, _ := BuildEncodePlan(o, n, "", opts)
	const hold = 3 * time.Second
	var mu sync.Mutex
	asked := false
	var where string
	err := RunEncode(context.Background(), plan, EncodeRunOptions{OnEvent: func(e EncodeEvent) {
		mu.Lock()
		defer mu.Unlock()
		switch e.Kind {
		case EncodeStage:
			if !asked {
				asked = true
				_ = RequestPause(n, PauseNow, "dashboard")
			}
		case EncodePaused:
			if where == "" {
				where = e.Stage
				go func() { time.Sleep(hold); _ = ResumePause(n) }()
			}
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	j := plan.Jobs[0]
	if where != "search" {
		t.Fatalf("paused in %q", where)
	}
	if j.Status != EncodeDone || j.SearchTime >= hold || j.SampleEncodeTime >= hold || j.EncodeTime >= hold {
		t.Errorf("%s: search %s, sample encodes %s, file %s (paused for %s)", j.Status, j.SearchTime, j.SampleEncodeTime, j.EncodeTime, hold)
	}
}

// Stopping while ffmpeg is frozen ends the run at once.
func TestStopWhileFrozen(t *testing.T) {
	fastPausePoll(t)
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeFile(t, filepath.Join(o, "a.mkv"), 100)
	makeFile(t, filepath.Join(o, "b.mkv"), 100)
	opts, _ := fakeOptions(t, fixedCRF(30))
	t.Setenv(fakeff.EnvSlowMS, "100")
	plan, _ := BuildEncodePlan(o, n, "", opts)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var once sync.Once
	start := time.Now()
	err := RunEncode(ctx, plan, EncodeRunOptions{OnEvent: func(e EncodeEvent) {
		switch e.Kind {
		case EncodeProgress:
			once.Do(func() { _ = RequestPause(n, PauseNow, "app") })
		case EncodePaused:
			cancel()
		}
	}})
	if err == nil {
		t.Fatal("no error after stopping")
	}
	if time.Since(start) > 10*time.Second {
		t.Errorf("stopping took %s", time.Since(start))
	}
	if plan.Jobs[0].Status != EncodeCancelled || plan.Jobs[1].Status != EncodeCancelled {
		t.Errorf("statuses %s, %s", plan.Jobs[0].Status, plan.Jobs[1].Status)
	}
	if exists(filepath.Join(n, PauseFile)) || exists(filepath.Join(n, PausedFile)) {
		t.Error("pause files left after stopping")
	}
}
