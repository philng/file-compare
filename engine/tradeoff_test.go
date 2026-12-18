package engine

import (
	"context"
	"os"
	"path/filepath"
	"slices"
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

// The search stops at a CRF that passes by at most the close-enough
// margin (0.5 by default) instead of testing its neighbours.
func TestCloseEnoughStopsEarly(t *testing.T) {
	o := searchDefaults()
	o.FixedSpeed = true                                              // one speed: counting tries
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
	// 0.5 is the default: 93.45 at the first try stops there, 93.6 doesn't.
	o = searchDefaults()
	o.FixedSpeed = true
	if o.CloseEnoughVMAF != 0.5 {
		t.Fatalf("default close enough %g", o.CloseEnoughVMAF)
	}
	for _, tc := range []struct {
		first float64
		tries int
	}{{93.45, 1}, {93.5, 1}, {93.6, 2}} {
		mean := func(c int) float64 { return tc.first - 0.35*float64(c-22) }
		s, tries = curveSearcher(o, mean, func(c int) int64 { return int64(1000 * (70 - c)) }, func(int) float64 { return 1 })
		if crf, _, _, err := s.quality(context.Background(), o.MinCRF, o.MaxCRF, 22); err != nil || (tc.tries == 1) != (len(*tries) == 1) || (tc.tries == 1 && crf != 22) {
			t.Errorf("first try %g: CRF %d, tries %v, %v", tc.first, crf, *tries, err)
		}
	}
}

// halving is an encode ratio that halves every 2 speed steps from base at
// speed 6.
func halving(base float64) func(int) float64 {
	return func(speed int) float64 { return base / float64(int(1)<<((speed-4)/2)) * 2 }
}

// A file that would take longer than its time budget at speed 6 is
// searched again at speed 8, from the CRF it tried, and flagged if it is
// still over.
func TestOverBudgetGoesFaster(t *testing.T) {
	o, _ := EncodeOptionsFor(PresetSmall) // budget up to 4×
	o.Preset = 6                          // the steps from a middle speed
	mean := func(c int) float64 { return 100 - 0.3*float64(c) }
	size := func(c int) int64 { return int64(1000 * (70 - c)) }
	// 6× at speed 6, 3× at 8: fits after one step.
	s, tries := curveSearcher(o, mean, size, halving(6))
	crf, _, note, err := s.quality(context.Background(), o.MinCRF, o.MaxCRF, 22)
	if err != nil || crf < 0 || s.o.Preset != 8 || note != "speed 8: speed 6 would take about 6.0× the running time (budget 4×)" || (*tries)[1] != 22 {
		t.Errorf("CRF %d, speed %d, note %q, tries %v, %v", crf, s.o.Preset, note, *tries, err)
	}
	// 18× at 6, 9× at 8: still over at the fastest speed, and flagged.
	s, _ = curveSearcher(o, mean, size, halving(18))
	if _, _, note, err := s.quality(context.Background(), o.MinCRF, o.MaxCRF, 22); err != nil || s.o.Preset != 8 ||
		note != "speed 8: speed 6 would take about 18.0× the running time (budget 4×); over the time budget: about 9.0× the running time to encode (budget 4×)" {
		t.Errorf("still over: speed %d, note %q, %v", s.o.Preset, note, err)
	}
	// Within the budget, or with the budget off: speed 6, no note.
	for _, max := range []float64{10, 0} {
		o.MaxEncodeRatio = max
		s, _ = curveSearcher(o, mean, size, halving(9))
		if _, _, note, err := s.quality(context.Background(), o.MinCRF, o.MaxCRF, 22); err != nil || s.o.Preset != 6 || note != "" {
			t.Errorf("budget %g: speed %d, note %q, %v", max, s.o.Preset, note, err)
		}
	}
}

// Once speed costs are measured, a file they put well over its budget
// starts its search at the faster speed, without a try at speed 6.
func TestPredictedOverBudgetStartsFaster(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 100000)
	makeVideoFile(t, filepath.Join(o, "b.mkv"), 110, 100000)
	opts, cmds := fakeOptions(t, fakeDefaults())
	opts.MaxEncodeRatio, opts.EncodeRatioPerGB = 1e-9, 0 // every fake encode is over
	opts.Preset = 6
	opts.Batch = false
	plan := runFake(t, o, n, opts)
	var speeds []string
	for _, c := range cmds() {
		if argValue(c, "-c:v") == "libsvtav1" && argValue(c, "-map_chapters") == "" {
			speeds = append(speeds, argValue(c, "-preset"))
		}
	}
	// a: one try at 6, then 8; b: 8 from the start.
	if strings.Count(strings.Join(speeds, " "), "6") != 4 { // 4 samples
		t.Errorf("sample encode speeds %v", speeds)
	}
	for _, j := range plan.Jobs {
		if j.Speed != 8 || j.Status != EncodeDone || !strings.Contains(j.Settled, "speed 8: speed 6 would take") {
			t.Errorf("%s: speed %d, %s, %q", j.Source.Rel, j.Speed, j.Status, j.Settled)
		}
	}
	for _, c := range fullEncodes(cmds()) {
		if argValue(c, "-preset") != "8" {
			t.Errorf("full encode at speed %s", argValue(c, "-preset"))
		}
	}
}

