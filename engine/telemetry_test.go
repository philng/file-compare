package engine

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/philng/file-compare/internal/safety"
)

func telemetryOf(t *testing.T, n string) []TelemetryRecord {
	t.Helper()
	recs, err := ReadTelemetry(n)
	if err != nil {
		t.Fatal(err)
	}
	return recs
}

func filesOf(recs []TelemetryRecord, runKind string) map[string]*FileTelemetry {
	out := map[string]*FileTelemetry{}
	for _, r := range recs {
		if r.Kind == "file" && r.RunKind == runKind {
			out[r.File.Rel] = r.File
		}
	}
	return out
}

// An encode records each file (its search, encode and check, and where
// the time went) and the run, in New's telemetry log.
func TestEncodeWritesTelemetry(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "s1", "e1.mkv"), 110, 100000)
	makeVideoFile(t, filepath.Join(o, "s1", "e2.mkv"), 113, 100000) // reaches the target above the group's CRF
	makeVideoFile(t, filepath.Join(o, "s1", "e3.mkv"), 107, 100000) // falls short at the group's CRF
	opts, _ := fakeOptions(t, fakeDefaults())
	opts.AlwaysEncode = true
	plan, err := BuildEncodePlan(o, n, "", opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := RunEncode(context.Background(), plan, EncodeRunOptions{Version: "1.2.3"}); err != nil {
		t.Fatal(err)
	}
	all := telemetryOf(t, n)
	var recs []TelemetryRecord
	tries := map[string]int{}
	for _, r := range all {
		if r.Kind == "try" {
			tries[r.Try.Rel]++
			if r.Try.CRF == 0 || r.Try.VMAF <= 0 || r.Try.PredictedBytes <= 0 || r.Try.Speed == 0 ||
				len(r.Try.Samples) != opts.Samples || r.Try.Samples[0].EncBytes <= 0 || r.Try.Samples[0].Frames == 0 ||
				r.Try.Samples[0].Seconds <= 0 || r.Try.Samples[1].Start <= r.Try.Samples[0].Start || r.Try.Samples[0].VMAFSec <= 0 ||
				(!r.Try.AllFrames && r.Try.Samples[0].EncodeSec <= 0) {
				t.Errorf("try %+v", r.Try)
			}
			continue
		}
		recs = append(recs, r)
	}
	if len(recs) != 4 {
		t.Fatalf("%d records: %+v", len(recs), recs)
	}
	run := recs[3]
	if run.Kind != "run" || run.RunKind != "encode" || run.Run.Outcome != "finished" || run.Run.Version != "1.2.3" ||
		run.Run.Files != 3 || run.Run.Encoded != 3 || run.Run.TargetVMAF != 95 || run.Run.Seconds <= 0 || run.Run.OutputBytes <= 0 {
		t.Errorf("run %+v", run.Run)
	}
	files := filesOf(recs, "encode")
	for rel, f := range files {
		if recs[0].RunID != run.RunID {
			t.Errorf("%s: run id %q, want %q", rel, recs[0].RunID, run.RunID)
		}
		if f.Status != "encoded" || f.OutputBytes <= 0 || f.PredictedBytes <= 0 || f.VMAF <= 0 || f.CheckEvery == 0 || f.CheckVMAF <= 0 {
			t.Errorf("%s: %+v", rel, f)
		}
		if f.SearchSec <= 0 || f.EncodeSec <= 0 || f.CheckSec <= 0 || f.TotalSec < f.SearchSec+f.EncodeSec+f.CheckSec-0.001 {
			t.Errorf("%s: times search %g encode %g check %g total %g", rel, f.SearchSec, f.EncodeSec, f.CheckSec, f.TotalSec)
		}
		if f.ProbeSec <= 0 || f.ExtractSec <= 0 || f.SampleVMAFSec <= 0 || f.VerifySec <= 0 ||
			f.ExtractSec+f.SampleEncodeSec+f.SampleVMAFSec > f.SearchSec {
			t.Errorf("%s: stages probe %g extract %g sample encode %g sample VMAF %g verify %g, search %g", rel, f.ProbeSec, f.ExtractSec, f.SampleEncodeSec, f.SampleVMAFSec, f.VerifySec, f.SearchSec)
		}
		if f.SampleEncodeSec <= 0 || f.SampleEncodeSec > f.SearchSec || f.TriesNew == 0 || f.Group == "" || f.Width == 0 || f.DurationSec <= 0 {
			t.Errorf("%s: %+v", rel, f)
		}
	}
	e1, e2, e3 := files["s1/e1.mkv"], files["s1/e2.mkv"], files["s1/e3.mkv"]
	for rel, f := range files {
		if tries[rel] < f.TriesNew {
			t.Errorf("%s: %d tries recorded, %d CRFs encoded", rel, tries[rel], f.TriesNew)
		}
	}
	if e1.StartFrom != FromSearch {
		t.Errorf("e1 started from %q", e1.StartFrom)
	}
	if e2.StartFrom != FromBatch || e2.StartCRF != 30 || !e2.StartPassed || e2.CRF <= 30 || e2.StartBytes <= e2.PredictedBytes {
		t.Errorf("e2: start %s CRF %d passed %v bytes %d, pick CRF %d bytes %d", e2.StartFrom, e2.StartCRF, e2.StartPassed, e2.StartBytes, e2.CRF, e2.PredictedBytes)
	}
	if e3.StartFrom != FromBatch || e3.StartCRF < 30 || e3.StartPassed || e3.CRF >= e3.StartCRF || e3.StartBytes >= e3.PredictedBytes {
		t.Errorf("e3: start %s CRF %d passed %v bytes %d, pick CRF %d bytes %d", e3.StartFrom, e3.StartCRF, e3.StartPassed, e3.StartBytes, e3.CRF, e3.PredictedBytes)
	}

	d := AnalyzeTelemetry(all)
	s := d.Savings
	if s.Files != 2 || s.Higher != 1 || s.Short != 1 || s.Saved != e2.StartBytes-e2.PredictedBytes || s.Spent != e3.PredictedBytes-e3.StartBytes {
		t.Errorf("savings %+v", s)
	}
	if len(d.Groups) != 1 || d.Groups[0].Higher != 1 || d.Groups[0].Short != 1 || d.Groups[0].Held != 0 {
		t.Errorf("groups %+v", d.Groups)
	}
	if len(d.SpreadVMAF) == 0 || len(d.Fewer) != opts.Samples-1 {
		t.Errorf("sample spread %v, fewer %+v", d.SpreadVMAF, d.Fewer)
	}
	var stages float64
	for _, st := range d.Time.Stages() {
		stages += st.Sec
	}
	if !near(stages, d.Time.Total()) || d.Time.Probe <= 0 || d.Time.SampleVMAF <= 0 {
		t.Errorf("stages add to %g, total %g", stages, d.Time.Total())
	}
	if d.Searched != 3 || d.Time.Search <= 0 || d.Time.Encode <= 0 || len(d.VMAFGap) != 3 || len(d.SampleSize) != 3 {
		t.Errorf("dashboard %+v", d)
	}

	// A second run appends; the log is never rewritten.
	if err := os.RemoveAll(filepath.Join(n, "s1")); err != nil {
		t.Fatal(err)
	}
	plan, _ = BuildEncodePlan(o, n, "", opts)
	if err := RunEncode(context.Background(), plan, EncodeRunOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, r := range telemetryOf(t, n)[len(all):] {
		if r.Kind == "try" {
			t.Errorf("rerun searched: %+v", r.Try)
		}
		recs = append(recs, r)
	}
	if len(recs) != 8 {
		t.Fatalf("after a second run: %d records", len(recs))
	}
	// Its CRFs came from the cache: no search, and no new start to count.
	if f := filesOf(recs[4:], "encode")["s1/e2.mkv"]; f.CRFFrom != FromCache || f.TriesNew != 0 || f.StartFrom != "" {
		t.Errorf("rerun e2: %+v", f)
	}
	if d := AnalyzeTelemetry(recs); d.Cached != 3 || d.Savings.Files != 2 || d.Runs != 2 {
		t.Errorf("after rerun: cached %d, savings %+v, runs %d", d.Cached, d.Savings, d.Runs)
	}
}

// A dry run records nothing.
func TestDryRunWritesNoTelemetry(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 100000)
	opts, _ := fakeOptions(t, fakeDefaults())
	plan, _ := BuildEncodePlan(o, n, "", opts)
	if err := RunEncode(context.Background(), plan, EncodeRunOptions{DryRun: true}); err != nil {
		t.Fatal(err)
	}
	if recs := telemetryOf(t, n); len(recs) != 0 {
		t.Errorf("%d records", len(recs))
	}
}

