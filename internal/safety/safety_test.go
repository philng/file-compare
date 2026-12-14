package safety

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestHashFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "f")
	os.WriteFile(p, []byte("abc"), 0o644)
	got, err := HashFile(p)
	if err != nil {
		t.Fatal(err)
	}
	if want := "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"; got != want {
		t.Errorf("got %s", got)
	}
	if _, err := HashFile(p + "-missing"); err == nil {
		t.Error("expected an error for a missing file")
	}
}

func TestLockBlocksSecondRunAndReleases(t *testing.T) {
	a, b := t.TempDir(), filepath.Join(t.TempDir(), "new-output")
	unlock, skipped, err := Lock("first", a, b, a)
	if err != nil || len(skipped) > 0 {
		t.Fatal(err, skipped)
	}
	if _, err := os.Stat(filepath.Join(b, LockName)); err != nil {
		t.Fatal("lock not created in a folder that did not exist yet:", err)
	}
	_, _, err = Lock("second", b)
	var le *LockedError
	if !errors.As(err, &le) {
		t.Fatalf("second lock: %v", err)
	}
	if le.Holder.PID != os.Getpid() || le.Holder.What != "first" {
		t.Errorf("holder %+v", le.Holder)
	}
	for _, want := range []string{"first", "process", LockName, "in use"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error %q lacks %q", err, want)
		}
	}
	// A failed lock attempt leaves nothing behind in folders it did take.
	c := t.TempDir()
	if _, _, err := Lock("third", c, b); err == nil {
		t.Fatal("expected a lock error")
	}
	if _, err := os.Stat(filepath.Join(c, LockName)); !os.IsNotExist(err) {
		t.Error("partial lock left in", c)
	}
	unlock()
	unlock() // safe twice
	for _, d := range []string{a, b} {
		if _, err := os.Stat(filepath.Join(d, LockName)); !os.IsNotExist(err) {
			t.Errorf("lock not released in %s", d)
		}
	}
	unlock2, _, err := Lock("again", a, b)
	if err != nil {
		t.Fatal(err)
	}
	unlock2()
}

func writeHolder(t *testing.T, dir string, h Holder) {
	b, _ := json.Marshal(h)
	if err := os.WriteFile(filepath.Join(dir, LockName), b, 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestStaleLockTakenOverOnlyOnSameHost(t *testing.T) {
	origAlive := processAlive
	processAlive = func(int) bool { return false }
	t.Cleanup(func() { processAlive = origAlive })
	host, _ := hostname()

	dir := t.TempDir()
	writeHolder(t, dir, Holder{PID: 999999, Host: host, Started: time.Now()})
	unlock, _, err := Lock("me", dir)
	if err != nil {
		t.Fatal("stale lock from a dead process was not taken over:", err)
	}
	unlock()

	// Another machine's lock (e.g. on a network share) is never broken.
	writeHolder(t, dir, Holder{PID: 1, Host: "other-machine", Started: time.Now()})
	if _, _, err := Lock("me", dir); err == nil || !strings.Contains(err.Error(), "other-machine") {
		t.Fatalf("expected other host's lock to hold: %v", err)
	}

	// A live process's lock holds.
	processAlive = func(int) bool { return true }
	writeHolder(t, dir, Holder{PID: 4242, Host: host, Started: time.Now()})
	if _, _, err := Lock("me", dir); err == nil || !strings.Contains(err.Error(), "4242") {
		t.Fatalf("expected live lock to hold: %v", err)
	}

	// An unreadable lock file is treated as held.
	os.WriteFile(filepath.Join(dir, LockName), []byte("garbage"), 0o644)
	if _, _, err := Lock("me", dir); err == nil {
		t.Fatal("expected garbage lock to hold")
	}
}

func TestUnlockLeavesSomeoneElsesLock(t *testing.T) {
	dir := t.TempDir()
	unlock, _, err := Lock("me", dir)
	if err != nil {
		t.Fatal(err)
	}
	writeHolder(t, dir, Holder{PID: 1, Host: "other", Started: time.Now()})
	unlock()
	if _, err := os.Stat(filepath.Join(dir, LockName)); err != nil {
		t.Error("released a lock it no longer owned")
	}
}

func TestReadOnlyFolderIsSkipped(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs POSIX permissions and a non-root user")
	}
	dir := t.TempDir()
	os.Chmod(dir, 0o555)
	t.Cleanup(func() { os.Chmod(dir, 0o755) })
	unlock, skipped, err := Lock("me", dir)
	if err != nil || len(skipped) != 1 || skipped[0] != dir {
		t.Fatalf("err %v skipped %v", err, skipped)
	}
	unlock()
}

func TestFreeSpaceAndSameDrive(t *testing.T) {
	dir := t.TempDir()
	free, err := FreeSpace(filepath.Join(dir, "not", "yet", "created"))
	if err != nil || free <= 0 {
		t.Fatalf("free %d err %v", free, err)
	}
	same, err := SameDrive(dir, filepath.Join(dir, "sub"))
	if err != nil || !same {
		t.Fatalf("same %v err %v", same, err)
	}
}

func readLines(t *testing.T, p string) []Record {
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	var out []Record
	for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
		var r Record
		if err := json.Unmarshal([]byte(l), &r); err != nil {
			t.Fatalf("bad line %q: %v", l, err)
		}
		out = append(out, r)
	}
	return out
}

