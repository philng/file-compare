package engine

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/philng/file-compare/internal/safety"
)

func openLog(t *testing.T, p *Plan, dir string, dryRun bool) *safety.RunLog {
	t.Helper()
	l, err := OpenRunLog(p, dir, dryRun, time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC), "test")
	if err != nil {
		t.Fatal(err)
	}
	// Windows can't delete the temp folder while the log is open.
	t.Cleanup(func() { _ = l.Close("", nil) })
	return l
}

func logRecords(t *testing.T, path string) []safety.Record {
	t.Helper()
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var out []safety.Record
	for _, line := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var r safety.Record
		if json.Unmarshal([]byte(line), &r) == nil {
			out = append(out, r)
		}
	}
	return out
}

func find(recs []safety.Record, kind, file string) []safety.Record {
	var out []safety.Record
	for _, r := range recs {
		if r.Kind == kind && (file == "" || r.File == file) {
			out = append(out, r)
		}
	}
	return out
}

func TestRunLogRecordsDecisionsAndMoves(t *testing.T) {
	crossDrive(t)
	o, n, out := dirs(t)
	makeFile(t, filepath.Join(o, "a.mkv"), 1000)
	makeFile(t, filepath.Join(n, "a.mkv"), 200)
	makeFile(t, filepath.Join(o, "b.mkv"), 1000)
	makeFile(t, filepath.Join(n, "b.mkv"), 950)
	makeFile(t, filepath.Join(o, "c.mkv"), 10)
	p := plan(t, o, n, out, DefaultOptions())
	l := openLog(t, p, out, false)
	if err := Run(context.Background(), p, RunOptions{Log: l}); err != nil {
		t.Fatal(err)
	}
	if err := CloseRunLog(l, p, nil); err != nil {
		t.Fatal(err)
	}
	if filepath.Base(l.Path()) != "filecompare-report-20261214-090000.jsonl" {
		t.Errorf("log name %s", l.Path())
	}
	recs := logRecords(t, l.Path())
	if recs[0].Kind != safety.KindStart || recs[len(recs)-1].Kind != safety.KindEnd {
		t.Errorf("first/last %v %v", recs[0].Kind, recs[len(recs)-1].Kind)
	}
	if d := find(recs, "decide", "a.mkv"); len(d) != 1 || !strings.Contains(d[0].Msg, "Kept AV1") || !strings.Contains(d[0].Msg, "80.0% smaller") {
		t.Errorf("a decision %+v", d)
	}
	if d := find(recs, "decide", "b.mkv"); len(d) != 1 || !strings.Contains(d[0].Msg, "Kept original") || !strings.Contains(d[0].Msg, "within 15%") {
		t.Errorf("b decision %+v", d)
	}
	if d := find(recs, "decide", "c.mkv"); len(d) != 1 || !strings.Contains(d[0].Msg, "No re-encoded file") {
		t.Errorf("c decision %+v", d)
	}
	steps := find(recs, safety.KindStep, "")
	// Each cross-drive move: started, copied (with checksum), done.
	if len(steps) != 6 {
		t.Fatalf("steps %+v", steps)
	}
	for i, want := range []string{safety.Started, safety.Copied, safety.Done} {
		if steps[i].State != want || steps[i].Op != "move" {
			t.Errorf("step %d: %+v", i, steps[i])
		}
	}
	if steps[1].SHA256 == "" || steps[2].SHA256 != steps[1].SHA256 {
		t.Errorf("checksum not logged: %+v", steps[1:3])
	}
	if !strings.Contains(recs[len(recs)-1].Msg, "2 moved") {
		t.Errorf("end line %q", recs[len(recs)-1].Msg)
	}
	// No lock left behind, and the log is not mistaken for a video.
	for _, d := range []string{o, n, out} {
		if _, err := os.Stat(filepath.Join(d, safety.LockName)); !os.IsNotExist(err) {
			t.Errorf("lock left in %s", d)
		}
	}
	if p2 := plan(t, o, n, out, Options{AllFiles: true, ThresholdPercent: 15}); len(p2.Decisions) != 3 {
		t.Errorf("rerun with all files sees %d decisions", len(p2.Decisions))
	}
}