// A stopped run says so, and why.
func TestCancelledRunTelemetry(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 100000)
	makeVideoFile(t, filepath.Join(o, "b.mkv"), 110, 100000)
	opts, _ := fakeOptions(t, fakeDefaults())
	plan, _ := BuildEncodePlan(o, n, "", opts)
	ctx, cancel := context.WithCancelCause(context.Background())
	err := RunEncode(ctx, plan, EncodeRunOptions{OnEvent: func(e EncodeEvent) {
		if e.Kind == EncodeJobStarted {
			cancel(errors.New("stopped in the app: esc, then y"))
		}
	}})
	if err == nil {
		t.Fatal("no error after cancel")
	}
	recs := telemetryOf(t, n)
	last := recs[len(recs)-1]
	if last.Kind != "run" || last.Run.Outcome != "cancelled" || last.Run.Reason != "stopped in the app: esc, then y" || last.Run.Cancelled != 2 {
		t.Errorf("%+v", last.Run)
	}
}

// An estimate records its per-file predictions, and the dashboard scores
// them against the encode that follows.
func TestEstimateTelemetryAndAccuracy(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 100000)
	makeVideoFile(t, filepath.Join(o, "b.mkv"), 110, 110000)
	makeVideoFile(t, filepath.Join(o, "c.mkv"), 110, 120000)
	opts, _ := fakeOptions(t, fakeDefaults())
	opts.AlwaysEncode = true
	plan, _ := BuildEncodePlan(o, n, "", opts)
	est, err := EstimateEncode(context.Background(), plan, EstimateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	recs := telemetryOf(t, n)
	var er *EstimateTelemetry
	for _, r := range recs {
		if r.Kind == "estimate" {
			er = r.Estimate
		}
	}
	if er == nil || er.Files != 3 || er.Bytes != est.Bytes || len(er.Predictions) != 3 {
		t.Fatalf("estimate record %+v", er)
	}
	var sum int64
	for _, p := range er.Predictions {
		sum += p.Bytes
		if p.Seconds <= 0 || p.Tested != (p.Rel == "b.mkv") {
			t.Errorf("%+v", p)
		}
	}
	if sum != est.Bytes {
		t.Errorf("predictions add to %d, estimate %d", sum, est.Bytes)
	}
	if f := filesOf(recs, "estimate"); len(f) != 1 || f["b.mkv"] == nil || f["b.mkv"].SearchSec <= 0 {
		t.Errorf("estimate files %+v", f)
	}
	if last := recs[len(recs)-1]; last.Kind != "run" || last.RunKind != "estimate" || last.Run.Outcome != "finished" {
		t.Errorf("last %+v", last)
	}

	time.Sleep(10 * time.Millisecond) // the encode is after the estimate
	plan, _ = BuildEncodePlan(o, n, "", opts)
	if err := RunEncode(context.Background(), plan, EncodeRunOptions{}); err != nil {
		t.Fatal(err)
	}
	d := AnalyzeTelemetry(telemetryOf(t, n))
	if len(d.Estimates) != 1 {
		t.Fatalf("%d estimates", len(d.Estimates))
	}
	a := d.Estimates[0]
	if a.Predicted != 3 || a.Encoded != 3 || a.PredBytes != est.Bytes || a.ActBytes <= 0 || len(d.EstimateSize) != 3 {
		t.Errorf("accuracy %+v, %d size errors", a, len(d.EstimateSize))
	}
}

