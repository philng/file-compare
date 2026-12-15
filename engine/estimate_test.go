package engine

import (
	"context"
	"path/filepath"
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
	r, ok := b.predictRatio(6, pick.Info)
	if want := time.Duration(3 * r * pick.Info.Duration * float64(time.Second)); !ok || (est.Time-want).Abs() > time.Microsecond {
		t.Errorf("time %s, want %s", est.Time, want)
	}

	var out strings.Builder
	WriteEstimate(&out, est)
	for _, want := range []string{"from 1 tested file(s)", "Encode 3 files:", "tested b.mkv: CRF ", "speed 6", "to encode ("} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("no %q in:\n%s", want, out.String())
		}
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
	WriteEstimate(&out, est)
	if !strings.Contains(out.String(), "Nothing predicted to be worth encoding") || !strings.Contains(out.String(), "Skip 2 files") {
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
	for _, want := range []string{"  30     4  93.46    90.10", "400.00 MB", "40%", "42m05s", "1.4×"} {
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
	if r := SearchRow(done); r != "→    –  VMAF 93 not reached even at CRF 10" {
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