func TestDryRunLogsButNeitherLocksNorMoves(t *testing.T) {
	o, n, out := dirs(t)
	makeFile(t, filepath.Join(o, "a.mkv"), 1000)
	makeFile(t, filepath.Join(n, "a.mkv"), 200)
	logDir := t.TempDir()
	p := plan(t, o, n, out, DefaultOptions())
	l := openLog(t, p, logDir, true)
	if err := Run(context.Background(), p, RunOptions{DryRun: true, Log: l}); err != nil {
		t.Fatal(err)
	}
	CloseRunLog(l, p, nil)
	if !strings.HasPrefix(filepath.Base(l.Path()), "filecompare-dryrun-") {
		t.Errorf("log name %s", l.Path())
	}
	recs := logRecords(t, l.Path())
	if len(find(recs, "decide", "a.mkv")) != 1 || len(find(recs, safety.KindStep, "")) != 0 {
		t.Errorf("records %+v", recs)
	}
	if !strings.Contains(recs[len(recs)-1].Msg, "1 would move") {
		t.Errorf("end %q", recs[len(recs)-1].Msg)
	}
	if _, err := os.Stat(out); !os.IsNotExist(err) {
		t.Error("dry run created Output")
	}
}

func TestCorruptedCopyIsCaughtAndSourceKept(t *testing.T) {
	crossDrive(t)
	orig := hashFile
	hashFile = func(string) (string, error) { return "0000", nil } // read-back differs
	t.Cleanup(func() { hashFile = orig })
	o, n, out := dirs(t)
	makeFile(t, filepath.Join(o, "a.mkv"), 1000)
	makeFile(t, filepath.Join(n, "a.mkv"), 200)
	p := plan(t, o, n, out, DefaultOptions())
	l := openLog(t, p, t.TempDir(), false)
	Run(context.Background(), p, RunOptions{Log: l})
	CloseRunLog(l, p, nil)
	d := p.Decisions[0]
	if d.Outcome != Failed || !strings.Contains(d.Note, "checksum") {
		t.Fatalf("outcome %s note %q", d.Outcome, d.Note)
	}
	if size(t, filepath.Join(n, "a.mkv")) != 200 {
		t.Error("source changed")
	}
	entries, _ := os.ReadDir(out)
	for _, e := range entries {
		if e.Name() != safety.LockName {
			t.Errorf("left behind in Output: %s", e.Name())
		}
	}
	steps := find(logRecords(t, l.Path()), safety.KindStep, "")
	if len(steps) != 2 || steps[1].State != safety.Abandoned {
		t.Errorf("steps %+v", steps)
	}
	if len(find(logRecords(t, l.Path()), "error", "a.mkv")) != 1 {
		t.Error("error not logged")
	}
}

func TestLockedFoldersStopTheRun(t *testing.T) {
	o, n, out := dirs(t)
	makeFile(t, filepath.Join(o, "a.mkv"), 1000)
	makeFile(t, filepath.Join(n, "a.mkv"), 200)
	unlock, _, err := safety.Lock("encode", n)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	p := plan(t, o, n, out, DefaultOptions())
	l := openLog(t, p, t.TempDir(), false)
	err = Run(context.Background(), p, RunOptions{Log: l})
	var le *safety.LockedError
	if !errors.As(err, &le) {
		t.Fatalf("err %v", err)
	}
	if d := p.Decisions[0]; d.Outcome != NotMoved || !strings.Contains(d.Note, "in use") {
		t.Errorf("outcome %s note %q", d.Outcome, d.Note)
	}
	if size(t, filepath.Join(n, "a.mkv")) != 200 {
		t.Error("moved despite the lock")
	}
	CloseRunLog(l, p, err)
	if len(find(logRecords(t, l.Path()), "error", "")) != 1 {
		t.Error("lock error not logged")
	}
	// The other run's lock is untouched, and ours was released.
	if _, err := os.Stat(filepath.Join(n, safety.LockName)); err != nil {
		t.Error("other run's lock removed")
	}
	if _, err := os.Stat(filepath.Join(o, safety.LockName)); !os.IsNotExist(err) {
		t.Error("our partial lock left in Original")
	}
}