func near(a, b float64) bool { return a-b < 1e-9 && b-a < 1e-9 }

func rec(kind, run string, when time.Time) TelemetryRecord {
	return TelemetryRecord{Kind: kind, RunID: run, RunKind: strings.SplitN(run, "-", 2)[0], When: when}
}

// The analysis on hand-made records: time split, savings counted once
// per file, estimates matched to the encodes after them, VMAF gaps.
func TestAnalyzeTelemetry(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	var recs []TelemetryRecord
	add := func(r TelemetryRecord) { recs = append(recs, r) }

	e := rec("estimate", "estimate-1", t0)
	e.Estimate = &EstimateTelemetry{Mode: "VMAF 95", Files: 2, Bytes: 300, Predictions: []FilePrediction{
		{Rel: "a.mkv", Bytes: 100, Seconds: 50}, {Rel: "b.mkv", Bytes: 200, Seconds: 100}}}
	add(e)
	r := rec("run", "estimate-1", t0)
	r.Run = &RunTelemetry{Outcome: "finished", Seconds: 20}
	add(r)

	f := rec("file", "encode-1", t0.Add(time.Hour))
	f.File = &FileTelemetry{Rel: "a.mkv", Group: "g", Status: "encoded", SourceBytes: 1000, OutputBytes: 125, PredictedBytes: 110,
		CRF: 34, StartCRF: 30, StartFrom: FromBatch, StartBytes: 150, StartPassed: true, TriesNew: 2,
		VMAF: 95.5, CheckVMAF: 95, LowVMAF: 92, CheckLowVMAF: 91, CheckEvery: 5,
		SearchSec: 30, SampleEncodeSec: 20, EncodeSec: 40, PredictedEncodeSec: 44, CheckSec: 10, TotalSec: 85}
	add(f)
	// The same file searched again later: only its latest search counts
	// for the savings.
	f2 := rec("file", "encode-1", t0.Add(2*time.Hour))
	f2.File = &FileTelemetry{Rel: "a.mkv", Group: "g", Status: "failed", SourceBytes: 1000, PredictedBytes: 110,
		CRF: 34, StartCRF: 30, StartFrom: FromBatch, StartBytes: 160, StartPassed: true, TriesNew: 1, SearchSec: 10, TotalSec: 10}
	add(f2)
	g := rec("file", "encode-1", t0.Add(3*time.Hour))
	g.File = &FileTelemetry{Rel: "b.mkv", Group: "g", Status: "encoded", SourceBytes: 2000, OutputBytes: 250, PredictedBytes: 240,
		CRF: 28, StartCRF: 30, StartFrom: FromBatch, StartBytes: 200, StartPassed: false, TriesNew: 9, Remuxed: true,
		SearchSec: 60, EncodeSec: 5, PredictedEncodeSec: 100, TotalSec: 65}
	add(g)
	r = rec("run", "encode-1", t0.Add(3*time.Hour))
	r.Run = &RunTelemetry{Outcome: "finished", Seconds: 200, Files: 2, Encoded: 2, Started: t0.Add(time.Hour)}
	add(r)

	d := AnalyzeTelemetry(recs)
	if d.Runs != 2 || len(d.RunTimes) != 2 {
		t.Fatalf("runs %d", d.Runs)
	}
	enc := d.RunTimes[1].Time
	if enc.Search != 100 || enc.Encode != 45 || enc.Check != 10 || enc.Other != 45 || enc.SampleEncode != 20 {
		t.Errorf("encode run %+v", enc)
	}
	if d.Time.Other != 65 || d.Time.Total() != 220 {
		t.Errorf("total %+v", d.Time)
	}
	if d.Searched != 3 || d.Tries[2] != 1 || d.Tries[1] != 1 || d.Tries[maxTries] != 1 {
		t.Errorf("searched %d, tries %v", d.Searched, d.Tries)
	}
	s := d.Savings
	if s.Files != 2 || s.Higher != 1 || s.Saved != 50 || s.Short != 1 || s.Spent != 40 || s.SearchSec != 70 || s.SourceBytes != 3000 {
		t.Errorf("savings %+v", s)
	}
	if len(d.Groups) != 1 || d.Groups[0].SavedBytes != 10 || d.Groups[0].SearchSec != 100 {
		t.Errorf("groups %+v", d.Groups)
	}
	a := d.Estimates[0]
	// b was remuxed: its size counts, its time doesn't.
	if a.Encoded != 2 || a.PredBytes != 300 || a.ActBytes != 375 || a.TimeFiles != 1 || a.PredSec != 50 || a.ActSec != 40 {
		t.Errorf("estimate %+v", a)
	}
	if len(d.EstimateSize) != 2 || !near(d.EstimateSize[0], -20) || len(d.EstimateTime) != 1 || !near(d.EstimateTime[0], 25) {
		t.Errorf("estimate errors %v %v", d.EstimateSize, d.EstimateTime)
	}
	if len(d.SampleSize) != 2 || !near(d.SampleSize[0], -12) || len(d.SampleTime) != 1 || len(d.VMAFGap) != 1 || !near(d.VMAFGap[0], 0.5) || !near(d.LowGap[0], 1) {
		t.Errorf("sample errors %v %v gap %v %v", d.SampleSize, d.SampleTime, d.VMAFGap, d.LowGap)
	}

	page := RenderDashboard(d, "/media/new", t0)
	for _, want := range []string{"Where the time goes", "What the time goes on, step by step", "hits, misses", "Could fewer samples do?", "Estimate accuracy",
		"Sampled VMAF minus whole-file VMAF", "saved <b>50 B</b>", "<svg"} {
		if !strings.Contains(page, want) {
			t.Errorf("dashboard lacks %q", want)
		}
	}
}

