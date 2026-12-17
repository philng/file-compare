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
	// The redo search's sample encodes are kept apart, inside both the
	// redo search and all sample encodes.
	if j.RedoSampleEncodeTime <= 0 || j.RedoSampleEncodeTime >= j.RedoSearchTime || j.RedoSampleEncodeTime >= j.SampleEncodeTime {
		t.Errorf("redo sample encodes %s of %s redo search, %s sample encodes", j.RedoSampleEncodeTime, j.RedoSearchTime, j.SampleEncodeTime)
	}
	f := filesOf(telemetryOf(t, n), "encode")["a.mkv"]
	if f == nil || !f.RedoKnown() || f.RedoEncodeSec <= 0 || f.RedoSearchSec <= 0 || f.RedoCheckSec <= 0 {
		t.Fatalf("telemetry %+v", f)
	}
	if f.RedoSampleEncodeSec == nil || !near(*f.RedoSampleEncodeSec, j.RedoSampleEncodeTime.Seconds()) {
		t.Errorf("telemetry redo sample encodes %v", f.RedoSampleEncodeSec)
	}
	d := AnalyzeTelemetry(telemetryOf(t, n))
	if d.Time.RedoFiles != 1 || d.Time.RedoEstimated != 0 || d.Time.RedoSearchUnknown != 0 || d.Time.RedoSampleUnknown != 0 ||
		!near(d.Time.RedoSampleEncode, *f.RedoSampleEncodeSec) || !near(d.Time.Redo(), f.RedoSec()) ||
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
	if j.Redos != 0 || j.RedoSearchTime != 0 || j.RedoEncodeTime != 0 || j.RedoCheckTime != 0 || j.RedoVerifyTime != 0 || j.RedoSampleEncodeTime != 0 {
		t.Errorf("redos %d: %s %s %s %s", j.Redos, j.RedoSearchTime, j.RedoEncodeTime, j.RedoCheckTime, j.RedoVerifyTime)
	}
	if f := filesOf(telemetryOf(t, n), "encode")["a.mkv"]; f == nil || f.RedoSampleEncodeSec != nil {
		t.Errorf("telemetry %+v", f)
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
		"Estimated: ", "Their redo searches (1 files)", "Thrown-away full encodes", ">~"} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
}

// A redo's close-call size re-check is part of its search: it counts in
// the redo search time, not outside every stage.
func TestRedoRecheckIsRedoSearchTime(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 100000)
	opts, _ := fakeOptions(t, fakeDefaults())
	// As in TestRedoThatWouldLoseIsSkipped, but at a 38% threshold the
	// redo's CRF 23 (35% margin) is a close call: re-checked on extra
	// samples, which take a while (200 ms each, so the re-check stands
	// well clear of the few milliseconds of bookkeeping between stages,
	// which a loaded machine under -race can stretch to tens).
	t.Setenv(fakeff.EnvFullVMAFDip, "8")
	t.Setenv(fakeff.EnvHardVMAFDrop, "4")
	t.Setenv(fakeff.EnvSlowMS, "20")
	t.Setenv(fakeff.EnvSlowExtraMS, "200")
	opts.ThresholdPercent = 38
	plan, err := BuildEncodePlan(o, n, "", opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := RunEncode(context.Background(), plan, EncodeRunOptions{}); err != nil {
		t.Fatal(err)
	}
	j := plan.Jobs[0]
	if j.Redos != 1 || j.ExtraSamples == 0 || j.Stages.Recheck <= 0 {
		t.Fatalf("redos %d, extra samples %d, re-check %s: %s", j.Redos, j.ExtraSamples, j.Stages.Recheck, j.Note)
	}
	if j.RedoSearchTime < j.Stages.Recheck || j.SearchTime < j.RedoSearchTime {
		t.Errorf("redo search %s, re-check %s, search %s", j.RedoSearchTime, j.Stages.Recheck, j.SearchTime)
	}
	// What no stage accounts for is far less than the re-check took.
	stray := j.EncodeTime - j.SearchTime - j.FullEncodeTime - j.CheckTime - j.Stages.Probe - j.Stages.Verify
	if stray > j.Stages.Recheck/2 {
		t.Errorf("%s of %s outside every stage; re-check took %s", stray, j.EncodeTime, j.Stages.Recheck)
	}
}

// The dashboard breaks the redo time out into sample encodes, full
// encodes and quality checks, overall and by run, and says when a file's
// redo search wasn't split.
func TestRedoBreakoutOnDashboard(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	sec := func(v float64) *float64 { return &v }
	a := rec("file", "encode-1", t0)
	a.File = &FileTelemetry{Rel: "a.mkv", Status: "encoded", Redos: 1, Note: "Redo 1: …",
		SearchSec: 60, SampleEncodeSec: 40, EncodeSec: 200, CheckSec: 40, VerifySec: 2, TotalSec: 302,
		RedoSearchSec: 30, RedoSampleEncodeSec: sec(18), RedoEncodeSec: 90, RedoCheckSec: 19, RedoVerifySec: 1}
	// Recorded after redo time but before its sample encodes were apart.
	b := rec("file", "encode-1", t0.Add(time.Minute))
	b.File = &FileTelemetry{Rel: "b.mkv", Status: "encoded", Redos: 1, Note: "Redo 1: …",
		SearchSec: 50, SampleEncodeSec: 30, EncodeSec: 100, CheckSec: 20, TotalSec: 170,
		RedoSearchSec: 25, RedoEncodeSec: 45, RedoCheckSec: 9}
	run1 := rec("run", "encode-1", t0.Add(2*time.Minute))
	run1.Run = &RunTelemetry{Outcome: "finished", Seconds: 500}
	c := rec("file", "encode-2", t0.Add(time.Hour))
	c.File = &FileTelemetry{Rel: "c.mkv", Status: "encoded", SearchSec: 10, EncodeSec: 100, CheckSec: 20, TotalSec: 130}
	run2 := rec("run", "encode-2", t0.Add(time.Hour+time.Minute))
	run2.Run = &RunTelemetry{Outcome: "finished", Seconds: 140}
	d := AnalyzeTelemetry([]TelemetryRecord{a, b, run1, c, run2})
	ts := d.Time
	if !near(ts.RedoSampleEncode, 18) || ts.RedoSampleUnknown != 1 || !near(ts.RedoSearchRest(), 55-18) ||
		!near(ts.RedoEncode, 135) || !near(ts.RedoCheck, 28) || !near(ts.Redo(), 55+135+28+1) {
		t.Errorf("time %+v", ts)
	}
	page := RenderDashboard(d, "/n", time.Now())
	for _, want := range []string{
		"Of that, sample encodes took <b>18s</b>, full encodes of the attempts thrown away <b>2m 15s</b> and their quality checks <b>28s</b>.",
		"Redo sample encodes", "Redo full encodes", "Redo quality checks", "Rest of the redo searches", "Share of redo time",
		"Redo time by run", "The redo searches of 1 files were recorded before",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	// Only the run with redos is in the by-run chart's table.
	byRun := page[strings.Index(page, "Redo time by run"):]
	byRun = byRun[:strings.Index(byRun, "</div>\n")]
	if !strings.Contains(byRun, "2026-12-01 10:00") || strings.Contains(byRun, "2026-12-01 11:00") {
		t.Errorf("by-run table %s", byRun)
	}
}
