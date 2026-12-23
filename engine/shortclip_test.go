package engine

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/philng/file-compare/internal/fakeff"
)

// Clips under 90 s get one sample and no start sample, clips under 20 s
// are tested whole, and longer files are as before.
func TestShortClipPlan(t *testing.T) {
	o := DefaultEncodeOptions()
	if o.ShortClipSeconds != 90 || o.ShortClipMargin != 0.3 || o.WholeCloseEnough != 2 {
		t.Fatalf("defaults %g s, margin %g, whole %g", o.ShortClipSeconds, o.ShortClipMargin, o.WholeCloseEnough)
	}
	for _, tc := range []struct {
		dur    float64
		n      int
		whole  bool
		start  bool
		margin float64
	}{
		{19.9, 2, true, false, 0}, // a whole file keeps the settings
		{20, 1, false, false, 0.3},
		{45, 1, false, false, 0.3},
		{89.9, 1, false, false, 0.3},
		{90, 2, false, true, 0},
		{600, 2, false, true, 0},
	} {
		info := &MediaInfo{Duration: tc.dur}
		n, secs := o.samplePlan(info)
		_, start := o.startSampleSpan(info)
		if n != tc.n || secs != 10 || wholeFileSample(o, info) != tc.whole || start != tc.start || o.shortMargin(info) != tc.margin {
			t.Errorf("%g s: %d × %g s, whole %v, start %v, margin %g", tc.dur, n, secs, wholeFileSample(o, info), start, o.shortMargin(info))
		}
	}
	on := o.fingerprint()
	o.ShortClipSeconds, o.WholeCloseEnough = 0, 0
	if off := o.fingerprint(); on == off || strings.Contains(off, "short=") || strings.Contains(off, "wholeclose=") {
		t.Errorf("fingerprints %q, %q", on, off)
	}
	if n, _ := o.samplePlan(&MediaInfo{Duration: 45}); n != 2 || !wholeFileSample(o, &MediaInfo{Duration: 39}) {
		t.Errorf("off: %d samples at 45 s", n)
	}
	for _, bad := range []func(o *EncodeOptions){
		func(o *EncodeOptions) { o.ShortClipSeconds = -1 },
		func(o *EncodeOptions) { o.ShortClipMargin = -1 },
		func(o *EncodeOptions) { o.WholeCloseEnough = -1 },
	} {
		b := DefaultEncodeOptions()
		bad(&b)
		if b.validate() == nil {
			t.Error("a negative setting is accepted")
		}
	}
}

// The one sample must beat the target by ShortClipMargin.
func TestShortClipMarginRaisesTheBar(t *testing.T) {
	o := DefaultEncodeOptions()
	r := sampleResult{vmaf: 93.2, low: 91}
	for _, tc := range []struct {
		dur  float64
		pass bool
	}{{45, false}, {15, true}, {300, true}} {
		s := &searcher{o: o, info: &MediaInfo{Duration: tc.dur}}
		if s.passes(r) != tc.pass {
			t.Errorf("%g s: 93.2 passes %v", tc.dur, !tc.pass)
		}
	}
}

// A clip tested whole stops at a pass up to 2 over the target, unless its
// size is near losing the comparison.
func TestWholeClipStopsSooner(t *testing.T) {
	o := DefaultEncodeOptions()
	whole := func(s *searcher) { s.keep = true }
	if crf, _, tries := landSearch(t, o, 94.8, 0.35, 40, whole); crf != 40 || len(tries) != 1 {
		t.Errorf("1.8 over: CRF %d, tries %v", crf, tries)
	}
	if crf, _, tries := landSearch(t, o, 95.3, 0.35, 40, whole); crf <= 40 || len(tries) < 2 {
		t.Errorf("2.3 over: CRF %d, tries %v", crf, tries)
	}
	if crf, _, tries := landSearch(t, o, 94.8, 0.35, 40, func(s *searcher) {
		s.keep = true
		s.closeCall = func(sampleResult) bool { return true }
	}); crf <= 42 || len(tries) < 2 {
		t.Errorf("near losing: CRF %d, tries %v", crf, tries)
	}
	o.WholeCloseEnough = 0
	if crf, _, tries := landSearch(t, o, 94.8, 0.35, 40, whole); crf <= 42 || len(tries) < 2 {
		t.Errorf("off: CRF %d, tries %v", crf, tries)
	}
}

// End to end: a 60 s clip is cut once, in its middle, and a miss on the
// whole clip is still caught and redone.
func TestShortClipOneSampleEndToEnd(t *testing.T) {
	base := t.TempDir()
	src := filepath.Join(base, "o")
	makeVideoFile(t, filepath.Join(src, "clip.mkv"), 110, 100000)
	t.Setenv(fakeff.EnvDuration, "60")
	opts, cmds := fakeOptions(t, fakeDefaults())
	opts.SampleSeconds, opts.StartSampleSeconds = 10, 10
	j := runFake(t, src, filepath.Join(base, "n"), opts).Jobs[0]
	if j.Status != EncodeDone || j.CheckedEvery == 0 || j.CheckShort || j.Redos != 0 || j.VMAF < 95.3-1e-6 {
		t.Fatalf("%s, checked %d, short %v, redos %d, VMAF %.2f: %s", j.Status, j.CheckedEvery, j.CheckShort, j.Redos, j.VMAF, j.Note)
	}
	cuts := 0
	for _, c := range cmds() {
		if argValue(c, "-c:v") == "copy" && argValue(c, "-t") != "" {
			cuts++
			if argValue(c, "-t") != "10.000" || argValue(c, "-ss") != "25.000" {
				t.Errorf("cut %s s from %s", argValue(c, "-t"), argValue(c, "-ss"))
			}
		}
	}
	if cuts != 1 {
		t.Errorf("%d cuts, want 1", cuts)
	}
	if len(fullEncodes(cmds())) != 1 {
		t.Errorf("%d full encodes", len(fullEncodes(cmds())))
	}
	t.Setenv(fakeff.EnvFullVMAFDrop, "1.5")
	if j := runFake(t, src, filepath.Join(base, "n2"), opts).Jobs[0]; j.Redos == 0 || j.CheckShort {
		t.Errorf("miss: redos %d, short %v: %s", j.Redos, j.CheckShort, j.Note)
	}
}

// One sample says less about the size, so a wider band around the
// threshold is re-checked before a clip is skipped.
func TestShortClipRecheckedWider(t *testing.T) {
	o := DefaultEncodeOptions()
	size := int64(1000000)
	// Video at 95% of the original's: past 5 points short of 15, within 15.
	sizes := sampleSizes{Src: 100000, Enc: 95000, Seconds: 10}
	if m := margin(size, sizes.predictBytes(size, 60)); m <= 0 || m >= 10 {
		t.Fatalf("margin %.2f", m)
	}
	if clearLoss(o, size, sizes, &MediaInfo{Duration: 60}) {
		t.Error("a 60 s clip clearly under the threshold is a clear loss on one sample")
	}
	if !clearLoss(o, size, sizes, &MediaInfo{Duration: 300}) {
		t.Error("a 5-minute file clearly under the threshold should be a clear loss")
	}
}
