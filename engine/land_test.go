package engine

import (
	"context"
	"math"
	"path/filepath"
	"strings"
	"testing"

	"github.com/philng/file-compare/internal/fakeff"
)

// landSearch searches a straight VMAF line (slope per CRF, at at CRF 40)
// from CRF start, and returns the pick, its result and the CRFs measured.
func landSearch(t *testing.T, o EncodeOptions, at, slope float64, start int, edit func(s *searcher)) (int, sampleResult, []int) {
	t.Helper()
	o.FixedSpeed = true
	mean := func(c int) float64 { return at - slope*float64(c-40) }
	s, tries := curveSearcher(o, mean, func(c int) int64 { return int64(1e6 * math.Exp(-0.06*float64(c))) }, func(int) float64 { return 1 })
	if edit != nil {
		edit(s)
	}
	crf, r, _, err := s.quality(context.Background(), o.MinCRF, o.MaxCRF, start)
	if err != nil {
		t.Fatal(err)
	}
	return crf, r, *tries
}

// A pick the scores place within 2 CRFs of a measured one isn't encoded;
// one further away is, and 0 turns it off.
func TestSearchLandsWithoutTesting(t *testing.T) {
	o := DefaultEncodeOptions()
	if o.LandWithin != 2 {
		t.Fatalf("default %d", o.LandWithin)
	}
	// 0.15 short at CRF 40, 0.35 per CRF: 1 lower would score 93.2.
	crf, r, tries := landSearch(t, o, 92.85, 0.35, 40, nil)
	if crf != 39 || !r.predicted || len(tries) != 1 {
		t.Errorf("near below: CRF %d, predicted %v, tries %v", crf, r.predicted, tries)
	}
	if math.Abs(r.vmaf-93.2) > 1e-6 || math.Abs(r.low-91.2) > 1e-6 || r.encodeTime <= 0 {
		t.Errorf("prediction %+v", r)
	}
	if want := 1e6 * math.Exp(-0.06*39); math.Abs(float64(r.sizes.Enc)-want) > want/100 {
		t.Errorf("size %d, want about %.0f", r.sizes.Enc, want)
	}
	// 0.8 over at CRF 40: 41 would score 93.45, 42 only 93.1.
	if crf, r, tries := landSearch(t, o, 93.8, 0.35, 40, nil); crf != 41 || !r.predicted || len(tries) != 1 {
		t.Errorf("near above: CRF %d, predicted %v, tries %v", crf, r.predicted, tries)
	}
	// 2 short is 7 away: tried first.
	if crf, _, tries := landSearch(t, o, 91, 0.35, 40, nil); len(tries) < 2 || crf >= 36 {
		t.Errorf("far: CRF %d, tries %v", crf, tries)
	}
	o.LandWithin = 0
	if crf, r, tries := landSearch(t, o, 92.85, 0.35, 40, nil); r.predicted || len(tries) < 2 || tries[len(tries)-1] != crf {
		t.Errorf("off: CRF %d, predicted %v, tries %v", crf, r.predicted, tries)
	}
}