// A CRF that fails the target with samples that already lose the
// comparison ends the search: lower CRFs would only be bigger.
func TestSearchStopsWhenSkipIsCertain(t *testing.T) {
	o := searchDefaults()
	mean := func(c int) float64 { return 100 - 0.5*float64(c) } // 93 at CRF 14
	size := func(c int) int64 { return int64(1000 * (70 - c)) }
	s, tries := curveSearcher(o, mean, size, func(int) float64 { return 1 })
	s.loses = func(r sampleResult) bool { return r.sizes.Enc > 40000 } // CRF 29 and below lose
	crf, _, _, err := s.quality(context.Background(), o.MinCRF, o.MaxCRF, 22)
	if err != nil || !s.lost || s.targetCRF != -1 || len(*tries) != 1 || crf != 22 {
		t.Errorf("CRF %d, lost %v, target %d, tries %v, %v", crf, s.lost, s.targetCRF, *tries, err)
	}
	// A passing CRF that loses (CRF 22 here) doesn't stop it: a higher
	// CRF may be smaller enough.
	s, _ = curveSearcher(o, func(c int) float64 { return 110 - 0.5*float64(c) }, size, func(int) float64 { return 1 })
	s.loses = func(r sampleResult) bool { return r.sizes.Enc > 40000 }
	if crf, _, _, err := s.quality(context.Background(), o.MinCRF, o.MaxCRF, 22); err != nil || s.lost || crf != 34 {
		t.Errorf("passing: CRF %d, lost %v, %v", crf, s.lost, err)
	}
}

