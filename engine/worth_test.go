package engine

import (
	"context"
	"math"
	"path/filepath"
	"strings"
	"testing"

	"github.com/philng/file-compare/internal/fakeff"
)

// extraSampleCuts counts the extra samples taken to re-check close calls.
func extraSampleCuts(cmds [][]string) int {
	n := 0
	for _, c := range cmds {
		if argValue(c, "-c:v") == "copy" && strings.HasPrefix(filepath.Base(c[len(c)-1]), "extra") {
			n++
		}
	}
	return n
}

// worthRun encodes one 100 KB file whose search lands at CRF 16 (VMAF
// base 103), predicting 88% of the original: a margin of about 13.6%,
// just under the default 15% threshold.
func worthRun(t *testing.T, extraScale string, edit func(*EncodeOptions)) (*EncodeJob, [][]string, string) {
	t.Helper()
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeFile(t, filepath.Join(o, "a.mkv"), 100000)
	opts, cmds := fakeOptions(t, fakeDefaults())
	t.Setenv(fakeff.EnvVMAFBase, "103")
	t.Setenv(fakeff.EnvExtraScale, extraScale)
	// Coming down from the 1080p start (37), close enough would stop at
	// 15 (VMAF 95.5); these tests are about the size at 16.
	opts.CloseEnoughVMAF = 0
	if edit != nil {
		edit(&opts)
	}
	plan, err := BuildEncodePlan(o, n, "", opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := RunEncode(context.Background(), plan, EncodeRunOptions{}); err != nil {
		t.Fatal(err)
	}
	return plan.Jobs[0], cmds(), n
}

func TestCloseCallRecheckedAndConfirmed(t *testing.T) {
	j, cmds, n := worthRun(t, "1", nil)
	if j.CRF != 16 {
		t.Fatalf("CRF %d, want 16", j.CRF)
	}
	if j.Status != EncodeSkipped || !strings.Contains(j.Note, "Not worth encoding") || !strings.Contains(j.Note, "re-checked with 3 more samples") {
		t.Errorf("%s: %s", j.Status, j.Note)
	}
	if got := extraSampleCuts(cmds); got != 3 {
		t.Errorf("extra samples: %d, want 3", got)
	}
	if j.ExtraSamples != 3 || j.PredictedBytes < 87000 || j.PredictedBytes > 89000 {
		t.Errorf("extra %d, predicted %d", j.ExtraSamples, j.PredictedBytes)
	}
	if len(fullEncodes(cmds)) != 0 {
		t.Error("encoded a file predicted to lose")
	}

	// The re-check is cached: running again doesn't sample again.
	opts, cmds2 := fakeOptions(t, fakeDefaults())
	opts.CloseEnoughVMAF = 0 // the same settings as the first run
	plan, _ := BuildEncodePlan(filepath.Join(filepath.Dir(n), "o"), n, "", opts)
	if err := RunEncode(context.Background(), plan, EncodeRunOptions{}); err != nil {
		t.Fatal(err)
	}
	if j := plan.Jobs[0]; j.Status != EncodeSkipped || j.CRFFrom != FromCache || j.ExtraSamples != 3 {
		t.Errorf("rerun: %+v", j)
	}
	if got := extraSampleCuts(cmds2()); got != 0 {
		t.Errorf("rerun took %d extra samples", got)
	}
}

func TestCloseCallOverturnedByRecheck(t *testing.T) {
	// The other parts of the file compress much better.
	j, cmds, _ := worthRun(t, "0.8", nil)
	if j.Status != EncodeDone {
		t.Fatalf("%s: %s", j.Status, j.Note)
	}
	if extraSampleCuts(cmds) != 3 || j.ExtraSamples != 3 {
		t.Errorf("extra samples: %d", extraSampleCuts(cmds))
	}
	if m := margin(j.Source.Size, j.PredictedBytes); m <= 15 {
		t.Errorf("re-checked margin %.1f%% should pass 15%%", m)
	}
}

func TestClearLossSkippedWithoutRecheck(t *testing.T) {
	// A 25% threshold puts the 13.6% margin more than 5 points short.
	j, cmds, _ := worthRun(t, "0.5", func(o *EncodeOptions) { o.ThresholdPercent = 25 })
	if j.Status != EncodeSkipped || !strings.Contains(j.Note, "25% threshold") || strings.Contains(j.Note, "re-checked") {
		t.Errorf("%s: %s", j.Status, j.Note)
	}
	if extraSampleCuts(cmds) != 0 {
		t.Error("re-checked a clear loss")
	}
}

func TestClearWinNotRechecked(t *testing.T) {
	j, cmds, _ := worthRun(t, "1", func(o *EncodeOptions) { o.ThresholdPercent = 10 })
	if j.Status != EncodeDone || extraSampleCuts(cmds) != 0 {
		t.Errorf("%s: %s, %d extra samples", j.Status, j.Note, extraSampleCuts(cmds))
	}
}

func TestAlwaysEncodeSkipsTheCheck(t *testing.T) {
	j, cmds, _ := worthRun(t, "1", func(o *EncodeOptions) { o.AlwaysEncode = true })
	if j.Status != EncodeDone || extraSampleCuts(cmds) != 0 {
		t.Errorf("%s: %s", j.Status, j.Note)
	}
}

func TestFixedCRFHasNoWorthCheck(t *testing.T) {
	// No samples, so nothing to predict from: fixed CRF always encodes.
	j, cmds, _ := worthRun(t, "1", func(o *EncodeOptions) { o.TargetVMAF, o.CRF = 0, 10 })
	if j.Status != EncodeDone || extraSampleCuts(cmds) != 0 || j.PredictedBytes != 0 {
		t.Errorf("%s: %s", j.Status, j.Note)
	}
}

func TestPredictBytesKeepsAudio(t *testing.T) {
	// 1 MB/s of video over 100 s in a 120 MB file: 20 MB is audio and
	// subtitles, which are copied as they are.
	s := sampleSizes{Src: 20 << 20, Enc: 10 << 20, Seconds: 20}
	got := s.predictBytes(120<<20, 100)
	if want := int64(70 << 20); got != want {
		t.Errorf("predicted %d, want %d", got, want)
	}
	// The video estimate never exceeds the file.
	if got := s.predictBytes(50<<20, 100); got != 25<<20 {
		t.Errorf("capped: %d", got)
	}
	if (sampleSizes{}).predictBytes(1, 1) != 0 {
		t.Error("no samples should predict nothing")
	}
	if m := margin(115, 100); math.Abs(m-15) > 1e-9 {
		t.Errorf("margin %g", m)
	}
}

func TestExtraSampleSpotsAvoidTheUsualOnes(t *testing.T) {
	for n := 1; n <= 8; n++ {
		spots := extraSampleSpots(n)
		if len(spots) < 2 {
			t.Errorf("n=%d: %v", n, spots)
		}
		for _, f := range spots {
			if f <= 0 || f >= 1 {
				t.Errorf("n=%d: spot %g outside the file", n, f)
			}
			for i := 1; i <= n; i++ {
				if math.Abs(f-float64(i)/float64(n+1)) < 1e-9 {
					t.Errorf("n=%d: spot %g repeats a usual sample", n, f)
				}
			}
		}
	}
}
