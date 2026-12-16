package engine

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func fastPausePoll(t *testing.T) {
	t.Helper()
	old := pausePoll
	pausePoll = 10 * time.Millisecond
	t.Cleanup(func() { pausePoll = old })
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// A pause asked for during a file waits for that file to be done, holds
// the run before the next one, writes the paused state while it waits,
// and carries on once the request is gone. Its time is left out of the
// run's.
func TestPauseAfterFile(t *testing.T) {
	fastPausePoll(t)
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	for _, f := range []string{"a.mkv", "b.mkv", "c.mkv"} {
		makeFile(t, filepath.Join(o, f), 100)
	}
	opts, _ := fakeOptions(t, fixedCRF(30))
	plan, _ := BuildEncodePlan(o, n, "", opts)
	var kinds []string
	var pausedAfter string
	var pausedSeen, stateWhilePaused bool
	var resumedAfter time.Duration
	err := RunEncode(context.Background(), plan, EncodeRunOptions{Version: "1.0.0", OnEvent: func(e EncodeEvent) {
		switch e.Kind {
		case EncodeJobStarted:
			kinds = append(kinds, "start "+e.Job.Name())
			if e.Index == 1 {
				if err := RequestPause(n, PauseAfterFile, "dashboard"); err != nil {
					t.Error(err)
				}
			}
		case EncodeJobFinished:
			kinds = append(kinds, "done "+e.Job.Name())
		case EncodePauseRequest:
			// When it is noticed depends on timing; it must come before
			// the pause.
			if e.Paused && (e.Note != "dashboard" || e.Stage != string(PauseAfterFile)) {
				t.Errorf("request event %+v", e)
			}
			if e.Paused && pausedSeen {
				t.Error("request noticed after the pause")
			}
		case EncodePaused:
			kinds = append(kinds, "paused")
			pausedSeen, pausedAfter = true, e.Why
			if e.Stage != "between files" {
				t.Errorf("paused in %q", e.Stage)
			}
			_, st := ReadPause(n)
			stateWhilePaused = st != nil && st.After == "a.mkv" && st.By == "dashboard" && st.Mode == PauseAfterFile && st.Where == "between files"
			// Resume from another goroutine after a while, as the
			// dashboard would.
			go func() {
				time.Sleep(200 * time.Millisecond)
				_ = ResumePause(n)
			}()
		case EncodeResumed:
			kinds = append(kinds, "resumed")
			resumedAfter = e.Time
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"start a.mkv", "done a.mkv", "paused", "resumed", "start b.mkv", "done b.mkv", "start c.mkv", "done c.mkv"}
	if len(kinds) != len(want) {
		t.Fatalf("events %v, want %v", kinds, want)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Fatalf("events %v, want %v", kinds, want)
		}
	}
	if !pausedSeen || pausedAfter != "a.mkv" || !stateWhilePaused || resumedAfter < 150*time.Millisecond {
		t.Errorf("paused after %q, state %v, for %s", pausedAfter, stateWhilePaused, resumedAfter)
	}
	for _, j := range plan.Jobs {
		if j.Status != EncodeDone {
			t.Errorf("%s: %s", j.Name(), j.Status)
		}
	}
	if exists(filepath.Join(n, PauseFile)) || exists(filepath.Join(n, PausedFile)) {
		t.Error("pause files left in New")
	}
	var run *RunTelemetry
	for _, r := range telemetryOf(t, n) {
		if r.Kind == "run" {
			run = r.Run
		}
	}
	if run == nil || run.PausedSec < 0.15 || run.Seconds <= 0 {
		t.Fatalf("run telemetry %+v", run)
	}
}

// Stopping while paused cancels the files still to do; a pause asked for
// during the last file ends with the run; a request left from before the
// run is ignored.
func TestPauseStopAndLeftovers(t *testing.T) {
	fastPausePoll(t)
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeFile(t, filepath.Join(o, "a.mkv"), 100)
	makeFile(t, filepath.Join(o, "b.mkv"), 100)
	opts, _ := fakeOptions(t, fixedCRF(30))

	// Left over from a crashed run: removed at the start, no pause.
	if err := os.MkdirAll(n, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := RequestPause(n, PauseAfterFile, "app"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(n, PausedFile), []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	plan, _ := BuildEncodePlan(o, n, "", opts)
	err := RunEncode(context.Background(), plan, EncodeRunOptions{OnEvent: func(e EncodeEvent) {
		if e.Kind == EncodePaused {
			t.Error("a leftover request paused the run")
		}
	}})
	if err != nil {
		t.Fatal(err)
	}

	// Stopped while paused.
	n2 := filepath.Join(base, "n2")
	plan, _ = BuildEncodePlan(o, n2, "", opts)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	err = RunEncode(ctx, plan, EncodeRunOptions{OnEvent: func(e EncodeEvent) {
		switch e.Kind {
		case EncodeJobStarted:
			_ = RequestPause(n2, PauseAfterFile, "app")
		case EncodePaused:
			cancel()
		}
	}})
	if err == nil {
		t.Fatal("no error after stopping while paused")
	}
	if plan.Jobs[0].Status != EncodeDone || plan.Jobs[1].Status != EncodeCancelled {
		t.Errorf("statuses %s, %s", plan.Jobs[0].Status, plan.Jobs[1].Status)
	}
	if exists(filepath.Join(n2, PauseFile)) || exists(filepath.Join(n2, PausedFile)) {
		t.Error("pause files left after stopping")
	}

	// Asked for during the last file: the run just ends.
	n3 := filepath.Join(base, "n3")
	makeFile(t, filepath.Join(base, "o3", "only.mkv"), 100)
	plan, _ = BuildEncodePlan(filepath.Join(base, "o3"), n3, "", opts)
	paused := false
	err = RunEncode(context.Background(), plan, EncodeRunOptions{OnEvent: func(e EncodeEvent) {
		switch e.Kind {
		case EncodeJobStarted:
			_ = RequestPause(n3, PauseAfterFile, "app")
		case EncodePaused:
			paused = true
		}
	}})
	if err != nil || paused || exists(filepath.Join(n3, PauseFile)) {
		t.Errorf("last file: err %v, paused %v", err, paused)
	}
}

// Calling a pause off before the file is done lets the run carry on.
func TestPauseCalledOff(t *testing.T) {
	fastPausePoll(t)
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeFile(t, filepath.Join(o, "a.mkv"), 100)
	makeFile(t, filepath.Join(o, "b.mkv"), 100)
	opts, _ := fakeOptions(t, fixedCRF(30))
	plan, _ := BuildEncodePlan(o, n, "", opts)
	var asked, off, paused bool
	err := RunEncode(context.Background(), plan, EncodeRunOptions{OnEvent: func(e EncodeEvent) {
		switch e.Kind {
		case EncodeJobStarted:
			if e.Index == 1 {
				_ = RequestPause(n, PauseAfterFile, "app")
			}
		case EncodePauseRequest:
			if e.Paused {
				asked = true
				_ = ResumePause(n)
			} else {
				off = true
			}
		case EncodePaused:
			paused = true
		}
	}})
	if err != nil || !asked || !off || paused {
		t.Errorf("err %v, asked %v, called off %v, paused %v", err, asked, off, paused)
	}
}

func TestReadPause(t *testing.T) {
	dir := t.TempDir()
	if req, st := ReadPause(dir); req != nil || st != nil {
		t.Error("nothing asked yet")
	}
	if err := RequestPause(dir, PauseAfterFile, "command line"); err != nil {
		t.Fatal(err)
	}
	if req, _ := ReadPause(dir); req == nil || req.By != "command line" || req.Mode != PauseAfterFile || req.Requested.IsZero() {
		t.Errorf("request %+v", req)
	}
	// A damaged request still asks for a pause.
	_ = os.WriteFile(filepath.Join(dir, PauseFile), []byte("x"), 0o644)
	if req, _ := ReadPause(dir); req == nil || req.Mode != PauseAfterFile {
		t.Error("damaged request isn't a pause after the file")
	}
	if err := RequestPause(dir, "soon", "app"); err == nil {
		t.Error("unknown mode accepted")
	}
	if err := ResumePause(dir); err != nil || exists(filepath.Join(dir, PauseFile)) {
		t.Errorf("resume: %v", err)
	}
	if err := ResumePause(dir); err != nil {
		t.Errorf("resume twice: %v", err)
	}
}