// The encode-time cap grows with the original's size: 2× per GiB, at
// least 2.5×, at most MaxEncodeRatio.
func TestEncodeRatioScalesWithSize(t *testing.T) {
	const gib = 1 << 30
	small, _ := EncodeOptionsFor(PresetSmall)
	strict, _ := EncodeOptionsFor(PresetStrict)
	small.Preset = 6 // the steps from a middle speed
	flat := small
	flat.EncodeRatioPerGB = 0
	for _, tc := range []struct {
		o    EncodeOptions
		size int64
		want float64
	}{
		{small, 200 << 20, 2.5}, {small, gib, 2.5}, {small, 5 * gib / 4, 2.5}, {small, 3 * gib / 2, 3}, {small, 2 * gib, 4}, {small, 20 * gib, 4},
		{small, 0, 4}, // size unknown
		{strict, 2 * gib, 4}, {strict, 3 * gib, 6}, {strict, 10 * gib, 6},
		{flat, 200 << 20, 4},
	} {
		if got := tc.o.EncodeRatioLimit(tc.size); got != tc.want {
			t.Errorf("max %g, %g per GiB, %d bytes: %g×, want %g×", tc.o.MaxEncodeRatio, tc.o.EncodeRatioPerGB, tc.size, got, tc.want)
		}
	}

	// At speed 6 the encode takes 3× the running time: within a 2 GiB
	// file's budget (4×); a 1 GiB file's (2.5×) goes to speed 8 (1.5×).
	mean := func(c int) float64 { return 100 - 0.3*float64(c) }
	size := func(c int) int64 { return int64(1000 * (70 - c)) }
	for _, tc := range []struct {
		bytes int64
		speed int
		note  string
	}{
		{2 * gib, 6, ""},
		{gib, 8, "speed 8: speed 6 would take about 3.0× the running time (budget 2.5×)"},
	} {
		s, _ := curveSearcher(small, mean, size, halving(3))
		s.fileBytes = tc.bytes
		_, _, note, err := s.quality(context.Background(), small.MinCRF, small.MaxCRF, 22)
		if err != nil || s.o.Preset != tc.speed || note != tc.note {
			t.Errorf("%d bytes: speed %d, note %q, %v", tc.bytes, s.o.Preset, note, err)
		}
	}
}

