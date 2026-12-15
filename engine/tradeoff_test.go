package engine

import (
	"context"
	"strings"
	"testing"
	"time"
)

// curveSearcher scores CRFs on a synthetic curve: VMAF mean(c), worst 5%
// two points lower, size size(c) bytes, and encodes taking ratio(speed)
// times the 80 s of samples.
func curveSearcher(o EncodeOptions, mean func(c int) float64, size func(c int) int64, ratio func(speed int) float64) (*searcher, *[]int) {
	var tries []int
	return &searcher{o: o, tried: map[int]sampleResult{}, emit: func(EncodeEvent) {},
		measure: func(o EncodeOptions, c int) sampleResult {
			tries = append(tries, c)
			secs := 80.0
			return sampleResult{vmaf: mean(c), low: mean(c) - 2,
				sizes:      sampleSizes{Src: 1000000, Enc: size(c), Seconds: secs},
				encodeTime: time.Duration(ratio(o.Preset) * secs * float64(time.Second))}
		}}, &tries
}

// A file whose last VMAF points are expensive settles below the target;
// one where they are cheap stays at the target.
func TestDiminishingReturns(t *testing.T) {
	o := DefaultEncodeOptions()             // target 93, 10% per point
	o.CloseEnoughVMAF, o.MaxVMAFDrop = 0, 2 // off by default: down to 91
	// Grainy: 0.45 points per CRF, size falling 7% per CRF: about 15%
	// saved per point lost, so it walks down to the floor.
	grainyMean := func(c int) float64 { return 93 - 0.45*float64(c-24) }
	grainySize := func(c int) int64 { return int64(500000 * pow(0.93, c-24)) }
	s, _ := curveSearcher(o, grainyMean, grainySize, func(int) float64 { return 1 })
	crf, r, note, err := s.quality(context.Background(), o.MinCRF, o.MaxCRF, 22)
	if err != nil {
		t.Fatal(err)
	}
	// CRF 24 reaches 93; 26 is 92.1, 28 is 91.2, 30 would be 90.3.
	if crf != 28 || s.targetCRF != 24 || r.vmaf < 91 || !strings.Contains(note, "settled at VMAF 91.2 (CRF 28)") {
		t.Errorf("grainy: CRF %d (target %d), VMAF %.2f, note %q", crf, s.targetCRF, r.vmaf, note)
	}

	// Clean: 0.7 points per CRF, size falling 3% per CRF: about 4% per
	// point, so it stays at the target's CRF.
	cleanMean := func(c int) float64 { return 93 - 0.7*float64(c-34) }
	cleanSize := func(c int) int64 { return int64(300000 * pow(0.97, c-34)) }
	s, _ = curveSearcher(o, cleanMean, cleanSize, func(int) float64 { return 1 })
	if crf, _, note, err := s.quality(context.Background(), o.MinCRF, o.MaxCRF, 22); err != nil || crf != 34 || note != "" {
		t.Errorf("clean: CRF %d, note %q, %v", crf, note, err)
	}

	// Off: the target's CRF.
	o.MaxVMAFDrop = 0
	s, _ = curveSearcher(o, grainyMean, grainySize, func(int) float64 { return 1 })
	if crf, _, _, err := s.quality(context.Background(), o.MinCRF, o.MaxCRF, 22); err != nil || crf != 24 {
		t.Errorf("off: CRF %d, %v", crf, err)
	}
}

// The search stops at a CRF that passes by less than the close-enough
// margin instead of testing its neighbours.
func TestCloseEnoughStopsEarly(t *testing.T) {
	o := DefaultEncodeOptions()
	o.MaxVMAFDrop = 0
	mean := func(c int) float64 { return 93.2 - 0.35*float64(c-22) } // 93.2 at the first try
	s, tries := curveSearcher(o, mean, func(c int) int64 { return int64(1000 * (70 - c)) }, func(int) float64 { return 1 })
	crf, _, _, err := s.quality(context.Background(), o.MinCRF, o.MaxCRF, 22)
	if err != nil || crf != 22 || len(*tries) != 1 {
		t.Errorf("CRF %d, tries %v, %v", crf, *tries, err)
	}
	o.CloseEnoughVMAF = 0
	s, tries = curveSearcher(o, mean, func(c int) int64 { return int64(1000 * (70 - c)) }, func(int) float64 { return 1 })
	if crf, _, _, err := s.quality(context.Background(), o.MinCRF, o.MaxCRF, 22); err != nil || crf != 22 || len(*tries) < 2 {
		t.Errorf("off: CRF %d, tries %v, %v", crf, *tries, err)
	}
}