func fakeDrives(t *testing.T, same bool, free int64) {
	origFree, origSame := freeSpace, sameDrive
	freeSpace = func(string) (int64, error) { return free, nil }
	sameDrive = func(string, string) (bool, error) { return same, nil }
	t.Cleanup(func() { freeSpace, sameDrive = origFree, origSame })
}

func TestNotEnoughSpaceStopsBeforeMoving(t *testing.T) {
	o, n, out := dirs(t)
	makeFile(t, filepath.Join(o, "a.mkv"), 1000)
	makeFile(t, filepath.Join(n, "a.mkv"), 200)
	makeFile(t, filepath.Join(o, "b.mkv"), 1000)
	makeFile(t, filepath.Join(n, "b.mkv"), 300)
	fakeDrives(t, false, 499)
	p := plan(t, o, n, out, DefaultOptions())
	if s := CheckSpace(p); s.Needed != 500 || s.Free != 499 || s.Enough() {
		t.Fatalf("check %+v", s)
	}
	err := Run(context.Background(), p, RunOptions{})
	if !errors.Is(err, ErrNotEnoughSpace) || !strings.Contains(err.Error(), "500 B") {
		t.Fatalf("err %v", err)
	}
	for _, d := range p.Decisions {
		if d.Outcome != NotMoved {
			t.Errorf("%s: %s", d.Name(), d.Outcome)
		}
	}
	if size(t, filepath.Join(n, "a.mkv")) != 200 {
		t.Error("moved anyway")
	}

	// On the same drive the moves are renames and need no space.
	fakeDrives(t, true, 0)
	p = plan(t, o, n, out, DefaultOptions())
	if s := CheckSpace(p); s.Needed != 0 || !s.Enough() {
		t.Fatalf("same drive %+v", s)
	}
	if err := Run(context.Background(), p, RunOptions{}); err != nil {
		t.Fatal(err)
	}
	// Files already in Output need no space either.
	if s := CheckSpace(p); s.Needed != 0 {
		t.Errorf("done plan needs %d", s.Needed)
	}
	// Unknown free space does not block.
	if (SpaceCheck{Needed: 10}).Enough() != true {
		t.Error("unknown space should not block")
	}
}