func TestTooLeanToEncode(t *testing.T) {
	o := searchDefaults() // no size cut-off, 0.05 bits per pixel for H.264
	if o.MinSizeBytes != 0 {
		t.Fatalf("small files should be encoded by default, not skipped under %d bytes", o.MinSizeBytes)
	}
	// By default a small file is judged by its bitrate alone: 40 MB of
	// 1080p24 for a minute is about 0.11 bits per pixel, so it's encoded.
	short := &MediaInfo{Codec: "h264", Width: 1920, Height: 1080, FrameRate: 24, Duration: 60}
	if got := tooLeanToEncode(o, 40<<20, short); got != "" {
		t.Errorf("small file skipped by default: %q", got)
	}
	o.MinSizeBytes = 50 << 20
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
	// Above 1080p the cutoff is lower: 4K 0.025, 1440p 0.0375. The 4K
	// file Philip's batch skipped was 0.049; 1080p is unchanged.
	uhd := &MediaInfo{Codec: "h264", Width: 3840, Height: 2160, FrameRate: 30, Duration: 3600}
	px := int64(3840 * 2160 * 30 * 3600)
	o.MinSizeBytes = 0
	if got := tooLeanToEncode(o, px*49/1000/8, uhd); got != "" {
		t.Errorf("4K at 0.049 skipped: %q", got)
	}
	if got := tooLeanToEncode(o, px*20/1000/8, uhd); !strings.Contains(got, "below 0.025") {
		t.Errorf("4K at 0.020: %q", got)
	}
	qhd := &MediaInfo{Codec: "h264", Width: 2560, Height: 1440, FrameRate: 30, Duration: 3600}
	if got := tooLeanToEncode(o, int64(2560*1440*30*3600)*30/1000/8, qhd); !strings.Contains(got, "below 0.038") {
		t.Errorf("1440p at 0.030: %q", got)
	}
	if f := resolutionBitsFactor(&MediaInfo{Width: 1280, Height: 720}); f != 1 {
		t.Errorf("720p factor %g", f)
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

// A settled note and the speed used show in the report's note and
// speed columns.
func TestReportShowsSettledAndSpeed(t *testing.T) {
	j := &EncodeJob{Source: &FileEntry{Rel: "a.mkv", Size: 100}, Info: &MediaInfo{}, Status: EncodeDone, CRF: 28, Speed: 4,
		Settled: "over the time budget: about 5.0× the running time to encode (budget 4×)"}
	c := cellsOf(j)
	if c.speed != "4" || c.note != j.Settled {
		t.Errorf("%+v", c)
	}
	j.Note = "Dolby Vision layer dropped"
	if c := cellsOf(j); c.note != "Dolby Vision layer dropped; "+j.Settled {
		t.Errorf("note %q", c.note)
	}
}

// With RescorePick, the pick is scored again on every frame; if it falls
// short there, the CRF steps down until it holds. Without it (the
// default), the every-3rd-frame scores stand.
func TestFullRescoreStepsDown(t *testing.T) {
	o := searchDefaults()
	if o.RescorePick {
		t.Fatal("RescorePick on by default")
	}
	o.RescorePick = true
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
	// Off: the pick stands on the every-3rd-frame scores, above 25.
	s, _ = curveSearcher(searchDefaults(), mean, func(c int) int64 { return int64(1000 * (70 - c)) }, func(int) float64 { return 1 })
	s.measure = func(o EncodeOptions, c int) sampleResult {
		r := inner(o, c)
		r.subsampled = true
		return r
	}
	s.measureFull = func(EncodeOptions, int) sampleResult { t.Fatal("rescored with RescorePick off"); return sampleResult{} }
	if crf, r, _, err := s.quality(context.Background(), o.MinCRF, o.MaxCRF, 22); err != nil || crf <= 25 || !r.subsampled {
		t.Errorf("off: CRF %d, subsampled %v, %v", crf, r.subsampled, err)
	}
}

// The search's rows carry whether each CRF passed: the mean against the
// target, the worst 5% against the target minus the margin.
func TestSearchStepsSayPassOrFail(t *testing.T) {
	o := searchDefaults()                                         // 93, worst 5% ≥ 88
	o.CloseEnoughVMAF = 0.25                                      // so the first try (93.5) isn't the last
	mean := func(c int) float64 { return 100.1 - 0.3*float64(c) } // 93 at CRF 23.7: 24 fails
	s, _ := curveSearcher(o, mean, func(c int) int64 { return int64(1000 * (70 - c)) }, func(int) float64 { return 1 })
	var steps []EncodeEvent
	s.emit = func(e EncodeEvent) {
		if e.Kind == EncodeSearchStep {
			steps = append(steps, e)
		}
	}
	if _, _, _, err := s.quality(context.Background(), o.MinCRF, o.MaxCRF, 22); err != nil {
		t.Fatal(err)
	}
	sawFail := false
	for _, e := range steps {
		if e.MeanPass != (e.VMAF >= 93) || e.LowPass != (e.LowVMAF >= 88) {
			t.Errorf("CRF %d: VMAF %.2f/%.2f, pass %v/%v", e.CRF, e.VMAF, e.LowVMAF, e.MeanPass, e.LowPass)
		}
		sawFail = sawFail || !e.MeanPass
	}
	if len(steps) < 2 || !sawFail {
		t.Errorf("steps %+v", steps)
	}
}

// The pick is the smallest passing file: the highest passing CRF, unless
// the samples say a lower passing CRF came out smaller.
func TestPickIsSmallestPassingFile(t *testing.T) {
	o := searchDefaults()
	o.CloseEnoughVMAF = 0
	mean := func(c int) float64 { return 100 - 0.25*float64(c) } // passes up to CRF 28
	// Sizes fall with CRF, except that 27 came out smaller than 28.
	size := func(c int) int64 {
		if c == 27 {
			return 30000
		}
		return int64(1000 * (70 - c))
	}
	s, tries := curveSearcher(o, mean, size, func(int) float64 { return 1 })
	crf, _, _, err := s.quality(context.Background(), o.MinCRF, o.MaxCRF, 27) // tries 27 first
	if err != nil || crf != 27 || !slices.Contains(*tries, 28) {
		t.Errorf("CRF %d, want 27 (tries %v), %v", crf, *tries, err)
	}
	// Plain falling sizes: the highest passing CRF.
	s, _ = curveSearcher(o, mean, func(c int) int64 { return int64(1000 * (70 - c)) }, func(int) float64 { return 1 })
	if crf, _, _, err := s.quality(context.Background(), o.MinCRF, o.MaxCRF, 22); err != nil || crf != 28 {
		t.Errorf("CRF %d, %v", crf, err)
	}
}

// The time budget is judged at the CRF the search finds: a first try just
// over (a low CRF is the slowest) doesn't switch speed when the pick fits;
// a pick still over does; a first try far over switches at once.
func TestBudgetJudgedAtThePick(t *testing.T) {
	o := searchDefaults()
	o.EncodeRatioPerGB, o.MaxEncodeRatio, o.Preset = 0, 2.5, 6
	o.CloseEnoughVMAF = 0.25                                     // the search goes on past 26 (0.5 above)
	mean := func(c int) float64 { return 100 - 0.25*float64(c) } // passes up to 28
	run := func(ratioAt func(speed, crf int) float64) (*searcher, []int, string) {
		var tries []int
		s := &searcher{o: o, tried: map[int]sampleResult{}, emit: func(EncodeEvent) {},
			measure: func(o EncodeOptions, c int) sampleResult {
				tries = append(tries, o.Preset*100+c)
				return sampleResult{vmaf: mean(c), low: mean(c) - 2, sizes: sampleSizes{Src: 1000000, Enc: int64(1000 * (70 - c)), Seconds: 80},
					encodeTime: time.Duration(ratioAt(o.Preset, c) * 80 * float64(time.Second))}
			}}
		_, _, note, err := s.quality(context.Background(), o.MinCRF, o.MaxCRF, 22)
		if err != nil {
			t.Fatal(err)
		}
		return s, tries, note
	}
	// 2.8× at CRF 22, 0.05 less per CRF: 2.5× at 28.
	s, tries, note := run(func(speed, c int) float64 { return (2.8 - 0.05*float64(c-22)) / float64(int(1)<<((speed-6)/2)) })
	if s.o.Preset != 6 || note != "" {
		t.Errorf("fits at the pick: speed %d, note %q, tries %v", s.o.Preset, note, tries)
	}
	// 3.0× at the pick: over, so speed 8, searched from there.
	s, tries, note = run(func(speed, c int) float64 { return 3.0 / float64(int(1)<<((speed-6)/2)) })
	if s.o.Preset != 8 || !strings.HasPrefix(note, "speed 8: speed 6 would take about 3.0×") || len(tries) < 3 {
		t.Errorf("over at the pick: speed %d, note %q, tries %v", s.o.Preset, note, tries)
	}
	// 4× on the first try (over 1.3× the budget): switches after one try.
	s, tries, _ = run(func(speed, c int) float64 { return 4.0 / float64(int(1)<<((speed-6)/2)) })
	if s.o.Preset != 8 || tries[0] != 622 || tries[1]/100 != 8 {
		t.Errorf("far over: speed %d, tries %v", s.o.Preset, tries)
	}
}

// A file with time to spare goes 2 speed steps slower, from the CRF found,
// when the slower speed should fit its budget, and keeps it only if it
// does; a fixed speed stays put.
func TestTimeToSpareGoesSlower(t *testing.T) {
	o := searchDefaults()
	o.EncodeRatioPerGB, o.MaxEncodeRatio, o.Preset = 0, 2.5, 6
	o.CloseEnoughVMAF = 0.25 // the search goes on past 26 (0.5 above)
	mean := func(c int) float64 { return 100 - 0.25*float64(c) }
	// Slower is smaller: 5% less per 2 speed steps.
	size := func(c int) int64 { return int64(1000 * (70 - c)) }
	// 0.3× at 6, 0.6× at 4: speed 4.
	s, tries := curveSearcher(o, mean, size, halving(0.3))
	crf, r, note, err := s.quality(context.Background(), o.MinCRF, o.MaxCRF, 22)
	if err != nil || s.o.Preset != 4 || crf != 28 || note != "" || encodeRatio(r) != 0.6 {
		t.Errorf("spare: speed %d, CRF %d, ratio %g, note %q, tries %v, %v", s.o.Preset, crf, encodeRatio(r), note, *tries, err)
	}
	// 1.2× at 6: 4 is assumed to take 2.5× as long (3×), over: stays at 6.
	s, tries = curveSearcher(o, mean, size, halving(1.2))
	if _, _, _, err := s.quality(context.Background(), o.MinCRF, o.MaxCRF, 22); err != nil || s.o.Preset != 6 || len(*tries) > 4 {
		t.Errorf("no spare: speed %d, tries %v, %v", s.o.Preset, *tries, err)
	}
	// Measured costs say 4 takes only 1.5× as long as 6: 1.2× fits at 1.8×,
	// but the try shows 2.4× (halving), still within 2.5×: speed 4.
	s, _ = curveSearcher(o, mean, size, halving(1.2))
	s.speedFactor = func(from, to int) (float64, bool) { return 1.5, true }
	if _, _, _, err := s.quality(context.Background(), o.MinCRF, o.MaxCRF, 22); err != nil || s.o.Preset != 4 {
		t.Errorf("measured: speed %d, %v", s.o.Preset, err)
	}
	// The slower try comes out over the budget: back to 6's result.
	s, _ = curveSearcher(o, mean, size, halving(1.4))
	s.speedFactor = func(from, to int) (float64, bool) { return 1.5, true } // predicts 2.1×; really 2.8×
	crf, r, _, err = s.quality(context.Background(), o.MinCRF, o.MaxCRF, 22)
	if err != nil || s.o.Preset != 6 || crf != 28 || encodeRatio(r) != 1.4 {
		t.Errorf("over at 4: speed %d, CRF %d, ratio %g, %v", s.o.Preset, crf, encodeRatio(r), err)
	}
	// A fixed speed, or no budget: speed 6.
	for _, f := range []func(*EncodeOptions){func(o *EncodeOptions) { o.FixedSpeed = true }, func(o *EncodeOptions) { o.MaxEncodeRatio = 0 }} {
		o2 := o
		f(&o2)
		s, _ = curveSearcher(o2, mean, size, halving(0.3))
		if _, _, _, err := s.quality(context.Background(), o2.MinCRF, o2.MaxCRF, 22); err != nil || s.o.Preset != 6 {
			t.Errorf("fixed/off: speed %d, %v", s.o.Preset, err)
		}
	}
}

// Once speed costs show a slower speed fits with room to spare, later
// files start their search there; -speed pins every file to it.
func TestPredictedSpareStartsSlower(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 100000)
	makeVideoFile(t, filepath.Join(o, "b.mkv"), 110, 100000)
	opts, cmds := fakeOptions(t, fakeDefaults()) // fake encodes are fast: far within the budget
	opts.Batch, opts.Preset = false, 6           // starting from a middle speed
	plan := runFake(t, o, n, opts)
	first := map[string]string{}
	for _, c := range cmds() {
		if argValue(c, "-c:v") == "libsvtav1" && argValue(c, "-map_chapters") == "" {
			name := filepath.Base(filepath.Dir(c[len(c)-1]))
			if _, ok := first[name]; !ok {
				first[name] = argValue(c, "-preset")
			}
		}
	}
	var speeds []string
	for _, v := range first {
		speeds = append(speeds, v)
	}
	slices.Sort(speeds)
	if strings.Join(speeds, " ") != "4 6" { // a: 6 then 4; b: 4 from the start
		t.Errorf("first speeds per file %v", first)
	}
	for _, j := range plan.Jobs {
		if j.Speed != 4 {
			t.Errorf("%s: speed %d", j.Source.Rel, j.Speed)
		}
	}
	for _, c := range fullEncodes(cmds()) {
		if argValue(c, "-preset") != "4" {
			t.Errorf("full encode at speed %s", argValue(c, "-preset"))
		}
	}
	// A fixed speed stays at 6.
	opts.FixedSpeed = true
	_ = os.RemoveAll(n)
	for _, j := range runFake(t, o, n, opts).Jobs {
		if j.Speed != 6 {
			t.Errorf("fixed: %s at speed %d", j.Source.Rel, j.Speed)
		}
	}
}