// A file that would take longer than MaxEncodeRatio × its running time is
// searched again 2 speed steps faster, until it fits or reaches speed 8.
func TestEncodeRatioRaisesSpeed(t *testing.T) {
	o, _ := EncodeOptionsFor(PresetSmall) // speed 4, limit 4×
	// Each 2 speed steps halves the time: 9× at speed 4, 4.5× at 6, 2.25× at 8.
	ratio := func(speed int) float64 { return 9 / pow(2, (speed-4)/2) }
	mean := func(c int) float64 { return 100 - 0.3*float64(c) }
	size := func(c int) int64 { return int64(1000 * (70 - c)) }
	s, _ := curveSearcher(o, mean, size, ratio)
	crf, _, note, err := s.quality(context.Background(), o.MinCRF, o.MaxCRF, 22)
	if err != nil || crf < 0 || s.o.Preset != 8 || !strings.Contains(note, "speed 8: speed 4 would take about 9.0× the running time (limit 4×)") {
		t.Errorf("CRF %d, speed %d, note %q, %v", crf, s.o.Preset, note, err)
	}
	// Under the limit at speed 6.
	o.MaxEncodeRatio = 5
	s, _ = curveSearcher(o, mean, size, ratio)
	if _, _, _, err := s.quality(context.Background(), o.MinCRF, o.MaxCRF, 22); err != nil || s.o.Preset != 6 {
		t.Errorf("limit 5: speed %d, %v", s.o.Preset, err)
	}
	// Off.
	o.MaxEncodeRatio = 0
	s, _ = curveSearcher(o, mean, size, ratio)
	if _, _, note, err := s.quality(context.Background(), o.MinCRF, o.MaxCRF, 22); err != nil || s.o.Preset != 4 || strings.Contains(note, "speed") {
		t.Errorf("off: speed %d, note %q, %v", s.o.Preset, note, err)
	}
}

// The encode-time cap grows with the original's size: 2× per GiB, at
// least 1×, at most MaxEncodeRatio.
func TestEncodeRatioScalesWithSize(t *testing.T) {
	const gib = 1 << 30
	fast, _ := EncodeOptionsFor(PresetSmall)
	strict, _ := EncodeOptionsFor(PresetStrict)
	flat := fast
	flat.EncodeRatioPerGB = 0
	for _, tc := range []struct {
		o    EncodeOptions
		size int64
		want float64
	}{
		{fast, 200 << 20, 1}, {fast, gib / 2, 1}, {fast, gib, 2}, {fast, 3 * gib / 2, 3}, {fast, 2 * gib, 4}, {fast, 20 * gib, 4},
		{fast, 0, 4}, // size unknown
		{strict, 2 * gib, 4}, {strict, 3 * gib, 6}, {strict, 10 * gib, 6},
		{flat, 200 << 20, 4},
	} {
		if got := tc.o.EncodeRatioLimit(tc.size); got != tc.want {
			t.Errorf("max %g, %g per GiB, %d bytes: %g×, want %g×", tc.o.MaxEncodeRatio, tc.o.EncodeRatioPerGB, tc.size, got, tc.want)
		}
	}

	// At speed 4 the encode takes 3× the running time, 1.5× at 6, 0.75×
	// at 8: a 2 GiB file (4×) stays at speed 4, a 1 GiB file (2×) goes to
	// 6, a 300 MB file (1×) to 8.
	o, _ := EncodeOptionsFor(PresetSmall)
	ratio := func(speed int) float64 { return 3 / pow(2, (speed-4)/2) }
	mean := func(c int) float64 { return 100 - 0.3*float64(c) }
	size := func(c int) int64 { return int64(1000 * (70 - c)) }
	for _, tc := range []struct {
		bytes int64
		speed int
		note  string
	}{
		{2 * gib, 4, ""},
		{gib, 6, "speed 6: speed 4 would take about 3.0× the running time (limit 2×)"},
		{300 << 20, 8, "speed 8: speed 4 would take about 3.0× the running time (limit 1×)"},
	} {
		s, _ := curveSearcher(o, mean, size, ratio)
		s.fileBytes = tc.bytes
		_, _, note, err := s.quality(context.Background(), o.MinCRF, o.MaxCRF, 22)
		if err != nil || s.o.Preset != tc.speed || !strings.HasPrefix(note, tc.note) || (tc.note == "" && strings.Contains(note, "speed")) {
			t.Errorf("%d bytes: speed %d, note %q, %v", tc.bytes, s.o.Preset, note, err)
		}
	}
}

func TestTooLeanToEncode(t *testing.T) {
	o := DefaultEncodeOptions() // 50 MB, 0.05 bits per pixel for H.264
	hd := func(codec string) *MediaInfo {
		return &MediaInfo{Codec: codec, Width: 1920, Height: 1080, FrameRate: 24, Duration: 3600}
	}
	// 1080p24 for an hour: 1 GB is about 0.048 bits per pixel.
	const gb = 1 << 30
	for _, tc := range []struct {
		size  int64
		codec string
		want  string
	}{
		{40 << 20, "h264", "only 40.00 MB (smaller than 50.00 MB)"},
		{60 << 20, "h264", "already lean"}, // past the size cut-off, but lean
		{gb, "h264", "already lean, h264 at 0.048"},
		{2 * gb, "h264", ""},
		{gb, "hevc", ""}, // 0.048 is fine for HEVC: lean below 0.03
		{gb / 2, "hevc", "already lean, hevc at 0.024 bits per pixel (below 0.030)"},
		{gb, "mpeg2video", "already lean"},
		{gb / 4, "prores", ""}, // not judged
	} {
		got := tooLeanToEncode(o, tc.size, hd(tc.codec))
		if (tc.want == "") != (got == "") || !strings.Contains(got, tc.want) {
			t.Errorf("%d bytes %s: %q, want %q", tc.size, tc.codec, got, tc.want)
		}
	}
	o.AlwaysEncode = true
	if got := tooLeanToEncode(o, 1, hd("h264")); got != "" {
		t.Errorf("always encode: %q", got)
	}
	o.AlwaysEncode, o.MinSizeBytes, o.LeanBitsPerPixel = false, 0, 0
	if got := tooLeanToEncode(o, 1, hd("h264")); got != "" {
		t.Errorf("off: %q", got)
	}
}

