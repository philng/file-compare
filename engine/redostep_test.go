package engine

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/philng/file-compare/internal/fakeff"
)

// A first redo steps down by the samples' own slope, with no new search:
// no more sample encodes, no hard samples, one more full encode.
func TestRedoStepsDownWithoutSearching(t *testing.T) {
	base := t.TempDir()
	o := filepath.Join(base, "o")
	makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 100000)
	opts, cmds := fakeOptions(t, fakeDefaults())
	if !opts.RedoStep {
		t.Fatal("RedoStep is off by default")
	}
	// Samples: VMAF 110 - 0.5 × CRF, so CRF 30 scores 95; the whole file
	// 0.6 lower, past the 0.25 near miss. 0.6 + 0.1 at 0.5 per CRF is 2
	// lower: CRF 28, 95.4 on the whole file.
	t.Setenv(fakeff.EnvFullVMAFDrop, "0.6")
	samplesBefore := func(cs [][]string) int {
		n := 0
		for _, c := range cs {
			if argValue(c, "-map_chapters") != "" && argValue(c, "-c:v") == "libsvtav1" {
				return n
			}
			if argValue(c, "-c:v") == "libsvtav1" {
				n++
			}
		}
		return n
	}
	j := runFake(t, o, filepath.Join(base, "n1"), opts).Jobs[0]
	all := cmds()
	if j.Status != EncodeDone || j.Redos != 1 || j.CheckShort || j.CRF != 28 || j.CRFFrom != FromRedo {
		t.Fatalf("%s, redos %d, short %v, CRF %d (%s): %s", j.Status, j.Redos, j.CheckShort, j.CRF, j.CRFFrom, j.Note)
	}
	if !strings.Contains(j.Note, "Redo 1: CRF 30 scored VMAF 94.40") || !strings.Contains(j.Note, "stepped 2 lower, by the samples' scores at CRF") || !strings.Contains(j.Note, ": CRF 28") {
		t.Errorf("note %q", j.Note)
	}
	sampleEncodes := 0
	for _, c := range all {
		if argValue(c, "-c:v") == "libsvtav1" && argValue(c, "-map_chapters") == "" {
			sampleEncodes++
		}
	}
	if first := samplesBefore(all); sampleEncodes != first {
		t.Errorf("%d sample encodes, %d of them before the first full encode: the redo searched", sampleEncodes, first)
	}
	if full := fullEncodes(all); len(full) != 2 || argValue(full[1], "-crf") != "28" {
		t.Errorf("%d full encodes", len(full))
	}
	// The prediction follows the step: VMAF from the line, a bigger file.
	if j.VMAF < 95.9 || j.VMAF > 96.1 || j.PredictedBytes <= 0 {
		t.Errorf("predicted VMAF %.2f, %d bytes", j.VMAF, j.PredictedBytes)
	}

	// Off: the redo searches again.
	opts.RedoStep = false
	before := len(cmds())
	j = runFake(t, o, filepath.Join(base, "n2"), opts).Jobs[0]
	if j.Redos != 1 || j.CheckShort || !strings.Contains(j.Note, "searched again needing more from the samples") {
		t.Errorf("off: redos %d, short %v: %s", j.Redos, j.CheckShort, j.Note)
	}
	if after := cmds()[before:]; samplesBefore(after) == 0 {
		t.Error("off: no search")
	}
}