// An estimate's prediction only counts for encodes after it, and the
// latest such estimate wins.
func TestEstimateMatchesLatestBefore(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	est := func(when time.Time, bytes int64) TelemetryRecord {
		r := rec("estimate", "estimate-x", when)
		r.Estimate = &EstimateTelemetry{Files: 1, Predictions: []FilePrediction{{Rel: "a.mkv", Bytes: bytes}}}
		return r
	}
	f := rec("file", "encode-1", t0.Add(90*time.Minute))
	f.File = &FileTelemetry{Rel: "a.mkv", Status: "encoded", OutputBytes: 100}
	recs := []TelemetryRecord{est(t0, 50), est(t0.Add(time.Hour), 110), f, est(t0.Add(2*time.Hour), 999)}
	d := AnalyzeTelemetry(recs)
	if d.Estimates[0].Encoded != 0 || d.Estimates[1].Encoded != 1 || d.Estimates[2].Encoded != 0 || len(d.EstimateSize) != 1 || d.EstimateSize[0] < 9.99 || d.EstimateSize[0] > 10.01 {
		t.Errorf("%+v %v", d.Estimates, d.EstimateSize)
	}
}

func TestReadTelemetrySkipsDamagedLines(t *testing.T) {
	dir := t.TempDir()
	if recs, err := ReadTelemetry(dir); err != nil || len(recs) != 0 {
		t.Fatalf("missing log: %v %v", recs, err)
	}
	data := `{"kind":"run","run_id":"encode-1","run":{"outcome":"finished"}}
{"kind":"file","run_id":"encode-1","fi
not json
{"kind":"file","run_id":"encode-1"}
{"kind":"file","run_id":"encode-1","file":{"rel":"a.mkv"}}
{"kind":"try","run_id":"encode-1","try":{"rel":"a.mkv","crf":30}}
`
	if err := os.WriteFile(filepath.Join(dir, TelemetryFile), []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	recs, err := ReadTelemetry(dir)
	if err != nil || len(recs) != 3 || recs[1].File.Rel != "a.mkv" || recs[2].Try.CRF != 30 {
		t.Errorf("%+v %v", recs, err)
	}
}

func TestWriteDashboard(t *testing.T) {
	dir := t.TempDir()
	path, err := WriteDashboard(dir, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	if !strings.Contains(string(b), "No telemetry yet") {
		t.Error("empty dashboard lacks its note")
	}
	// File names are escaped.
	f := rec("file", "encode-1", time.Now())
	f.File = &FileTelemetry{Rel: "<b>a.mkv", Group: "g", Status: "encoded", TriesNew: 1, SearchSec: 5}
	r := rec("run", "encode-1", time.Now())
	r.Run = &RunTelemetry{Outcome: "finished", Seconds: 5}
	page := RenderDashboard(AnalyzeTelemetry([]TelemetryRecord{f, r}), dir, time.Now())
	if strings.Contains(page, "<b>a.mkv") || !strings.Contains(page, "&lt;b&gt;a.mkv") {
		t.Error("file name not escaped")
	}
}

func TestHistogram(t *testing.T) {
	bars := histogram([]float64{-50, -30, 0, 4.9, 5, 31}, []float64{-30, 0, 5, 30}, "%")
	var got []string
	for _, b := range bars {
		got = append(got, b.Label+"="+trimFloat(b.Value))
	}
	want := "<-30=1 -30=1 +0=2 +5=1 ≥+30=1"
	if strings.Join(got, " ") != want {
		t.Errorf("got  %s\nwant %s", strings.Join(got, " "), want)
	}
	if bars[0].Text != "below -30%: 1 files" || bars[2].Text != "+0% to +5%: 2 files" || bars[4].Text != "+30% or more: 1 files" {
		t.Errorf("hover texts %q %q %q", bars[0].Text, bars[2].Text, bars[4].Text)
	}
}

// The fewer-samples comparison on hand-made samples: one sample far off
// the others moves every subset that keeps it.
func TestSampleSpread(t *testing.T) {
	ss := []SampleScore{
		{VMAF: 96, Frames: 100, SrcBytes: 1000, EncBytes: 300},
		{VMAF: 96, Frames: 100, SrcBytes: 1000, EncBytes: 300},
		{VMAF: 96, Frames: 100, SrcBytes: 1000, EncBytes: 300},
		{VMAF: 92, Frames: 100, SrcBytes: 1000, EncBytes: 500},
	}
	tr := rec("try", "encode-1", time.Now())
	tr.Try = &TryTelemetry{Rel: "a.mkv", CRF: 30, VMAF: 95, Samples: ss}
	reused := rec("try", "encode-1", time.Now())
	reused.Try = &TryTelemetry{Rel: "a.mkv", CRF: 31, Reused: true}
	run := rec("run", "encode-1", time.Now())
	run.Run = &RunTelemetry{Outcome: "finished", TargetVMAF: 95.5}
	d := AnalyzeTelemetry([]TelemetryRecord{tr, reused, run})
	if len(d.SpreadVMAF) != 1 || d.SpreadVMAF[0] != 4 || !near(d.SpreadSize[0], 20) || d.SampleCounts[4] != 1 {
		t.Fatalf("spread %v %v %v", d.SpreadVMAF, d.SpreadSize, d.SampleCounts)
	}
	if len(d.Fewer) != 3 {
		t.Fatalf("fewer %+v", d.Fewer)
	}
	one := d.Fewer[0]
	// All four: VMAF 95, size 35%. Each single sample: 96 (×3) or 92.
	if one.K != 1 || len(one.VMAFErr) != 4 || quantile(one.VMAFErr, 0.5) != 1 || quantile(one.VMAFErr, 1) != 3 {
		t.Errorf("one sample %+v", one)
	}
	// Target 95.5: all four fail it; the three single good samples pass.
	if one.Flips != 3 || one.Compared != 4 || one.Tries != 1 || one.FromOfMost != 4 {
		t.Errorf("flips %d of %d, tries %d of %d", one.Flips, one.Compared, one.Tries, one.FromOfMost)
	}
	three := d.Fewer[2]
	if three.K != 3 || len(three.VMAFErr) != 4 || !near(quantile(three.SizeErr, 1), 5) {
		t.Errorf("three samples %+v", three)
	}
	page := RenderDashboard(d, "/x", time.Now())
	if !strings.Contains(page, "1 tries on 4 samples") || !strings.Contains(page, "3 of 4 (75%)") {
		t.Error("fewer-samples table missing")
	}
}

func TestQuantile(t *testing.T) {
	v := []float64{5, 1, 4, 2, 3}
	if quantile(v, 0) != 1 || quantile(v, 0.5) != 3 || quantile(v, 0.9) != 5 || quantile(v, 1) != 5 || quantile(nil, 0.5) != 0 {
		t.Error(quantile(v, 0), quantile(v, 0.5), quantile(v, 0.9))
	}
}

// A restart skips the files already done before it starts: the run log
// counts them by reason, and the telemetry run record and the dashboard
// show them.
func TestSkippedBeforeStartRecorded(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "e1.mkv"), 110, 100000)
	makeVideoFile(t, filepath.Join(o, "e2.mkv"), 110, 100000)
	opts, _ := fakeOptions(t, fakeDefaults())
	opts.AlwaysEncode = true
	encode := func(log *safety.RunLog) {
		t.Helper()
		plan, err := BuildEncodePlan(o, n, "", opts)
		if err != nil {
			t.Fatal(err)
		}
		if err := RunEncode(context.Background(), plan, EncodeRunOptions{Log: log}); err != nil {
			t.Fatal(err)
		}
	}
	encode(nil)
	makeVideoFile(t, filepath.Join(o, "e3.mkv"), 110, 100000)
	logDir := t.TempDir()
	l, err := safety.OpenRunLog(logDir, "encode", time.Now(), nil)
	if err != nil {
		t.Fatal(err)
	}
	encode(l)
	if err := l.Close("", nil); err != nil {
		t.Fatal(err)
	}
	logText, err := os.ReadFile(l.Path())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(logText), "Skipping 2 files before starting: 2 already done") {
		t.Errorf("run log:\n%s", logText)
	}
	var last *RunTelemetry
	for _, r := range telemetryOf(t, n) {
		if r.Kind == "run" {
			last = r.Run
		}
	}
	if last == nil || last.Files != 1 || last.Encoded != 1 || last.Skipped != 0 || last.SkippedBefore != 2 || last.SkipReasons[SkipAlreadyDone] != 2 {
		t.Errorf("run %+v", last)
	}
	page := RenderDashboard(AnalyzeTelemetry(telemetryOf(t, n)), n, time.Now())
	for _, want := range []string{"What was skipped", "skipped <b>2</b> files: 2 already done", "0 + 2 before"} {
		if !strings.Contains(page, want) {
			t.Errorf("dashboard is missing %q", want)
		}
	}
}