func TestRunLogLinesAndNames(t *testing.T) {
	dir := t.TempDir()
	when := time.Date(2026, 12, 14, 8, 0, 0, 0, time.UTC)
	l, err := OpenRunLog(dir, "fc", when, map[string]string{"v": "1"})
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(l.Path()) != "fc-20261214-080000.jsonl" {
		t.Errorf("name %s", l.Path())
	}
	l.Event("decide", "a.mkv", "Kept AV1\nbecause", map[string]int{"x": 1})
	if err := l.Step(Record{Op: "move", Src: "s", Dest: "d", State: Started}); err != nil {
		t.Fatal(err)
	}
	if err := l.Close("bye", nil); err != nil {
		t.Fatal(err)
	}
	l.Event("late", "", "ignored after close", nil)
	recs := readLines(t, l.Path())
	kinds := []string{}
	for _, r := range recs {
		kinds = append(kinds, r.Kind)
	}
	if strings.Join(kinds, ",") != "run,decide,step,end" {
		t.Errorf("kinds %v", kinds)
	}
	if recs[1].File != "a.mkv" || recs[1].Msg != "Kept AV1\nbecause" || recs[2].Src != "s" || recs[3].Msg != "bye" {
		t.Errorf("records %+v", recs)
	}
	l2, err := OpenRunLog(dir, "fc", when, nil)
	if err != nil || filepath.Base(l2.Path()) != "fc-20261214-080000-2.jsonl" {
		t.Fatalf("second log %v %v", l2.Path(), err)
	}
	l2.Close("", nil)

	var nilLog *RunLog
	nilLog.Event("x", "", "", nil)
	if nilLog.Step(Record{}) != nil || nilLog.Close("", nil) != nil || nilLog.Path() != "" {
		t.Error("nil log should do nothing")
	}
}

func TestPendingStepsFromInterruptedRun(t *testing.T) {
	dir := t.TempDir()
	when := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)

	// A finished run: nothing pending, even with a started step.
	done, _ := OpenRunLog(dir, "fc-report", when, nil)
	done.Step(Record{Op: "move", Src: "x", Dest: "y", State: Started})
	done.Close("", nil)

	// A crashed run: three steps in different states, and a torn last line.
	crashed, _ := OpenRunLog(dir, "fc-report", when.Add(time.Hour), nil)
	crashed.Step(Record{Op: "move", Src: "a", Dest: "A", State: Started})
	crashed.Step(Record{Op: "move", Src: "a", Dest: "A", State: Done})
	crashed.Step(Record{Op: "move", Src: "b", Dest: "B", State: Started})
	crashed.Step(Record{Op: "move", Src: "c", Dest: "C", State: Started})
	crashed.Step(Record{Op: "move", Src: "c", Dest: "C", State: Copied, SHA256: "abc"})
	crashed.f.WriteString(`{"kind":"step","op":"move","src":"d","dest":"D","sta`)
	crashed.f.Close()

	// Another tool's log is not looked at.
	os.WriteFile(filepath.Join(dir, "other.jsonl"), []byte(`{"kind":"step","op":"move","src":"z","state":"started"}`+"\n"), 0o644)

	pending, logs, err := PendingSteps("fc-", dir, dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(logs) != 1 || logs[0] != crashed.Path() {
		t.Fatalf("logs %v", logs)
	}
	if len(pending) != 2 || pending[0].Src != "b" || pending[0].State != Started ||
		pending[1].Src != "c" || pending[1].State != Copied || pending[1].SHA256 != "abc" || pending[1].Log != crashed.Path() {
		t.Fatalf("pending %+v", pending)
	}

	if err := MarkRecovered(crashed.Path(), []Record{{Op: "move", Src: "b", Dest: "B", State: Abandoned}}, "recovered"); err != nil {
		t.Fatal(err)
	}
	pending, logs, err = PendingSteps("fc-", dir)
	if err != nil || len(pending) != 0 || len(logs) != 0 {
		t.Fatalf("after recovery: %v %v %v", pending, logs, err)
	}
	if err := MarkRecovered(filepath.Join(dir, "missing.jsonl"), nil, ""); err == nil {
		t.Error("expected an error for a missing log")
	}
}