// crashedLog writes a run log, as a crashed run would leave it (no end line).
func crashedLog(t *testing.T, dir string, steps ...safety.Record) string {
	t.Helper()
	l, err := safety.OpenRunLog(dir, LogName(false), time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range steps {
		if err := l.Step(s); err != nil {
			t.Fatal(err)
		}
	}
	// Left open, like a crash, until the test ends: Windows can't delete
	// the temp folder while the log is open.
	t.Cleanup(func() { _ = l.Close("", nil) })
	return l.Path()
}

func TestResumeAfterCrashFinishesVerifiedCopy(t *testing.T) {
	crossDrive(t)
	o, n, out := dirs(t)
	makeFile(t, filepath.Join(o, "a.mkv"), 1000)
	makeFile(t, filepath.Join(n, "a.mkv"), 200)
	src, dest := filepath.Join(n, "a.mkv"), filepath.Join(out, "a.mkv")
	// The crash came after the verified copy took its final name but
	// before the source was removed.
	makeFile(t, dest, 200)
	sum, _ := safety.HashFile(src)
	old := crashedLog(t, out,
		safety.Record{Op: "move", Src: src, Dest: dest, Size: 200, State: safety.Started},
		safety.Record{Op: "move", Src: src, Dest: dest, Size: 200, SHA256: sum, State: safety.Copied})

	p := plan(t, o, n, out, DefaultOptions())
	l := openLog(t, p, out, false)
	if err := Run(context.Background(), p, RunOptions{Log: l}); err != nil {
		t.Fatal(err)
	}
	CloseRunLog(l, p, nil)
	d := p.Decisions[0]
	if d.Outcome != Moved || !strings.Contains(d.Note, "interrupted") {
		t.Errorf("outcome %s note %q", d.Outcome, d.Note)
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Error("source not removed")
	}
	if size(t, dest) != 200 {
		t.Error("output damaged")
	}
	if len(find(logRecords(t, l.Path()), "recover", dest)) != 1 {
		t.Error("recovery not logged")
	}
	oldRecs := logRecords(t, old)
	if last := oldRecs[len(oldRecs)-1]; last.Kind != safety.KindEnd || !strings.Contains(last.Msg, "Recovered") {
		t.Errorf("old log not closed: %+v", last)
	}
	if pending, _, _ := safety.PendingSteps(LogPrefix, out); len(pending) != 0 {
		t.Errorf("still pending: %+v", pending)
	}
}

func TestResumeAfterCrashMidCopyRedoesTheMove(t *testing.T) {
	crossDrive(t)
	o, n, out := dirs(t)
	makeFile(t, filepath.Join(o, "a.mkv"), 1000)
	makeFile(t, filepath.Join(n, "a.mkv"), 200)
	src, dest := filepath.Join(n, "a.mkv"), filepath.Join(out, "a.mkv")
	makeFile(t, partialPath(dest), 77) // half-written copy
	crashedLog(t, out, safety.Record{Op: "move", Src: src, Dest: dest, Size: 200, State: safety.Started})

	p := plan(t, o, n, out, DefaultOptions())
	if err := Run(context.Background(), p, RunOptions{Log: openLog(t, p, out, false)}); err != nil {
		t.Fatal(err)
	}
	if d := p.Decisions[0]; d.Outcome != Moved {
		t.Fatalf("outcome %s note %q", d.Outcome, d.Note)
	}
	if size(t, dest) != 200 {
		t.Error("copy wrong size")
	}
	if _, err := os.Stat(partialPath(dest)); !os.IsNotExist(err) {
		t.Error("partial file left")
	}
}

func TestResumeLeavesBothFilesWhenChecksumsDiffer(t *testing.T) {
	o, n, out := dirs(t)
	makeFile(t, filepath.Join(o, "a.mkv"), 1000)
	makeFile(t, filepath.Join(n, "a.mkv"), 200)
	src, dest := filepath.Join(n, "a.mkv"), filepath.Join(out, "a.mkv")
	makeFile(t, dest, 200)
	crashedLog(t, out, safety.Record{Op: "move", Src: src, Dest: dest, Size: 200, SHA256: "not-the-sum", State: safety.Copied})
	// An unverified copy with both files present is also left alone.
	makeFile(t, filepath.Join(o, "b.mkv"), 1000)
	makeFile(t, filepath.Join(n, "b.mkv"), 200)
	srcB, destB := filepath.Join(n, "b.mkv"), filepath.Join(out, "b.mkv")
	makeFile(t, destB, 200)
	crashedLog(t, out, safety.Record{Op: "move", Src: srcB, Dest: destB, Size: 200, State: safety.Started})

	p := plan(t, o, n, out, DefaultOptions())
	l := openLog(t, p, out, false)
	Run(context.Background(), p, RunOptions{Log: l})
	for _, f := range []string{src, dest, srcB, destB} {
		if _, err := os.Stat(f); err != nil {
			t.Errorf("%s removed", f)
		}
	}
	for _, d := range p.Decisions {
		if d.Outcome != SkippedExists {
			t.Errorf("%s: %s", d.Name(), d.Outcome)
		}
	}
	if got := find(logRecords(t, l.Path()), "recover", ""); len(got) != 2 {
		t.Errorf("recover records %+v", got)
	}
}

func TestReasonText(t *testing.T) {
	d := &Decision{Status: AlreadyDone, Note: "in Output"}
	if r := Reason(d, 15); r != "Already in Output: in Output" {
		t.Errorf("%q", r)
	}
	if r := Reason(&Decision{Status: AlreadyDone}, 15); r != "Already in Output" {
		t.Errorf("%q", r)
	}
}