func TestRedoStep(t *testing.T) {
	pt := func(vmaf, low float64, enc int64) sampleResult {
		return sampleResult{vmaf: vmaf, low: low, sizes: sampleSizes{Src: 1000, Enc: enc, Seconds: 30}}
	}
	o := DefaultEncodeOptions()
	o.TargetVMAF, o.LowVMAFMargin, o.MinCRF = 93, 5, 10
	job := func(crf int, checkVMAF, checkLow float64, pts map[int]sampleResult) *EncodeJob {
		return &EncodeJob{CRF: crf, CheckVMAF: checkVMAF, CheckLowVMAF: checkLow, points: pts}
	}
	// 0.4.27's file that missed by 0.53 at CRF 45: measured at 42 (94.53)
	// and 45 (93.40), 0.377 per CRF; 0.63 needs 2 lower.
	j := job(45, 92.47, 90.39, map[int]sampleResult{42: pt(94.53, 91.95, 400), 45: pt(93.40, 90.96, 300), 50: pt(91, 89, 200)})
	if crf, why, ok := redoStep(o, j); !ok || crf != 43 || !strings.Contains(why, "stepped 2 lower, by the samples' scores at CRF 42 and 45 (0.38 VMAF per CRF") {
		t.Errorf("0.53 short: %d %q %v", crf, why, ok)
	}
	// Missing by 0.06 is 1 lower.
	j.CheckVMAF = 92.94
	if crf, _, ok := redoStep(o, j); !ok || crf != 44 {
		t.Errorf("0.06 short: %d %v", crf, ok)
	}
	// The worst 5% can call for more: 1 short at 0.33 per CRF is 4.
	j.CheckVMAF, j.CheckLowVMAF = 93.5, 87
	if crf, _, ok := redoStep(o, j); !ok || crf != 41 {
		t.Errorf("low short: %d %v", crf, ok)
	}
	// Further than maxRedoStep: search instead.
	j.CheckLowVMAF = 86
	if _, _, ok := redoStep(o, j); ok {
		t.Error("a big miss stepped")
	}
	// Only points above the CRF that fell short: the nearest one.
	j = job(30, 92.9, 90, map[int]sampleResult{30: pt(93.5, 91, 300), 33: pt(92.3, 89.8, 250), 40: pt(88, 85, 150)})
	if crf, why, ok := redoStep(o, j); !ok || crf != 29 || !strings.Contains(why, "CRF 33 and 30") {
		t.Errorf("from above: %d %q %v", crf, why, ok)
	}
	// No other point, or too flat: search instead.
	for name, pts := range map[string]map[int]sampleResult{
		"alone": {30: pt(93.5, 91, 300)},
		"flat":  {30: pt(93.5, 91, 300), 25: pt(93.6, 91.2, 400)},
		"gone":  {25: pt(95, 92, 400)},
	} {
		if _, _, ok := redoStep(o, job(30, 92.9, 90, pts)); ok {
			t.Errorf("%s: stepped", name)
		}
	}
	// Below MinCRF: search instead.
	o.MinCRF = 44
	if _, _, ok := redoStep(o, job(45, 92.47, 90.39, map[int]sampleResult{42: pt(94.53, 91.95, 400), 45: pt(93.40, 90.96, 300)})); ok {
		t.Error("stepped below MinCRF")
	}
}

// applyStep predicts the new CRF from a measured point when there is one,
// else along the line, the size on a log scale.
func TestApplyStep(t *testing.T) {
	pt := func(vmaf, low float64, enc int64) sampleResult {
		return sampleResult{vmaf: vmaf, low: low, sizes: sampleSizes{Src: 1000, Enc: enc, Seconds: 30}}
	}
	j := &EncodeJob{CRF: 45, reuse: "x", points: map[int]sampleResult{41: pt(95, 92, 400), 45: pt(93, 90, 100)}}
	j.applyStep(43)
	if j.VMAF != 94 || j.LowVMAF != 91 || j.sizes.Enc != 200 || j.PredictedPercent != 20 || j.reuse != "" || j.CRFFrom != FromRedo {
		t.Errorf("interpolated: %+v", j)
	}
	j = &EncodeJob{CRF: 45, points: map[int]sampleResult{41: pt(95, 92, 400), 44: pt(93.6, 90.7, 130), 45: pt(93, 90, 100)}}
	j.applyStep(44)
	if j.VMAF != 93.6 || j.LowVMAF != 90.7 || j.sizes.Enc != 130 {
		t.Errorf("measured: %+v", j)
	}
}