func TestSkipReason(t *testing.T) {
	for _, c := range []struct {
		j    EncodeJob
		want string
	}{
		{EncodeJob{Status: EncodeDone}, ""},
		{EncodeJob{Status: EncodeSkipped, Note: "Already done: found in New"}, SkipAlreadyDone},
		{EncodeJob{Status: EncodeSkipped, Note: "Already AV1; not re-encoded"}, SkipAV1},
		{EncodeJob{Status: EncodeSkipped, NotWorth: true, Note: "Not worth encoding: …"}, SkipNotWorth},
		{EncodeJob{Status: EncodeSkipped, NotWorth: true, Note: "Too small"}, SkipNotWorth},
		{EncodeJob{Status: EncodeSkipped, Note: "Ambiguous: several files"}, SkipAmbiguous},
		{EncodeJob{Status: EncodeSkipped, Note: "VMAF 93 not reached even at CRF 10"}, SkipOutOfReach},
		{EncodeJob{Status: EncodeSkipped, Note: "Destination already exists; not overwritten"}, SkipDestExists},
		{EncodeJob{Status: EncodeSkipped, Note: "Dolby Vision profile 5"}, SkipDolbyVision},
		{EncodeJob{Status: EncodeSkipped, Note: "something else"}, SkipOther},
	} {
		if got := SkipReason(&c.j); got != c.want {
			t.Errorf("%q: %q, want %q", c.j.Note, got, c.want)
		}
	}
	if s := SkipText(map[string]int{"b": 2, "a": 2, "c": 5}); s != "5 c, 2 a, 2 b" {
		t.Errorf("%q", s)
	}
}