// Small files are reported as not worth encoding, without samples.
func TestSmallFilesNotWorthEncoding(t *testing.T) {
	base := t.TempDir()
	o, n := base+"/o", base+"/n"
	makeVideoFile(t, o+"/a.mkv", 110, 100000)
	opts, cmds := fakeOptions(t, fakeDefaults())
	opts.MinSizeBytes = 200000
	plan := runFake(t, o, n, opts)
	if j := plan.Jobs[0]; j.Status != EncodeSkipped || !j.NotWorth || !strings.Contains(j.Note, "smaller than") {
		t.Errorf("%+v", j)
	}
	if countVMAF(cmds()) != 0 {
		t.Error("sampled a small file")
	}
}

func pow(x float64, n int) float64 {
	r := 1.0
	for ; n > 0; n-- {
		r *= x
	}
	for ; n < 0; n++ {
		r /= x
	}
	return r
}

// A settled result and the speed used show in the report's note and
// speed columns.
func TestReportShowsSettledAndSpeed(t *testing.T) {
	j := &EncodeJob{Source: &FileEntry{Rel: "a.mkv", Size: 100}, Info: &MediaInfo{}, Status: EncodeDone, CRF: 28, Speed: 8,
		Settled: "speed 8: speed 6 would take about 5.0× the running time (limit 4×)"}
	c := cellsOf(j)
	if c.speed != "8" || c.note != j.Settled {
		t.Errorf("%+v", c)
	}
	j.Note = "Dolby Vision layer dropped"
	if c := cellsOf(j); c.note != "Dolby Vision layer dropped; "+j.Settled {
		t.Errorf("note %q", c.note)
	}
}

// The pick is scored again on every frame; if it falls short there, the
// CRF steps down until it holds: the target, unless it had settled below.
func TestFullRescoreStepsDown(t *testing.T) {
	o := DefaultEncodeOptions()
	o.MaxVMAFDrop = 0
	mean := func(c int) float64 { return 100 - 0.25*float64(c) } // 93 at CRF 28
	s, _ := curveSearcher(o, mean, func(c int) int64 { return int64(1000 * (70 - c)) }, func(int) float64 { return 1 })
	inner := s.measure
	s.measure = func(o EncodeOptions, c int) sampleResult {
		r := inner(o, c)
		r.subsampled = true
		return r
	}
	// Every frame scores 0.6 lower than every 3rd: CRF 28 falls to 92.4,
	// and 25 (93.15) is the highest that holds.
	s.measureFull = func(_ EncodeOptions, c int) sampleResult {
		return sampleResult{vmaf: mean(c) - 0.6, low: mean(c) - 2.6}
	}
	crf, r, _, err := s.quality(context.Background(), o.MinCRF, o.MaxCRF, 22)
	if err != nil || crf != 25 || r.vmaf < o.TargetVMAF || r.subsampled {
		t.Errorf("CRF %d, VMAF %.2f, subsampled %v, %v", crf, r.vmaf, r.subsampled, err)
	}
}

// A batch group's CRF and speed are reused only within the file's own
// time budget: a smaller file in the group gets a tighter one.
func TestGroupChoiceRespectsTimeBudget(t *testing.T) {
	o, _ := EncodeOptionsFor(PresetSmall)
	g := groupChoice{CRF: 30, Speed: 4, VMAF: 93.4}
	r := sampleResult{vmaf: 93.5, low: 90, sizes: sampleSizes{Src: 1000, Enc: 400, Seconds: 20}, encodeTime: 50 * time.Second} // 2.5×
	for _, tc := range []struct {
		bytes int64
		want  bool
	}{{3 << 30, true}, {1 << 30, false}} {
		s := &searcher{o: o, fileBytes: tc.bytes}
		if got := s.fitsGroup(r, g); got != tc.want {
			t.Errorf("%d bytes: fits %v, want %v", tc.bytes, got, tc.want)
		}
	}
	// Too far above where the group settled, or below the target.
	s := &searcher{o: o, fileBytes: 3 << 30}
	if s.fitsGroup(sampleResult{vmaf: 95, low: 92, sizes: r.sizes, encodeTime: r.encodeTime}, g) ||
		s.fitsGroup(sampleResult{vmaf: 92.5, low: 90, sizes: r.sizes, encodeTime: r.encodeTime}, g) {
		t.Error("out-of-range score accepted")
	}
}
