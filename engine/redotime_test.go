package engine

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/philng/file-compare/internal/fakeff"
)

// A redo's cost is recorded apart: its search, and the encode, check and
// verifying of the attempt it threw away. The kept attempt's times are
// not in it.
func TestRedoTimeRecorded(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 100000)
	opts, _ := fakeOptions(t, fakeDefaults())
	t.Setenv(fakeff.EnvFullVMAFDrop, "3") // the first pick falls short
	t.Setenv(fakeff.EnvSlowMS, "20")      // full encodes take ~80 ms each
	plan, err := BuildEncodePlan(o, n, "", opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := RunEncode(context.Background(), plan, EncodeRunOptions{}); err != nil {
		t.Fatal(err)
	}
	j := plan.Jobs[0]
	if j.Redos != 1 {
		t.Fatalf("%d redos", j.Redos)
	}
	if j.RedoSearchTime <= 0 || j.RedoSearchTime >= j.SearchTime {
		t.Errorf("redo search %s of %s", j.RedoSearchTime, j.SearchTime)
	}
	// Two encodes of about the same length: the thrown-away one is about
	// half, and never all of it.
	if j.RedoEncodeTime < 60*time.Millisecond || j.RedoEncodeTime >= j.FullEncodeTime || j.FullEncodeTime-j.RedoEncodeTime < 60*time.Millisecond {
		t.Errorf("redo encode %s of %s", j.RedoEncodeTime, j.FullEncodeTime)
	}
	if j.RedoCheckTime <= 0 || j.RedoCheckTime >= j.CheckTime || j.RedoVerifyTime <= 0 || j.RedoVerifyTime >= j.Stages.Verify {
		t.Errorf("redo check %s of %s, verify %s of %s", j.RedoCheckTime, j.CheckTime, j.RedoVerifyTime, j.Stages.Verify)
	}
	f := filesOf(telemetryOf(t, n), "encode")["a.mkv"]
	if f == nil || !f.RedoKnown() || f.RedoEncodeSec <= 0 || f.RedoSearchSec <= 0 || f.RedoCheckSec <= 0 {
		t.Fatalf("telemetry %+v", f)
	}
	d := AnalyzeTelemetry(telemetryOf(t, n))
	if d.Time.RedoFiles != 1 || d.Time.RedoEstimated != 0 || d.Time.RedoSearchUnknown != 0 || !near(d.Time.Redo(), f.RedoSec()) ||
		!near(d.Time.Ideal(), d.Time.Total()-f.RedoSec()) {
		t.Errorf("dashboard time %+v", d.Time)
	}
}

// A file with no redo records none.
func TestNoRedoNoRedoTime(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 100000)
	opts, _ := fakeOptions(t, fakeDefaults())
	plan, _ := BuildEncodePlan(o, n, "", opts)
	if err := RunEncode(context.Background(), plan, EncodeRunOptions{}); err != nil {
		t.Fatal(err)
	}
	j := plan.Jobs[0]
	if j.Redos != 0 || j.RedoSearchTime != 0 || j.RedoEncodeTime != 0 || j.RedoCheckTime != 0 || j.RedoVerifyTime != 0 {
		t.Errorf("redos %d: %s %s %s %s", j.Redos, j.RedoSearchTime, j.RedoEncodeTime, j.RedoCheckTime, j.RedoVerifyTime)
	}
	d := AnalyzeTelemetry(telemetryOf(t, n))
	if d.Time.RedoFiles != 0 || d.Time.Redo() != 0 || d.Time.Ideal() != d.Time.Total() {
		t.Errorf("dashboard time %+v", d.Time)
	}
	page := RenderDashboard(d, n, time.Now())
	if !strings.Contains(page, "No redos: the ideal time is the time recorded") {
		t.Error("no-redo note missing")
	}
}

// Older records with redos but no redo fields: the encodes, checks and
// verifying are split evenly over the attempts, and the page says it's
// an estimate and that the redo searches aren't known.
func TestRedoTimeEstimatedForOldRecords(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	old := rec("file", "encode-1", t0)
	old.File = &FileTelemetry{Rel: "old.mkv", Status: "encoded", Redos: 2, Note: "Redo 1: …; Redo 2: …",
		SearchSec: 100, EncodeSec: 300, CheckSec: 60, VerifySec: 3, TotalSec: 463}
	cur := rec("file", "encode-1", t0.Add(time.Minute))
	cur.File = &FileTelemetry{Rel: "new.mkv", Status: "encoded", Redos: 1, Note: "Redo 1: …",
		SearchSec: 50, EncodeSec: 200, CheckSec: 40, VerifySec: 2, TotalSec: 292,
		RedoSearchSec: 20, RedoEncodeSec: 90, RedoCheckSec: 19, RedoVerifySec: 1}
	clean := rec("file", "encode-1", t0.Add(2*time.Minute))
	clean.File = &FileTelemetry{Rel: "clean.mkv", Status: "encoded", SearchSec: 10, EncodeSec: 100, CheckSec: 20, TotalSec: 130}
	run := rec("run", "encode-1", t0.Add(3*time.Minute))
	run.Run = &RunTelemetry{Outcome: "finished", Seconds: 900}
	if old.File.RedoKnown() || !cur.File.RedoKnown() || !clean.File.RedoKnown() {
		t.Fatal("RedoKnown")
	}
	d := AnalyzeTelemetry([]TelemetryRecord{old, cur, clean, run})
	ts := d.Time
	// old: 2 of 3 attempts thrown away: 200 encode, 40 check, 2 verify.
	wantEst := 200.0 + 40 + 2
	if ts.RedoFiles != 2 || ts.RedoSearchUnknown != 1 || !near(ts.RedoEstimated, wantEst) ||
		!near(ts.RedoEncode, 200+90) || !near(ts.RedoCheck, 40+19) || !near(ts.RedoSearch, 20) || !near(ts.Redo(), wantEst+130) {
		t.Errorf("time %+v", ts)
	}
	if len(d.RunTimes) != 1 || !near(d.RunTimes[0].Time.Redo(), ts.Redo()) {
		t.Errorf("run times %+v", d.RunTimes)
	}
	page := RenderDashboard(d, "/n", time.Now())
	for _, want := range []string{"Redos, and the time without them", "Redos on <b>2</b> files cost about", "Ideal total (no redos)",
		"Estimated: ", "Their redo searches (1 files)", "Thrown-away encodes", ">~"} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
}
