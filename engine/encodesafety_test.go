package engine

import (
	"bufio"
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

func twoFileEncode(t *testing.T) (*EncodePlan, func() [][]string) {
	t.Helper()
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 100000)
	makeVideoFile(t, filepath.Join(o, "b.mkv"), 103, 100000) // a close call that loses
	opts, cmds := fakeOptions(t, DefaultEncodeOptions())
	opts.Batch = false
	plan, err := BuildEncodePlan(o, n, "", opts)
	if err != nil {
		t.Fatal(err)
	}
	return plan, cmds
}

func TestEncodeRefusesLockedFolders(t *testing.T) {
	plan, cmds := twoFileEncode(t)
	unlock, _, err := safety.Lock("filecompare move", plan.OriginalRoot, plan.NewRoot, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	err = RunEncode(context.Background(), plan, EncodeRunOptions{})
	var le *safety.LockedError
	if !errors.As(err, &le) {
		t.Fatalf("err %v, want a LockedError", err)
	}
	for _, j := range plan.Jobs {
		if j.Status != EncodeCancelled || !strings.Contains(j.Note, "Run stopped before this file") {
			t.Errorf("%s: %s %s", j.Name(), j.Status, j.Note)
		}
	}
	if len(fullEncodes(cmds())) != 0 {
		t.Error("encoded while another run held the folders")
	}
	// Once the other run ends, the encode can run, and it releases its
	// own lock when done.
	unlock()
	plan2, _ := BuildEncodePlan(plan.OriginalRoot, plan.NewRoot, "", plan.Options)
	if err := RunEncode(context.Background(), plan2, EncodeRunOptions{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(plan.NewRoot, safety.LockName)); !os.IsNotExist(err) {
		t.Errorf("lock left behind: %v", err)
	}
}

func TestEncodeStopsWhenNewIsFull(t *testing.T) {
	plan, cmds := twoFileEncode(t)
	plan.Options.AlwaysEncode = true
	old := freeSpace
	freeSpace = func(string) (int64, error) { return 1 << 20, nil }
	defer func() { freeSpace = old }()
	err := RunEncode(context.Background(), plan, EncodeRunOptions{})
	if !errors.Is(err, ErrNotEnoughSpace) {
		t.Fatalf("err %v", err)
	}
	a, b := plan.Jobs[0], plan.Jobs[1]
	if a.Status != EncodeFailed || !strings.Contains(a.Note, "New's drive") || !strings.Contains(a.Note, "1.00 MB is free") {
		t.Errorf("a: %s %s", a.Status, a.Note)
	}
	if b.Status != EncodeCancelled || !strings.Contains(b.Note, "not enough free space") {
		t.Errorf("b: %s %s", b.Status, b.Note)
	}
	if len(fullEncodes(cmds())) != 0 {
		t.Error("started an encode that could not fit")
	}

	// Enough space: the predicted size (60 KB) plus the margin fits.
	freeSpace = func(string) (int64, error) { return 300 << 20, nil }
	plan2, _ := BuildEncodePlan(plan.OriginalRoot, plan.NewRoot, "", plan.Options)
	if err := RunEncode(context.Background(), plan2, EncodeRunOptions{}); err != nil {
		t.Fatal(err)
	}
	// Unknown free space doesn't stop a run.
	freeSpace = func(string) (int64, error) { return 0, safety.ErrUnsupported }
	if err := checkEncodeSpace(plan2.Jobs[0]); err != nil {
		t.Error(err)
	}
}

func TestEncodeRunLog(t *testing.T) {
	plan, _ := twoFileEncode(t)
	when := time.Date(2026, 12, 14, 9, 30, 0, 0, time.UTC)
	log, err := OpenEncodeLog(plan, plan.NewRoot, when, "test")
	if err != nil {
		t.Fatal(err)
	}
	runErr := RunEncode(context.Background(), plan, EncodeRunOptions{Log: log})
	if err := CloseEncodeLog(log, plan, runErr); err != nil {
		t.Fatal(err)
	}
	if filepath.Base(log.Path()) != "filecompare-encode-20261214-093000.jsonl" {
		t.Errorf("log %s", log.Path())
	}
	f, err := os.Open(log.Path())
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	kinds := map[string][]safety.Record{}
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		var r safety.Record
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatal(err)
		}
		kinds[r.Kind] = append(kinds[r.Kind], r)
	}
	if len(kinds["run"]) != 1 || len(kinds["end"]) != 1 || !strings.Contains(kinds["end"][0].Msg, "1 encoded, 1 skipped (1 not worth encoding)") {
		t.Errorf("start/end: %+v %+v", kinds["run"], kinds["end"])
	}
	if len(kinds["vmaf"]) < 2 || kinds["vmaf"][0].File != "a.mkv" || !strings.Contains(kinds["vmaf"][0].Msg, "VMAF") {
		t.Errorf("vmaf: %+v", kinds["vmaf"])
	}
	if len(kinds["recheck"]) != 1 || kinds["recheck"][0].File != "b.mkv" {
		t.Errorf("recheck: %+v", kinds["recheck"])
	}
	if len(kinds["encode"]) != 1 || kinds["encode"][0].File != "a.mkv" {
		t.Errorf("encode: %+v", kinds["encode"])
	}
	if len(kinds["skip"]) != 1 || !strings.Contains(kinds["skip"][0].Msg, "Not worth encoding") {
		t.Errorf("skip: %+v", kinds["skip"])
	}
	steps := kinds["step"]
	if len(steps) != 2 || steps[0].Op != "encode" || steps[0].State != safety.Started || steps[1].State != safety.Done ||
		!strings.HasSuffix(steps[1].Dest, "a.mkv") {
		t.Errorf("steps: %+v", steps)
	}
	// Scans ignore the log.
	if !IsReportFile(filepath.Base(log.Path())) {
		t.Error("the log would be scanned")
	}
}