// Files that would come close to losing the comparison, saved
// measurements, and the settings that need a real encode of the pick all
// keep it measured.
func TestSearchMeasuresThePickWhenItMatters(t *testing.T) {
	o := DefaultEncodeOptions()
	crf, r, tries := landSearch(t, o, 92.85, 0.35, 40, func(s *searcher) { s.closeCall = func(sampleResult) bool { return true } })
	if crf != 39 || r.predicted || len(tries) != 2 {
		t.Errorf("close call: CRF %d, predicted %v, tries %v", crf, r.predicted, tries)
	}
	crf, r, tries = landSearch(t, o, 92.85, 0.35, 40, func(s *searcher) {
		s.known = func(_, c int) (sampleResult, bool) {
			return sampleResult{vmaf: 93.25, low: 91, spreadKnown: true, startLagKnown: true}, c == 39
		}
	})
	if crf != 39 || r.predicted || r.vmaf != 93.25 || len(tries) != 1 {
		t.Errorf("saved: CRF %d, %+v, tries %v", crf, r, tries)
	}
	if _, r, _ = landSearch(t, o, 92.85, 0.35, 40, func(s *searcher) { s.keep = true }); r.predicted {
		t.Error("landed on a file sampled whole, whose encode is reused")
	}
	// Flat scores don't place the pick.
	s := &searcher{o: o, tried: map[int]sampleResult{38: {vmaf: 93.02, low: 91}, 41: {vmaf: 92.9, low: 91}}}
	if _, _, _, ok := s.land(39, 40); ok {
		t.Error("landed on flat scores")
	}
	// The next CRF up is predicted short of the aim: the pass is the pick.
	s.tried = map[int]sampleResult{40: {vmaf: 93.6, low: 91}, 42: {vmaf: 92.4, low: 90}}
	if crf, r, _, ok := s.land(41, 41); !ok || crf != 40 || r.predicted {
		t.Errorf("at the pass: CRF %d, predicted %v, %v", crf, r.predicted, ok)
	}
}

// A landed pick goes on to the full encode and check; its CRF is not among
// the sample encodes, isn't saved as a measurement, and is marked.
func TestLandedPickEncodesAndIsMarked(t *testing.T) {
	base := t.TempDir()
	src := filepath.Join(base, "o")
	makeVideoFile(t, filepath.Join(src, "a.mkv"), 110, 100000)
	opts, cmds := fakeOptions(t, fakeDefaults())
	// The fake scores 110 - 0.5 × CRF: 91.5 at the 1080p start of 37, 0.5
	// short, so 2 lower by the usual slope: CRF 35, which scores 92.5.
	opts.TargetVMAF = 92
	j := runFake(t, src, filepath.Join(base, "n"), opts).Jobs[0]
	if j.Status != EncodeDone || !j.Landed || j.CRF != 35 || j.CheckedEvery == 0 || j.CheckShort {
		t.Fatalf("%s, landed %v, checked %d, short %v, CRF %d: %s", j.Status, j.Landed, j.CheckedEvery, j.CheckShort, j.CRF, j.Note)
	}
	for _, c := range cmds() {
		if argValue(c, "-c:v") == "libsvtav1" && argValue(c, "-map_chapters") == "" && argValue(c, "-crf") == argValue(fullEncodes(cmds())[0], "-crf") {
			t.Error("the pick's samples were encoded")
			break
		}
	}
	if f := fileTelemetry(j); !f.Landed || f.PredictedBytes <= 0 || f.VMAF <= 0 {
		t.Errorf("telemetry %+v", f)
	}
	b := loadBatchState(&EncodePlan{NewRoot: filepath.Join(base, "n")})
	for _, p := range b.cache.Points["a.mkv"].Points {
		if p.CRF == j.CRF {
			t.Error("the prediction was saved as a measurement")
		}
	}
	// A whole file short of the target is still caught and redone.
	t.Setenv(fakeff.EnvFullVMAFDrop, "1")
	j = runFake(t, src, filepath.Join(base, "n2"), opts).Jobs[0]
	if j.Redos != 1 || j.CheckShort || j.CRF >= 35 || !strings.Contains(j.Note, "Redo 1: CRF 35") {
		t.Errorf("redo: %d, short %v: %s", j.Redos, j.CheckShort, j.Note)
	}
}

// The setting is part of the search's fingerprint; 0 leaves it as it was.
func TestLandFingerprint(t *testing.T) {
	o := DefaultEncodeOptions()
	on := o.fingerprint()
	o.LandWithin = 0
	if off := o.fingerprint(); on == off || strings.Contains(off, "land=") {
		t.Errorf("on %q, off %q", on, off)
	}
	o.LandWithin = -1
	if o.validate() == nil {
		t.Error("negative accepted")
	}
}
