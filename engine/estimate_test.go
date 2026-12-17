package engine

import (
	"context"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// The estimate searches one file per batch group (the median size),
// scales it to the group, saves the searches for the encode, and writes
// nothing into New.
func TestEstimateOneFilePerGroup(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	// One group of three similar files; the fake makes them all 1080p.
	makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 100000)
	makeVideoFile(t, filepath.Join(o, "b.mkv"), 110, 110000)
	makeVideoFile(t, filepath.Join(o, "c.mkv"), 110, 120000)
	opts, cmds := fakeOptions(t, fakeDefaults())
	opts.AlwaysEncode = true
	plan, err := BuildEncodePlan(o, n, "", opts)
	if err != nil {
		t.Fatal(err)
	}
	var rows []string
	est, err := EstimateEncode(context.Background(), plan, EstimateOptions{OnEvent: func(e EncodeEvent) {
		if e.Kind == EncodeSearchStep || e.Kind == EncodeSearchDone {
			rows = append(rows, SearchRow(e))
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	if est.Groups != 1 || len(est.Tested) != 1 || est.Tested[0].Source.Rel != "b.mkv" {
		t.Fatalf("groups %d, tested %v", est.Groups, est.Tested)
	}
	pick := est.Tested[0]
	ratio := float64(pick.PredictedBytes) / float64(pick.Source.Size)
	if est.Files != 3 || est.SourceBytes != 330000 || est.SkipFiles != 0 ||
		est.Bytes < int64(330000*ratio)-3 || est.Bytes > int64(330000*ratio) || est.Time <= 0 {
		t.Errorf("%+v", est)
	}
	if len(rows) < 2 || !strings.HasPrefix(rows[len(rows)-1], "→") {
		t.Errorf("rows %q", rows)
	}
	if len(fullEncodes(cmds())) != 0 {
		t.Error("estimate encoded a file")
	}
	// Each file's time is its running time × the measured speed cost.
	b := loadBatchState(plan)
	r, ok := b.predictRatio(pick.Speed, pick.Info)
	if want := time.Duration(3 * r * pick.Info.Duration * float64(time.Second)); !ok || (est.Time-want).Abs() > time.Microsecond {
		t.Errorf("time %s, want %s", est.Time, want)
	}

	// Each file's own time and size, in the plan's order, adding up to
	// the folder's.
	if len(est.Predictions) != 3 {
		t.Fatalf("predictions %+v", est.Predictions)
	}
	var sum time.Duration
	for i, rel := range []string{"a.mkv", "b.mkv", "c.mkv"} {
		p := est.Predictions[i]
		d, ok := est.FileTime(rel)
		want := time.Duration(p.Seconds * float64(time.Second))
		if p.Rel != rel || !ok || d != want || d <= 0 || p.Tested != (rel == "b.mkv") || p.Bytes <= 0 || p.Bytes >= p.SourceBytes {
			t.Errorf("%s: %+v, time %s %v", rel, p, d, ok)
		}
		sum += d
	}
	if (sum - est.Time).Abs() > time.Microsecond {
		t.Errorf("per-file times add up to %s, folder %s", sum, est.Time)
	}
	if _, ok := est.FileTime("nope.mkv"); ok {
		t.Error("time for a file not in the estimate")
	}
	if _, ok := (*EncodeEstimate)(nil).FileTime("a.mkv"); ok {
		t.Error("time from no estimate")
	}

	var out strings.Builder
	WriteEstimate(&out, est, nil)
	for _, want := range []string{"from 1 tested file(s)", "Encode  3 files", "of encoding", "time/run  file", "  b.mkv",
		"Per file: estimated encoding time", "      time        size    AV1 size  file"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in:\n%s", want, out.String())
		}
	}

	perFile := regexp.MustCompile(`(?m)^  +(<1 min|~[0-9hm ]+(min|m))  +[0-9.]+ [KMG]?B  +[0-9.]+ [KMG]?B  ([abc])\.mkv$`)
	if got := perFile.FindAllStringSubmatch(out.String(), -1); len(got) != 3 || got[0][3] != "a" || got[2][3] != "c" {
		t.Errorf("per-file rows %q in:\n%s", got, out.String())
	}

	// The encode takes the tested file's search from the cache.
	before := countVMAF(cmds())
	plan = runFake(t, o, n, opts)
	for _, j := range plan.Jobs {
		if j.Source.Rel == "b.mkv" && j.CRFFrom != FromCache {
			t.Errorf("b searched again: %s", j.CRFFrom)
		}
	}
	if countVMAF(cmds()) == before {
		t.Error("no scores for the other files")
	}
}

// Skipped files and groups that would lose count as skips.
func TestEstimateCountsSkips(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "small.mkv"), 110, 1000)
	makeVideoFile(t, filepath.Join(o, "lost.mkv"), 80, 100000) // loses at once
	opts, _ := fakeOptions(t, fakeDefaults())
	opts.MinSizeBytes = 5000
	plan, _ := BuildEncodePlan(o, n, "", opts)
	est, err := EstimateEncode(context.Background(), plan, EstimateOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if est.Files != 0 || est.SkipFiles != 2 || est.SkipBytes != 101000 || len(est.Tested) != 1 {
		t.Errorf("%+v", est)
	}
	var out strings.Builder
	WriteEstimate(&out, est, nil)
	if !strings.Contains(out.String(), "nothing predicted to be worth encoding") || !strings.Contains(out.String(), "Skip    2 files") {
		t.Error(out.String())
	}
}

func TestSearchTable(t *testing.T) {
	j := &EncodeJob{Source: &FileEntry{Rel: "a.mkv", Size: 1000 << 20}}
	h := SearchTableHeader()
	for _, col := range []string{"CRF", "speed", "VMAF", "worst 5%", "size", "size %", "time", "time/run"} {
		if !strings.Contains(h, col) {
			t.Errorf("header %q lacks %q", h, col)
		}
	}
	step := EncodeEvent{Kind: EncodeSearchStep, Job: j, CRF: 30, SVTSpeed: 4, VMAF: 93.456, LowVMAF: 90.1,
		Bytes: 400 << 20, Time: 42*time.Minute + 5*time.Second, Ratio: 1.4}
	row := SearchRow(step)
	for _, want := range []string{" 30      4   93.46     90.10", "400.00 MB", "40%", "42m05s", "1.4×"} {
		if !strings.Contains(row, want) {
			t.Errorf("row %q lacks %q", row, want)
		}
	}
	if len(row) < len(h)-2 || strings.Contains(row, "all frames") {
		t.Errorf("row %q", row)
	}
	step.AllFrames = true
	if !strings.HasSuffix(SearchRow(step), "  all frames") {
		t.Error(SearchRow(step))
	}
	done := step
	done.Kind, done.Stage = EncodeSearchDone, "highest CRF reaching VMAF 93"
	if r := SearchRow(done); !strings.HasPrefix(r, "→") || !strings.HasSuffix(r, "  highest CRF reaching VMAF 93") {
		t.Error(r)
	}
	done.CRF, done.Stage = -1, "VMAF 93 not reached even at CRF 10"
	if r := SearchRow(done); r != "→   –  VMAF 93 not reached even at CRF 10" {
		t.Errorf("%q", r)
	}
	for d, want := range map[time.Duration]string{45 * time.Second: "45s", 12*time.Minute + 2*time.Second: "12m02s", 65 * time.Minute: "1h05m"} {
		if got := ShortDuration(d); got != want {
			t.Errorf("%s: %q", d, got)
		}
	}
}

// Speed costs (encode seconds per pixel) add up over files and predict
// the time for any size.
func TestSpeedCost(t *testing.T) {
	b := &batchState{cache: crfCache{SpeedCost: map[string]speedCost{}}}
	hd := &MediaInfo{Width: 1920, Height: 1080, FrameRate: 24, Duration: 3600}
	uhd := &MediaInfo{Width: 3840, Height: 2160, FrameRate: 24, Duration: 3600}
	if _, ok := b.predictRatio(4, hd); ok {
		t.Error("predicted without a measurement")
	}
	b.measured(4, sampleResult{sizes: sampleSizes{Seconds: 80}, encodeTime: 160 * time.Second}, hd)  // 2×
	b.measured(4, sampleResult{sizes: sampleSizes{Seconds: 80}, encodeTime: 480 * time.Second}, uhd) // 6×: 1.5× per HD
	if r, ok := b.predictRatio(4, hd); !ok || r < 1.59 || r > 1.61 {                                 // 640 s over 5× the HD pixels of 80 s
		t.Errorf("HD %g %v", r, ok)
	}
	if r, _ := b.predictRatio(4, uhd); r < 6.39 || r > 6.41 {
		t.Errorf("4K %g", r)
	}
	if _, ok := b.predictRatio(6, hd); ok {
		t.Error("speed 6 predicted from speed 4")
	}
}

// Every row of the estimate table lines up with its header: the stats
// right-aligned under theirs, the file names in one column, a skipped
// file's too; colours don't move them.
func TestEstimateTableAligned(t *testing.T) {
	src := &FileEntry{Rel: "show/e1.mkv", Size: 1 << 30}
	info := &MediaInfo{Duration: 3600}
	jobs := []*EncodeJob{
		{Source: src, Info: info, Status: EncodeQueued, CRF: 30, Speed: 6, VMAF: 93.2, LowVMAF: 89.1, PredictedBytes: 400 << 20, TimeRatio: 2.4},
		{Source: &FileEntry{Rel: "film.mkv", Size: 9 << 30}, Info: info, Status: EncodeQueued, CRF: 8, Speed: 8, VMAF: 100, LowVMAF: 99,
			PredictedBytes: 8 << 30, TimeRatio: 12.5, Settled: "speed 8: speed 6 would take about 25.0× the running time (budget 4×)"},
		{Source: &FileEntry{Rel: "tiny.mkv", Size: 1}, Info: info, Status: EncodeSkipped, Note: "Not worth encoding"},
	}
	head := EstimateTableHeader(nil)
	fileCol := strings.Index(head, "file")
	for _, j := range jobs {
		row := EstimateRow(j, nil)
		if r := []rune(row); len(r) < fileCol || !strings.HasPrefix(string(r[fileCol:]), j.Name()) {
			t.Errorf("file not under its header:\n%s\n%s", head, row)
		}
		if j.Status == EncodeQueued {
			// "time/run" ends where the ratio ends.
			if end := strings.Index(head, "time/run") + len("time/run"); !strings.HasSuffix(string([]rune(row)[:end]), "×") {
				t.Errorf("ratio not under its header:\n%s\n%s", head, row)
			}
		}
	}
	var colored strings.Builder
	st := Styler(func(_ Column, cell string, _, _ bool) string { return "\x1b[1m" + cell + "\x1b[m" })
	WriteEstimate(&colored, &EncodeEstimate{Tested: jobs, Files: 2, SourceBytes: 10 << 30, Bytes: 8 << 30}, st)
	var plain strings.Builder
	WriteEstimate(&plain, &EncodeEstimate{Tested: jobs, Files: 2, SourceBytes: 10 << 30, Bytes: 8 << 30}, nil)
	if stripped := regexp.MustCompile("\x1b\\[[0-9;]*m").ReplaceAllString(colored.String(), ""); stripped != plain.String() {
		t.Errorf("colours changed the text:\n%s\n%s", stripped, plain.String())
	}
	if !strings.Contains(colored.String(), "\x1b[1m") {
		t.Error("no colour")
	}
}

// Each search row says whether its CRF passed, and what fell short when
// it didn't; the failing score is marked for colouring.
func TestSearchRowResult(t *testing.T) {
	j := &EncodeJob{Source: &FileEntry{Rel: "a.mkv", Size: 1000}}
	if h := SearchTableHeader(); !strings.HasSuffix(h, "time/run  result") {
		t.Errorf("header %q", h)
	}
	for _, tc := range []struct {
		mean, low bool
		want      string
		failCells int
	}{{true, true, "✓ pass", 0}, {false, true, "✗ VMAF low", 1}, {true, false, "✗ 5% low", 1}, {false, false, "✗ both low", 2}} {
		e := EncodeEvent{Kind: EncodeSearchStep, Job: j, CRF: 30, SVTSpeed: 6, VMAF: 93, LowVMAF: 88, MeanPass: tc.mean, LowPass: tc.low}
		if row := SearchRow(e); !strings.HasSuffix(row, tc.want) {
			t.Errorf("%v %v: %q", tc.mean, tc.low, row)
		}
		fails, passes := 0, 0
		StyledSearchRow(e, func(col Column, cell string, _, _ bool) string {
			switch col {
			case ColFail:
				fails++
			case ColPass:
				passes++
			}
			return cell
		})
		// The failing scores, and the result itself.
		if wantFails := tc.failCells + map[bool]int{true: 0, false: 1}[tc.mean && tc.low]; fails != wantFails || passes != map[bool]int{true: 1, false: 0}[tc.mean && tc.low] {
			t.Errorf("%v %v: %d fail cells, %d pass", tc.mean, tc.low, fails, passes)
		}
	}
	// The result lines up under its header, with a note after it.
	e := EncodeEvent{Kind: EncodeSearchDone, Job: j, CRF: 30, SVTSpeed: 6, MeanPass: true, LowPass: true, Stage: "highest CRF reaching VMAF 93"}
	h, row := SearchTableHeader(), SearchRow(e)
	if col := strings.Index(h, "result"); !strings.HasPrefix(string([]rune(row)[col:]), "✓ pass      highest CRF") {
		t.Errorf("\n%s\n%s", h, row)
	}
}

// Every column of the search and estimate tables ends where its header
// ends, whatever the values' widths, and the columns are set off by the
// same gap.
func TestTablesLineUp(t *testing.T) {
	ends := func(line string) []int {
		var out []int
		r := []rune(line)
		for i := range r {
			if r[i] != ' ' && (i+1 == len(r) || r[i+1] == ' ') {
				out = append(out, i)
			}
		}
		return out
	}
	j := &EncodeJob{Source: &FileEntry{Rel: "a.mkv", Size: 1 << 40}, Info: &MediaInfo{Duration: 7200}}
	h := ends(SearchTableHeader())
	h = append(h[:3], h[4:]...) // "worst 5%" is two words
	h = append(h[:5], h[6:]...) // and "size %"
	for _, e := range []EncodeEvent{
		{Kind: EncodeSearchStep, Job: j, CRF: 9, SVTSpeed: 4, VMAF: 100, LowVMAF: 9.5, Bytes: 1023 << 30, Time: 99 * time.Hour, Ratio: 49.5, MeanPass: true, LowPass: true},
		{Kind: EncodeSearchStep, Job: j, CRF: 45, SVTSpeed: 13, VMAF: 93.4, LowVMAF: 88, Bytes: 5 << 20, Time: 5 * time.Second, Ratio: 0.1, Why: "start (suits 1080p)"},
	} {
		row := []rune(SearchRow(e))
		for i, col := range h[:8] { // the stat columns are right-aligned
			if row[col] == ' ' || row[col+1] != ' ' {
				t.Errorf("column %d doesn't end at %d, as its header does:\n%s\n%s", i, col, SearchTableHeader(), string(row))
			}
		}
		if at := strings.Index(SearchTableHeader(), "result"); row[at] != '✓' && row[at] != '✗' {
			t.Errorf("result not under its header:\n%s\n%s", SearchTableHeader(), string(row))
		}
	}
	if !strings.Contains(SearchTableHeader(), "CRF  speed    VMAF  worst 5%") {
		t.Errorf("uneven gaps: %q", SearchTableHeader())
	}
}

// Every CRF a search measures is kept, so an estimate at another target
// picks from them and encodes only what it lacks; it compares itself with
// the estimate before, and predicts other targets without encoding.
func TestEstimatesReuseMeasurements(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 100000)
	opts, cmds := fakeOptions(t, fakeDefaults()) // target 95: CRF 30
	opts.AlwaysEncode = true
	estimate := func(o2 EncodeOptions) (*EncodeEstimate, string) {
		t.Helper()
		plan, err := BuildEncodePlan(o, n, "", o2)
		if err != nil {
			t.Fatal(err)
		}
		est, err := EstimateEncode(context.Background(), plan, EstimateOptions{})
		if err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		WriteEstimate(&out, est, nil)
		return est, out.String()
	}
	first, out := estimate(opts)
	if first.Reused != 0 || first.Ran == 0 || first.Previous != nil || strings.Contains(out, "Compared with") {
		t.Fatalf("first: %d reused, %d ran:\n%s", first.Reused, first.Ran, out)
	}
	// The what-if table: CRF 30 passes 94 too, but only 34 was tried
	// above it, so the file could be smaller there; 96 is met by a lower
	// CRF the search tried on its way, at a bigger size.
	w := first.WhatIf
	if len(w) != 5 || !w[2].Current || w[2].Open != 0 || w[0].Open != 1 || w[0].Bytes != w[2].Bytes || w[4].Bytes <= w[2].Bytes || w[4].Missing != 0 {
		t.Errorf("what-if %+v", w)
	}
	for _, want := range []string{"Other targets, from the measurements so far", "this estimate's target", "could be smaller: 1 group(s) not measured at higher CRFs"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}

	// A lower target: no full-frame score is saved at a CRF above 30, so
	// some tries are new, but the ones measured before are reused.
	before := countVMAF(cmds())
	lower := opts
	lower.TargetVMAF = 94
	second, out := estimate(lower)
	if second.Reused == 0 || second.Tested[0].CRF != 32 {
		t.Errorf("second: %d reused, %d ran, CRF %d", second.Reused, second.Ran, second.Tested[0].CRF)
	}
	if second.Previous == nil || second.Previous.Tested[0].CRF != 30 {
		t.Fatalf("previous %+v", second.Previous)
	}
	for _, want := range []string{"Compared with the estimate of", "before ", "target VMAF 95", "now    target VMAF 94", "a.mkv: CRF 30 at speed 4", "-> CRF 32 at speed 4", "came from measurements saved by earlier searches"} {
		if !strings.Contains(out, want) {
			t.Errorf("no %q in:\n%s", want, out)
		}
	}
	ran := countVMAF(cmds()) - before

	// Back to 95: every try is saved now, so nothing is encoded or scored
	// (the cache's pick was replaced by the 94 search, so it searches).
	before = countVMAF(cmds())
	third, out := estimate(opts)
	if third.Ran != 0 || countVMAF(cmds()) != before || third.Tested[0].CRF != 30 {
		t.Errorf("third: %d reused, %d ran, %d scored (second scored %d), CRF %d", third.Reused, third.Ran, countVMAF(cmds())-before, ran, third.Tested[0].CRF)
	}
	if !strings.Contains(out, "same settings") && !strings.Contains(out, "now    target VMAF 95") {
		t.Errorf("comparison:\n%s", out)
	}

	// Other encoder settings (film grain) measure something else: no reuse.
	grain := opts
	grain.FilmGrain = 20
	if fourth, _ := estimate(grain); fourth.Reused != 0 {
		t.Errorf("grain change reused %d", fourth.Reused)
	}
}

// Per-file times read as a rough duration, and "–" when there is none.
func TestEstimatedTimeText(t *testing.T) {
	for _, c := range []struct {
		d    time.Duration
		ok   bool
		want string
	}{
		{0, false, "–"},
		{20 * time.Second, true, "<1 min"},
		{12*time.Minute + 20*time.Second, true, "~12 min"},
		{3*time.Hour + 20*time.Minute, true, "~3h 20m"},
	} {
		if got := EstimatedTimeText(c.d, c.ok); got != c.want {
			t.Errorf("%s %v: %q, want %q", c.d, c.ok, got, c.want)
		}
	}
	if d, ok := (FilePrediction{Seconds: 90}).Duration(); !ok || d != 90*time.Second {
		t.Errorf("90 s: %s %v", d, ok)
	}
	if _, ok := (FilePrediction{}).Duration(); ok {
		t.Error("a prediction with no time has one")
	}
}

// A file with no speed measured to predict it from shows "–" and a note.
func TestPerFileWithoutTime(t *testing.T) {
	est := &EncodeEstimate{Files: 2, SourceBytes: 3000, Bytes: 1500, Time: 2 * time.Hour, Predictions: []FilePrediction{
		{Rel: "a.mkv", SourceBytes: 1000, Bytes: 500, Seconds: 7200},
		{Rel: "b.mkv", SourceBytes: 2000, Bytes: 1000},
	}}
	var out strings.Builder
	WriteEstimate(&out, est, nil)
	for _, want := range []string{"   ~2h 00m", "         –", "no time yet for 1 file(s)"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in:\n%s", want, out.String())
		}
	}
}
