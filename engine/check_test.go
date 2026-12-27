package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/philng/file-compare/internal/fakeff"
)

// checkCmds returns the quality checks of finished encodes.
func checkCmds(cmds [][]string) [][]string {
	var out [][]string
	for _, c := range cmds {
		if strings.Contains(argValue(c, "-lavfi"), "log_path=check.json") {
			out = append(out, c)
		}
	}
	return out
}

// By default every finished encode is scored against its original on
// every 11th frame, and a file that matches the search passes.
func TestQualityCheckScoresWholeFile(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	src := filepath.Join(o, "a.mkv")
	makeVideoFile(t, src, 110, 100000)
	opts, cmds := fakeOptions(t, fakeDefaults())
	if opts.CheckEvery != 11 {
		t.Fatalf("default CheckEvery %d", opts.CheckEvery)
	}
	plan := runFake(t, o, n, opts)
	j := plan.Jobs[0]
	if j.Status != EncodeDone {
		t.Fatalf("%s %s", j.Status, j.Note)
	}
	if j.CheckedEvery != 11 || j.CheckShort || j.CheckVMAF < opts.TargetVMAF {
		t.Errorf("check: every %d, VMAF %.2f / %.2f, short %v", j.CheckedEvery, j.CheckVMAF, j.CheckLowVMAF, j.CheckShort)
	}
	checks := checkCmds(cmds())
	if len(checks) != 1 {
		t.Fatalf("%d checks", len(checks))
	}
	c := checks[0]
	inputs := []string{}
	for i, a := range c {
		if a == "-i" && i+1 < len(c) {
			inputs = append(inputs, c[i+1])
		}
	}
	if len(inputs) != 2 || inputs[1] != src || !strings.HasSuffix(inputs[0], ".filecompare-partial") {
		t.Errorf("check inputs %v", inputs)
	}
	if f := argValue(c, "-lavfi"); !strings.Contains(f, "n_subsample=11") || !strings.Contains(f, fmt.Sprintf("[1:v:%d]split", j.Info.VideoIndex)) {
		t.Errorf("check filter %s", f)
	}
	if !strings.Contains(opts.Mode(), "each encode checked on every 11th frame") {
		t.Errorf("mode %q", opts.Mode())
	}
	if line := SearchResultLine(j); !strings.Contains(line, "checked on every 11th frame: VMAF") || strings.Contains(line, "SHORT") {
		t.Errorf("result line %q", line)
	}
}

// The check's progress climbs with the frames scored, not 0% then 100%:
// the filter's setpts=N leaves ffmpeg's out_time near 0 until the end.
func TestQualityCheckReportsProgress(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 100000)
	opts, _ := fakeOptions(t, fakeDefaults())
	plan, err := BuildEncodePlan(o, n, "", opts)
	if err != nil {
		t.Fatal(err)
	}
	var pcts []float64
	if err := RunEncode(context.Background(), plan, EncodeRunOptions{OnEvent: func(e EncodeEvent) {
		if e.Kind == EncodeCheck {
			pcts = append(pcts, e.Percent)
		}
	}}); err != nil {
		t.Fatal(err)
	}
	// The last 100 is the check's own, once the scores are read.
	want := []float64{0, 25, 50, 75, 100, 100}
	if fmt.Sprint(pcts) != fmt.Sprint(want) {
		t.Errorf("check progress %v, want %v", pcts, want)
	}
}

func TestProgressFrames(t *testing.T) {
	var got []float64
	on := progressFrames(200, func(pct float64) { got = append(got, pct) })
	for _, l := range []string{"frame=0", "out_time_us=5", "frame=1", "frame=50", "frame=51", "frame=bad", "frame=200", "progress=end", "frame=200", "frame=250"} {
		on(l)
	}
	if want := []float64{0, 25, 100}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Errorf("got %v, want %v", got, want)
	}
	progressFrames(0, func(float64) { t.Error("reported with no frame count") })("frame=10")
}

// A file whose whole-file score comes in under the target, even after
// the redos (here no CRF can make up a 40-point gap), is kept but
// flagged, in the note, the summary and the reports.
func TestQualityCheckFlagsShortFile(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 100000)
	opts, _ := fakeOptions(t, fakeDefaults())
	t.Setenv(fakeff.EnvFullVMAFDrop, "40")
	plan := runFake(t, o, n, opts)
	j := plan.Jobs[0]
	if j.Status != EncodeDone {
		t.Fatalf("%s %s", j.Status, j.Note)
	}
	if _, err := os.Stat(j.Dest); err != nil {
		t.Errorf("short file not kept: %v", err)
	}
	if !j.CheckShort || j.CheckVMAF >= opts.TargetVMAF {
		t.Errorf("check: VMAF %.2f, short %v", j.CheckVMAF, j.CheckShort)
	}
	if !strings.Contains(j.Note, "Quality check (every 11th frame) fell short") {
		t.Errorf("note %q", j.Note)
	}
	if s := SummarizeEncode(plan); s.CheckShort != 1 {
		t.Errorf("summary short %d", s.CheckShort)
	}
	if !strings.Contains(CheckText(j), "SHORT OF THE TARGET") {
		t.Errorf("check text %q", CheckText(j))
	}
	page := RenderEncodeHTML(plan, time.Now())
	if !strings.Contains(page, "Short in the quality check (1)") || !strings.Contains(page, "Redone after the quality check") || !strings.Contains(page, "<span class='bad'>") {
		t.Error("HTML report doesn't flag the file")
	}
	htmlPath, csvPath, err := WriteEncodeReports(plan, t.TempDir(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	_ = htmlPath
	b, _ := os.ReadFile(csvPath)
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if !strings.Contains(lines[0], "check_vmaf,check_vmaf_worst_5_percent,check_every,check_short") || !strings.Contains(lines[1], ",11,true,") {
		t.Errorf("CSV:\n%s", b)
	}
}

// 0 turns the check off; 1 scores every frame.
func TestQualityCheckOffOrEveryFrame(t *testing.T) {
	for _, every := range []int{0, 1} {
		base := t.TempDir()
		o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
		makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 100000)
		d := fakeDefaults()
		d.CheckEvery = every
		opts, cmds := fakeOptions(t, d)
		plan := runFake(t, o, n, opts)
		j := plan.Jobs[0]
		checks := checkCmds(cmds())
		switch every {
		case 0:
			if len(checks) != 0 || j.CheckedEvery != 0 || CheckText(j) != "" {
				t.Errorf("off: %d checks, every %d", len(checks), j.CheckedEvery)
			}
		case 1:
			if len(checks) != 1 || strings.Contains(argValue(checks[0], "-lavfi"), "n_subsample") || j.CheckedEvery != 1 {
				t.Errorf("every frame: %v", checks)
			}
			if !strings.Contains(CheckText(j), "checked on every frame") {
				t.Errorf("check text %q", CheckText(j))
			}
		}
	}
}

// A check that can't run is noted; the encode is kept.
func TestQualityCheckFailureKeepsEncode(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 100000)
	opts, _ := fakeOptions(t, fakeDefaults())
	t.Setenv(fakeff.EnvFullVMAFFail, "1")
	plan := runFake(t, o, n, opts)
	j := plan.Jobs[0]
	if j.Status != EncodeDone || j.CheckedEvery != 0 || j.CheckShort {
		t.Fatalf("%s every %d short %v: %s", j.Status, j.CheckedEvery, j.CheckShort, j.Note)
	}
	if !strings.Contains(j.Note, "Quality check not run") {
		t.Errorf("note %q", j.Note)
	}
	if _, err := os.Stat(j.Dest); err != nil {
		t.Error(err)
	}
}

func TestOrdinal(t *testing.T) {
	for n, want := range map[int]string{1: "1st", 2: "2nd", 3: "3rd", 4: "4th", 5: "5th", 11: "11th", 12: "12th", 13: "13th", 21: "21st", 22: "22nd", 112: "112th"} {
		if got := ordinal(n); got != want {
			t.Errorf("ordinal(%d) = %s", n, got)
		}
	}
	if CheckStage(1) != "every frame" || CheckStage(10) != "every 10th frame" {
		t.Error(CheckStage(1), CheckStage(10))
	}
}

// A file that falls short in the quality check is searched again, with
// the samples needing the target plus the gap the check showed, at a
// lower CRF, and encoded again; the search log tells the story.
func TestShortFileIsRedone(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 100000)
	opts, cmds := fakeOptions(t, fakeDefaults())
	// Fake VMAF = 110 - 0.5 × CRF on samples, 3 lower on the whole file:
	// the samples pass up to CRF 30 (95), the whole file only up to 24.
	t.Setenv(fakeff.EnvFullVMAFDrop, "3")
	plan, err := BuildEncodePlan(o, n, "", opts)
	if err != nil {
		t.Fatal(err)
	}
	var notes []string
	if err := RunEncode(context.Background(), plan, EncodeRunOptions{OnEvent: func(e EncodeEvent) {
		if e.Kind == EncodeSearchNote {
			notes = append(notes, e.Stage)
		}
	}}); err != nil {
		t.Fatal(err)
	}
	j := plan.Jobs[0]
	if j.Status != EncodeDone || j.Redos != 1 || j.CheckShort || j.CRF > 24 || j.CRFFrom != FromRedo {
		t.Fatalf("%s, redos %d, short %v, CRF %d (%s): %s", j.Status, j.Redos, j.CheckShort, j.CRF, j.CRFFrom, j.Note)
	}
	if j.CheckVMAF < opts.TargetVMAF {
		t.Errorf("check VMAF %.2f", j.CheckVMAF)
	}
	if !strings.HasPrefix(j.Note, "Redo 1: CRF 30 scored VMAF 92.00") || strings.Contains(j.Note, "fell short:") {
		t.Errorf("note %q", j.Note)
	}
	if full := fullEncodes(cmds()); len(full) != 2 || argValue(full[0], "-crf") != "30" || argValue(full[1], "-crf") != fmt.Sprint(j.CRF) {
		t.Errorf("%d full encodes", len(full))
	}
	if len(checkCmds(cmds())) != 2 {
		t.Errorf("%d checks", len(checkCmds(cmds())))
	}
	joined := strings.Join(notes, "\n")
	if !strings.Contains(joined, "CRF 30 fell short on the whole file (VMAF 92.00") || !strings.Contains(joined, "1 more sample at the hardest stretch the check found") ||
		!strings.Contains(joined, "the samples need VMAF 98.10") {
		t.Errorf("notes:\n%s", joined)
	}
	if s := SummarizeEncode(plan); s.CheckShort != 0 || s.Encoded != 1 || s.Redone != 1 {
		t.Errorf("summary %+v", s)
	}
	// The cache keeps the CRF that held, for a rerun.
	b := loadBatchState(plan)
	if e := b.cache.Entries["a.mkv"]; e.CRF != j.CRF || e.Settings != plan.Options.fingerprint() {
		t.Errorf("cache %+v", e)
	}
}

// At most maxRedos redos: a file that keeps falling short is then kept
// and flagged.
func TestRedosAreCapped(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 100000)
	opts, cmds := fakeOptions(t, fakeDefaults())
	opts.CloseEnoughVMAF = 0
	// The whole file falls further short the lower the CRF: no redo can
	// help (CRF 30, then 17, then 2).
	t.Setenv(fakeff.EnvFullVMAFGrow, "0.6")
	opts.MinCRF = 1
	opts.AlwaysEncode = true // CRF 2 would lose the comparison
	j := runFake(t, o, n, opts).Jobs[0]
	if j.Status != EncodeDone || j.Redos != maxRedos || len(fullEncodes(cmds())) != maxRedos+1 || !j.CheckShort {
		t.Fatalf("%s, redos %d, %d encodes, short %v: %s", j.Status, j.Redos, len(fullEncodes(cmds())), j.CheckShort, j.Note)
	}
	if !strings.Contains(j.Note, "Redo 2:") || !strings.Contains(j.Note, "Quality check (every 11th frame) fell short") {
		t.Errorf("note %q", j.Note)
	}
}

// Once 2 of a batch group's last 4 files fell short at first, the
// samples of later files must beat the target by the gap seen, so they
// hold the first time, each at its own CRF (no cap for the group).
func TestGroupRaisesTheBarAfterMisses(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	for _, ep := range []string{"e1", "e2", "e3"} {
		makeVideoFile(t, filepath.Join(o, "s1", ep+".mkv"), 110, 100000)
	}
	// e4 compresses better: with a cap at the CRF that held for e1 it
	// would be held back; with a margin it goes higher.
	makeVideoFile(t, filepath.Join(o, "s1", "e4.mkv"), 114, 100000)
	opts, _ := fakeOptions(t, fakeDefaults())
	t.Setenv(fakeff.EnvFullVMAFDrop, "3")
	plan, err := BuildEncodePlan(o, n, "", opts)
	if err != nil {
		t.Fatal(err)
	}
	var notes []string
	if err := RunEncode(context.Background(), plan, EncodeRunOptions{OnEvent: func(e EncodeEvent) {
		if e.Kind == EncodeSearchNote && strings.Contains(e.Stage, "of the last") {
			notes = append(notes, e.Job.Name()+": "+e.Stage)
		}
	}}); err != nil {
		t.Fatal(err)
	}
	byName := map[string]*EncodeJob{}
	for _, j := range plan.Jobs {
		byName[j.Source.Rel] = j
		if j.Status != EncodeDone || j.CheckShort {
			t.Errorf("%s: %s, short %v: %s", j.Source.Rel, j.Status, j.CheckShort, j.Note)
		}
	}
	held := byName["s1/e1.mkv"].CRF
	for _, ep := range []string{"s1/e1.mkv", "s1/e2.mkv"} {
		if j := byName[ep]; j.Redos != 1 {
			t.Errorf("%s: %d redos, CRF %d", ep, j.Redos, j.CRF)
		}
	}
	// The whole file scores 3 under the samples: they must reach 96.1.
	for _, ep := range []string{"s1/e3.mkv", "s1/e4.mkv"} {
		j := byName[ep]
		if j.Redos != 0 || j.VMAF < 96.1-1e-9 || j.CheckVMAF < 93 {
			t.Errorf("%s: %d redos, CRF %d, samples %.2f, whole file %.2f", ep, j.Redos, j.CRF, j.VMAF, j.CheckVMAF)
		}
	}
	if e3, e4 := byName["s1/e3.mkv"], byName["s1/e4.mkv"]; e3.CRF != held || e4.CRF <= held {
		t.Errorf("e3 at CRF %d, e4 at %d; e1 held at %d", e3.CRF, e4.CRF, held)
	}
	if len(notes) != 2 || !strings.Contains(notes[0], "2 of the last 2 checked files of this batch group fell short on the whole file, their samples overrating it by up to 3.00") ||
		!strings.Contains(notes[0], "the samples must beat the target by 3.10") {
		t.Errorf("notes %q", notes)
	}
}

// A margin out of reach falls back to the target itself rather than
// skipping the file.
func TestUnreachableMarginFallsBack(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	for _, ep := range []string{"e1", "e2", "e3"} {
		makeVideoFile(t, filepath.Join(o, "s1", ep+".mkv"), 110, 100000)
	}
	opts, _ := fakeOptions(t, fakeDefaults())
	opts.MinCRF = 20 // 110 - 0.5 × 20 = 100: VMAF 95 + 6 is out of reach
	t.Setenv(fakeff.EnvFullVMAFDrop, "6")
	plan, err := BuildEncodePlan(o, n, "", opts)
	if err != nil {
		t.Fatal(err)
	}
	var fellBack bool
	if err := RunEncode(context.Background(), plan, EncodeRunOptions{OnEvent: func(e EncodeEvent) {
		if e.Kind == EncodeSearchNote && strings.Contains(e.Stage, "the margin is out of reach") && e.Job.Source.Rel == "s1/e3.mkv" {
			fellBack = true
		}
	}}); err != nil {
		t.Fatal(err)
	}
	if j := plan.Jobs[2]; !fellBack || j.Status != EncodeDone {
		t.Errorf("fell back %v; e3 %s: %s", fellBack, j.Status, j.Note)
	}
}

// An even step would skip every odd frame, which in SVT-AV1's hierarchy
// are the least important ones, and score the file high.
func TestDefaultCheckEveryIsOdd(t *testing.T) {
	if DefaultCheckEvery%2 == 0 || DefaultEncodeOptions().CheckEvery != DefaultCheckEvery {
		t.Errorf("DefaultCheckEvery %d", DefaultCheckEvery)
	}
}

// When the whole file's worst 5% falls well short of the samples' (they
// missed its hardest stretch), the redo adds a sample at the stretch the
// check found hardest, scores the CRF that fell short on them, and finds
// the highest CRF that holds, without a close-enough stop on the way.
func TestRedoSamplesTheHardestStretch(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 100000)
	opts, cmds := fakeOptions(t, fakeDefaults())
	// Samples: VMAF 110 - 0.5 × CRF, worst 5% 2 lower; the whole file has
	// the same mean but its worst 5% is 8 lower; the hard sample scores 4
	// lower. CRF 30 passes on the samples (95, 93), not on the whole
	// file (87 against the floor of 90); the whole file holds up to 24.
	t.Setenv(fakeff.EnvFullVMAFDip, "8")
	t.Setenv(fakeff.EnvHardVMAFDrop, "4")
	plan, err := BuildEncodePlan(o, n, "", opts)
	if err != nil {
		t.Fatal(err)
	}
	var notes []string
	var steps []EncodeEvent
	if err := RunEncode(context.Background(), plan, EncodeRunOptions{OnEvent: func(e EncodeEvent) {
		switch e.Kind {
		case EncodeSearchNote:
			notes = append(notes, e.Stage)
		case EncodeSearchStep:
			steps = append(steps, e)
		}
	}}); err != nil {
		t.Fatal(err)
	}
	j := plan.Jobs[0]
	// The redo tracks the worst 5% halfway between the pooled samples'
	// (93) and the hard sample's (89): 91 at CRF 30, 4 over the whole
	// file's 87. Its bar is the floor plus that, plus 0.1: 94.1, CRF 23
	// (the hard sample falls as fast as the rest here).
	if j.Status != EncodeDone || j.Redos != 1 || j.CheckShort || j.CRF != 23 {
		t.Fatalf("%s, redos %d, short %v, CRF %d: %s", j.Status, j.Redos, j.CheckShort, j.CRF, j.Note)
	}
	// The prediction is the redo's CRF's, not the one that fell short.
	if want := j.sizes.predictBytes(j.Source.Size, j.Info.Duration); j.PredictedBytes != want || want <= 0 {
		t.Errorf("predicted %d bytes, the redo's samples say %d", j.PredictedBytes, want)
	}
	var hard [][]string
	for _, c := range cmds() {
		if strings.HasPrefix(filepath.Base(c[len(c)-1]), "hard") && argValue(c, "-c:v") == "copy" {
			hard = append(hard, c)
		}
	}
	if len(hard) != 1 {
		t.Fatalf("%d hard samples taken", len(hard))
	}
	// The check's worst stretch is at the start, which no sample covers.
	if ss := argValue(hard[0], "-ss"); ss != "0.000" {
		t.Errorf("hard sample at %s", ss)
	}
	joined := strings.Join(notes, "\n")
	for _, want := range []string{
		"searching below it, with 1 more sample at the hardest stretch the check found (0:03)",
		"with them, CRF 30 scores VMAF 94.88, worst 5% 91.00 on the samples (95.00 and 87.00 on the whole file): the samples need VMAF 95.10 and worst 5% 94.10",
	} {
		if !strings.Contains(joined, want) {
			t.Errorf("no note %q in:\n%s", want, joined)
		}
	}
	if strings.Count(joined, "close enough") != 1 { // the first search only
		t.Errorf("notes:\n%s", joined)
	}
	// The redo's tries mark the hard sample, for the telemetry.
	last := steps[len(steps)-1]
	if n := len(last.Samples); n != 5 || !last.Samples[4].Hard || last.Samples[0].Hard {
		t.Errorf("last try's samples %+v", last.Samples)
	}
}

// When the hardest stretches gain more from a lower CRF than the rest, as
// the whole file's worst 5% then does, the redo follows them halfway and
// stops where the whole file holds, not CRFs below.
func TestRedoFollowsTheHardStretches(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 100000)
	opts, _ := fakeOptions(t, fakeDefaults())
	// Samples: VMAF 110 - 0.5 × CRF, worst 5% 2 lower. The whole file's
	// worst 5% is 4 + 0.4 × (CRF - 20) lower: 87 at CRF 30, short of the
	// floor of 90, and 90.6 at 26. The hard sample loses 0.8 × (CRF -
	// 20) more: CRF 30 scores 87, worst 5% 85.
	t.Setenv(fakeff.EnvFullVMAFDip, "4")
	t.Setenv(fakeff.EnvFullDipGrow, "0.4")
	t.Setenv(fakeff.EnvHardVMAFGrow, "0.8")
	j := runFake(t, o, n, opts).Jobs[0]
	// Holding the pooled gap (6) would need 96.1 on the samples: CRF 23,
	// 3.3 over the floor on the whole file. Following the hard sample
	// halfway: CRF 26, 0.6 over.
	if j.Status != EncodeDone || j.Redos != 1 || j.CheckShort || j.CRF != 26 {
		t.Fatalf("%s, redos %d, short %v, CRF %d: %s", j.Status, j.Redos, j.CheckShort, j.CRF, j.Note)
	}
}

func TestBlendSpotLow(t *testing.T) {
	smp := []sample{{}, {hard: true, isStart: true}, {hard: true, spot: true}, {hard: true, spot: true}}
	v := [][]float64{{95}, {80}, {84}, {86}}
	if got := blendSpotLow(smp, v, 94); got != 89.5 { // (94 + 85) / 2
		t.Errorf("blend %g", got)
	}
	if got := blendSpotLow(smp[:2], v[:2], 94); got != 94 {
		t.Errorf("no spots: %g", got)
	}
}

// A redo's lower CRF makes a bigger file. When that file would lose the
// comparison, the redo stops there and the file is skipped as not worth
// encoding, rather than encoded again for the comparison to throw away.
func TestRedoThatWouldLoseIsSkipped(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 100000)
	opts, cmds := fakeOptions(t, fakeDefaults())
	// As in TestRedoSamplesTheHardestStretch: CRF 30 passes on the
	// samples, falls short on the whole file, and the redo picks CRF 23.
	// The fake's encodes are (60 - CRF) / 50 of the source: 0.6 at CRF
	// 30 wins at a 50% threshold, 0.74 at CRF 23 loses.
	t.Setenv(fakeff.EnvFullVMAFDip, "8")
	t.Setenv(fakeff.EnvHardVMAFDrop, "4")
	opts.ThresholdPercent = 50
	plan, err := BuildEncodePlan(o, n, "", opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := RunEncode(context.Background(), plan, EncodeRunOptions{}); err != nil {
		t.Fatal(err)
	}
	j := plan.Jobs[0]
	if j.Status != EncodeSkipped || !j.NotWorth || j.Redos != 1 || j.CRF != 23 {
		t.Fatalf("%s, not worth %v, redos %d, CRF %d: %s", j.Status, j.NotWorth, j.Redos, j.CRF, j.Note)
	}
	if !strings.Contains(j.Note, "Redo 1: CRF 30") || !strings.Contains(j.Note, "Not worth encoding at CRF 23") {
		t.Errorf("note %q", j.Note)
	}
	if full := len(fullEncodes(cmds())); full != 1 { // only the encode that fell short
		t.Errorf("%d full encodes", full)
	}
	if _, err := os.Stat(filepath.Join(n, "a.mkv")); !os.IsNotExist(err) {
		t.Errorf("New has a.mkv: %v", err)
	}
	entries, _ := os.ReadDir(n)
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".filecompare-partial") {
			t.Errorf("left %s", e.Name())
		}
	}
}

// A redo's hard samples sit at the check's worst stretches that no sample
// covered, at most maxHardSamples, a sample apart; none for a file
// sampled whole.
func TestHardSpots(t *testing.T) {
	o := DefaultEncodeOptions()
	o.SampleSeconds = 20 // 2 × 20 s from 333 s up
	info := &MediaInfo{Duration: 600}
	sp := &VMAFSpread{Worst: []WorstSpot{
		{Start: 198, InSample: true}, {Start: 2}, {Start: 14}, {Start: 590}, {Start: 300},
	}}
	got := hardSpots(o, info, sp)
	// 2 → 3 s; 14 → 15 s is within 20 s of it; 590 → 591 s.
	if len(got) != 2 || math.Abs(got[0]*600-3) > 1e-9 || math.Abs(got[1]*600-591) > 1e-9 {
		t.Errorf("spots %v", got)
	}
	if got := hardSpots(o, &MediaInfo{Duration: 30}, sp); got != nil {
		t.Errorf("sampled whole: %v", got)
	}
	if got := hardSpots(o, info, nil); got != nil {
		t.Errorf("no check: %v", got)
	}
}

// With hard samples each stands for its own stretch of the file, the
// usual samples for the rest; without them every frame counts the same.
func TestPoolScores(t *testing.T) {
	reg := []float64{90, 92, 94, 96}
	hardV := []float64{80, 82}
	info := &MediaInfo{Duration: 100}
	plain := []sample{{seconds: 10}, {seconds: 10}}
	if v, low := poolScores(plain, [][]float64{reg, hardV}, info); math.Abs(v-89) > 1e-9 || low != 80 {
		t.Errorf("plain: %.2f %.2f", v, low)
	}
	withHard := []sample{{seconds: 10}, {seconds: 10, hard: true}}
	// 90 s of the file at the usual samples' 93, 10 s at 81: 91.8.
	v, low := poolScores(withHard, [][]float64{reg, hardV}, info)
	if math.Abs(v-91.8) > 1e-9 {
		t.Errorf("mean %.3f", v)
	}
	// The worst 5 s: the hard sample's 80 (5 s) reaches it.
	if low != 80 {
		t.Errorf("low %.2f", low)
	}
	// 1 s of hard frames in 100: the worst 5% reaches into the usual
	// samples' 90.
	short := []sample{{seconds: 10}, {seconds: 1, hard: true}}
	if _, low := poolScores(short, [][]float64{reg, {80}}, info); low != 90 {
		t.Errorf("short hard sample: low %.2f", low)
	}
}

// A file whose samples reach the target, but not the bar a weak start
// raises above it, is searched for the target itself, not skipped.
func TestUnreachableRaisedBarFallsBack(t *testing.T) {
	base := t.TempDir()
	o := filepath.Join(base, "o")
	src := filepath.Join(o, "a.mkv")
	makeVideoFile(t, src, 110, 100000)
	opts, _ := fakeOptions(t, fakeDefaults())
	// The other samples score 110 - 0.5 × CRF, the start sample 4 lower,
	// counting for a tenth: at CRF 26 the mean is 96.6 and the bar 99.
	opts.StartSampleSeconds, opts.MinCRF = DefaultStartSampleSeconds, 26
	opts.StartMargin, opts.MaxRaise = 1, 0 // the whole gap, with no limit
	t.Setenv(fakeff.EnvDuration, "100")
	t.Setenv(fakeff.EnvStartVMAFDrop, "4")
	j := runFake(t, o, filepath.Join(base, "n"), opts).Jobs[0]
	if j.Status != EncodeDone || j.CRF != 29 || j.VMAF < 95 || !strings.Contains(j.Note, "searched for the target itself") {
		t.Errorf("%s, CRF %d, VMAF %.2f: %s", j.Status, j.CRF, j.VMAF, j.Note)
	}
	// Short of the target itself: still skipped, and says so.
	makeVideoFile(t, src, 100, 100000)
	opts.AlwaysEncode = true // not stopped early as a loss
	if j := runFake(t, o, filepath.Join(base, "n2"), opts).Jobs[0]; j.Status != EncodeSkipped || !strings.Contains(j.Note, "not reached") {
		t.Errorf("short of the target: %s, VMAF %.2f: %s", j.Status, j.VMAF, j.Note)
	}
}

// A file only the raised bar makes too big to be worth encoding is searched
// for the target itself before it is skipped.
func TestRaisedBarNotWorthFallsBack(t *testing.T) {
	base := t.TempDir()
	o := filepath.Join(base, "o")
	src := filepath.Join(o, "a.mkv")
	makeVideoFile(t, src, 110, 100000)
	opts, cmds := fakeOptions(t, fakeDefaults())
	// The other samples score 110 - 0.5 × CRF, the start sample 8 lower,
	// counting for a tenth. With the whole gap the bar is 103: CRF 12, at
	// (60 - CRF) / 50 = 96% of the original, which loses. The target
	// itself: CRF 28 (95.2), at 64%.
	opts.StartSampleSeconds, opts.StartMargin, opts.LowVMAFMargin = DefaultStartSampleSeconds, 1, 20
	opts.MaxRaise = 0
	t.Setenv(fakeff.EnvDuration, "100")
	t.Setenv(fakeff.EnvStartVMAFDrop, "8")
	n := filepath.Join(base, "n")
	j := runFake(t, o, n, opts).Jobs[0]
	if j.Status != EncodeDone || j.NotWorth || j.CRF != 28 || !strings.Contains(j.Note, "not worth encoding at the bar set above the target 95") {
		t.Fatalf("%s, CRF %d, VMAF %.2f: %s", j.Status, j.CRF, j.VMAF, j.Note)
	}
	if full := fullEncodes(cmds()); len(full) != 1 || argValue(full[0], "-crf") != "28" {
		t.Errorf("full encodes %v", full)
	}
	// Encoded again, both searches come from the cache.
	if err := os.Remove(filepath.Join(n, "a.mkv")); err != nil {
		t.Fatal(err)
	}
	if j := runFake(t, o, n, opts).Jobs[0]; j.Status != EncodeDone || j.CRF != 28 || j.NewTries != 0 {
		t.Errorf("again: %s, CRF %d, %d new tries: %s", j.Status, j.CRF, j.NewTries, j.Note)
	}
	// Too big at the target itself as well (CRF 15, 90%): still skipped.
	makeVideoFile(t, src, 103, 100000)
	t.Setenv(fakeff.EnvStartVMAFDrop, "1")
	if j := runFake(t, o, filepath.Join(base, "n2"), opts).Jobs[0]; j.Status != EncodeSkipped || !j.NotWorth || j.CRF != 15 || !strings.HasPrefix(j.Note, "Not worth encoding") {
		t.Errorf("no win: %s, CRF %d: %s", j.Status, j.CRF, j.Note)
	}
}

func TestPlainMayWin(t *testing.T) {
	o := DefaultEncodeOptions() // 93, worst 5% 88
	for _, c := range []struct {
		vmaf, low float64
		want      bool
	}{
		{98.3, 93.5, true},
		{94.3, 91.8, true},
		{93.4, 91, false},   // the search would stop here for the target too
		{96, 89, false},     // held by the worst 5%, which no bar raises
		{92.4, 89.7, false}, // short of the target itself
	} {
		if got := o.plainMayWin(&EncodeJob{VMAF: c.vmaf, LowVMAF: c.low}); got != c.want {
			t.Errorf("%g / %g: %v", c.vmaf, c.low, got)
		}
	}
}

// Samples that disagree must beat the target by SpreadMargin times how
// far apart their means are, so the search settles lower.
func TestSpreadMarginRaisesTheBar(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 100000)
	opts, _ := fakeOptions(t, fakeDefaults())
	if opts.SpreadMargin != 0.3 {
		t.Fatalf("default spread margin %g", opts.SpreadMargin)
	}
	// Mean 110 - 0.5 × CRF, the 4 samples 2 apart: scaled to two
	// samples' worth (see meanSpread) that is 1.10, so the bar is 95.33
	// and the search settles on CRF 29 (95.5) rather than 30 (95).
	t.Setenv(fakeff.EnvSampleSpread, "2")
	var done []string
	plan, err := BuildEncodePlan(o, n, "", opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := RunEncode(context.Background(), plan, EncodeRunOptions{OnEvent: func(e EncodeEvent) {
		if e.Kind == EncodeSearchDone {
			done = append(done, e.Stage)
		}
	}}); err != nil {
		t.Fatal(err)
	}
	j := plan.Jobs[0]
	if j.Status != EncodeDone || j.CRF != 29 || j.Redos != 0 {
		t.Fatalf("%s, CRF %d, redos %d: %s %q", j.Status, j.CRF, j.Redos, j.Note, done)
	}
	if len(done) != 1 || !strings.Contains(done[0], "highest CRF reaching VMAF 95.33 (the target plus 0.3 × the samples' spread of 1.10)") {
		t.Errorf("done %q", done)
	}
	// Off: back to CRF 30.
	n2 := filepath.Join(base, "n2")
	opts.SpreadMargin = 0
	if j := runFake(t, o, n2, opts).Jobs[0]; j.CRF != 30 {
		t.Errorf("without the margin: CRF %d", j.CRF)
	}
}

func TestMeanSpread(t *testing.T) {
	smp := []sample{{}, {}, {hard: true}}
	v := [][]float64{{90, 92}, {94, 96}, {50}}
	if got := meanSpread(smp, v); got != 4 {
		t.Errorf("spread %g", got)
	}
	if got := meanSpread(smp[:1], v[:1]); got != 0 {
		t.Errorf("one sample: %g", got)
	}
	// Six samples spanning the same 4 points are scaled to two samples'
	// worth: a wider range is expected from more samples.
	six := make([]sample, 6)
	sv := [][]float64{{90}, {91}, {92}, {93}, {94}, {92}}
	if got := meanSpread(six, sv); math.Abs(got-4*1.128/2.534) > 1e-9 {
		t.Errorf("six samples: %g", got)
	}
	// Izen at CRF 36 in 0.4.22's telemetry: a raw range of 3.96 over 6
	// samples, mean 95.96, target 95. Unscaled the bar was 96.19 (fail);
	// scaled it is about 95.53.
	izen := [][]float64{{95.76}, {96.76}, {96.23}, {98.37}, {94.41}, {94.45}}
	if bar := 95 + 0.3*meanSpread(six, izen); bar > 95.6 || bar < 95.5 {
		t.Errorf("bar %.2f", bar)
	}
	// Past the table, the last factor is used.
	if rangeFactor(20) != rangeFactor(10) || rangeFactor(1) != rangeFactor(2) {
		t.Error("rangeFactor bounds")
	}
}

// A spread saved before it was scaled for the sample count (json
// "spread") isn't read back as one.
func TestOldUnscaledSpreadIsNotReused(t *testing.T) {
	var p samplePoint
	if err := json.Unmarshal([]byte(`{"crf":30,"vmaf":95,"spread":3.96}`), &p); err != nil {
		t.Fatal(err)
	}
	if p.Spread != nil {
		t.Errorf("old spread read as %g", *p.Spread)
	}
	if err := json.Unmarshal([]byte(`{"crf":30,"vmaf":95,"spread2":1.76}`), &p); err != nil || p.Spread == nil || *p.Spread != 1.76 {
		t.Errorf("new spread: %v", err)
	}
}

// A measurement saved before the spread was recorded isn't reused while
// a spread margin is on (its bar can't be told); one with it is.
func TestSavedPointsKeepTheSpread(t *testing.T) {
	b := &batchState{}
	dir := t.TempDir()
	src := filepath.Join(dir, "a.mkv")
	if err := os.WriteFile(src, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	j := &EncodeJob{Source: &FileEntry{Rel: "a.mkv", Path: src, Size: 1}}
	b.recordPoint(j, "efp", 4, 30, sampleResult{vmaf: 95, spread: 1.5, spreadKnown: true})
	b.recordPoint(j, "efp", 4, 31, sampleResult{vmaf: 94})
	if r, ok := b.knownPoint(j, "efp", 4, 30); !ok || !r.spreadKnown || r.spread != 1.5 {
		t.Errorf("CRF 30: %+v %v", r, ok)
	}
	if r, ok := b.knownPoint(j, "efp", 4, 31); !ok || r.spreadKnown {
		t.Errorf("CRF 31: %+v %v", r, ok)
	}
}

// Each sampled file gets a sample at its very start, which counts for its
// own share of the file: a poor start of a short file shows in the worst
// 5% and moves the pick, without weighing like a third of the file.
func TestStartSampleCountsForItsShare(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 100000)
	opts, cmds := fakeOptions(t, fakeDefaults())
	opts.StartSampleSeconds = DefaultStartSampleSeconds
	opts.StartSampleMinMinutes = 0 // a 100 s clip; see TestShortClipsSkipTheStartSample
	opts.StartMargin = 0           // see TestStartMarginRaisesTheBar
	// 100 s: 2 samples of 10 s, plus 10 s at the start scoring 6 lower.
	// That 10% of the file sets the worst 5% (needs 90: score 96, CRF 28)
	// and pulls the mean down 0.6.
	t.Setenv(fakeff.EnvDuration, "100")
	t.Setenv(fakeff.EnvStartVMAFDrop, "6")
	j := runFake(t, o, n, opts).Jobs[0]
	if j.Status != EncodeDone || j.CRF != 28 {
		t.Fatalf("%s, CRF %d: %s", j.Status, j.CRF, j.Note)
	}
	var starts [][]string
	for _, c := range cmds() {
		if filepath.Base(c[len(c)-1]) == "start.mkv" && argValue(c, "-c:v") == "copy" {
			starts = append(starts, c)
		}
	}
	if len(starts) != 1 || argValue(starts[0], "-ss") != "0.000" || argValue(starts[0], "-t") != "10.000" {
		t.Fatalf("start samples %v", starts)
	}
	// Its size isn't in the prediction: the usual samples' share.
	if s := j.sizes; s.Seconds != 20 {
		t.Errorf("predicted from %g s of samples", s.Seconds)
	}
	// Off: CRF 30, as the usual samples alone say.
	opts.StartSampleSeconds = 0
	if j := runFake(t, o, filepath.Join(base, "n2"), opts).Jobs[0]; j.CRF != 30 {
		t.Errorf("without the start sample: CRF %d", j.CRF)
	}
}

// A start sample that trails the others raises the bar by StartMargin
// times how far it trails them, so the search settles lower.
func TestStartMarginRaisesTheBar(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 100000)
	opts, _ := fakeOptions(t, fakeDefaults())
	if opts.StartMargin != 0.5 {
		t.Fatalf("default start margin %g", opts.StartMargin)
	}
	opts.StartSampleSeconds = DefaultStartSampleSeconds
	opts.StartSampleMinMinutes = 0 // a 100 s clip
	// 100 s: samples score 110 - 0.5 × CRF, the start sample 1 lower,
	// counting for a tenth of the mean. By default the bar is 95.5: CRF 28
	// (95.9), not CRF 29 (95.4), which passes without the margin.
	t.Setenv(fakeff.EnvDuration, "100")
	t.Setenv(fakeff.EnvStartVMAFDrop, "1")
	var done []string
	plan, err := BuildEncodePlan(o, n, "", opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := RunEncode(context.Background(), plan, EncodeRunOptions{OnEvent: func(e EncodeEvent) {
		if e.Kind == EncodeSearchDone {
			done = append(done, e.Stage)
		}
	}}); err != nil {
		t.Fatal(err)
	}
	j := plan.Jobs[0]
	if j.Status != EncodeDone || j.CRF != 28 {
		t.Fatalf("%s, CRF %d: %s", j.Status, j.CRF, j.Note)
	}
	if len(done) != 1 || !strings.Contains(done[0], "highest CRF reaching VMAF 95.50 (the target plus 0.5 × the 1.00 the start sample trails them by)") {
		t.Errorf("done %q", done)
	}
	// The whole gap: the bar is 96, CRF 27 (96.4).
	opts.StartMargin = 1
	if j := runFake(t, o, filepath.Join(base, "n1"), opts).Jobs[0]; j.CRF != 27 {
		t.Errorf("a margin of 1: CRF %d", j.CRF)
	}
	opts.StartMargin = 0
	if j := runFake(t, o, filepath.Join(base, "n2"), opts).Jobs[0]; j.CRF != 29 {
		t.Errorf("without the margin: CRF %d", j.CRF)
	}
	// A start sample scoring better than the others changes nothing.
	t.Setenv(fakeff.EnvStartVMAFDrop, "-1")
	opts.StartMargin = 1
	if j := runFake(t, o, filepath.Join(base, "n3"), opts).Jobs[0]; j.CRF != 30 {
		t.Errorf("a better start: CRF %d", j.CRF)
	}
}

// However weak the start and however far apart the samples, the bar rises
// by at most MaxRaise.
func TestRaiseIsLimited(t *testing.T) {
	base := t.TempDir()
	o := filepath.Join(base, "o")
	makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 100000)
	opts, _ := fakeOptions(t, fakeDefaults())
	if opts.MaxRaise != 1 {
		t.Fatalf("default limit %g", opts.MaxRaise)
	}
	// The other samples score 110 - 0.5 × CRF, the start sample 6 lower,
	// counting for a tenth. Half the gap is 3, limited to 1: the bar is 96,
	// reached at CRF 26 (96.4), not 27 (95.9).
	opts.StartSampleSeconds, opts.LowVMAFMargin = DefaultStartSampleSeconds, 20
	t.Setenv(fakeff.EnvDuration, "100")
	t.Setenv(fakeff.EnvStartVMAFDrop, "6")
	var done []string
	plan, err := BuildEncodePlan(o, filepath.Join(base, "n"), "", opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := RunEncode(context.Background(), plan, EncodeRunOptions{OnEvent: func(e EncodeEvent) {
		if e.Kind == EncodeSearchDone {
			done = append(done, e.Stage)
		}
	}}); err != nil {
		t.Fatal(err)
	}
	if j := plan.Jobs[0]; j.Status != EncodeDone || j.CRF != 26 {
		t.Fatalf("%s, CRF %d: %s", j.Status, j.CRF, j.Note)
	}
	if len(done) != 1 || !strings.Contains(done[0], "reaching VMAF 96.00 (the target plus 0.5 × the 6.00 the start sample trails them by, limited to 1)") {
		t.Errorf("done %q", done)
	}
	// No limit: the bar is 98, CRF 22 (98.4).
	opts.MaxRaise = 0
	if j := runFake(t, o, filepath.Join(base, "n2"), opts).Jobs[0]; j.CRF != 22 {
		t.Errorf("no limit: CRF %d", j.CRF)
	}
}

func TestRaise(t *testing.T) {
	o := DefaultEncodeOptions() // 0.3 × the spread, 0.5 × the start's lag, at most 1
	for _, c := range []struct {
		spread, lag, want float64
		limited           bool
	}{
		{0, 0, 0, false}, {1, 0.4, 0.5, false}, {6.6, 0, 1, true}, {4, 6.4, 1, true},
	} {
		if got, limited := o.raise(sampleResult{spread: c.spread, startLag: c.lag}); !near(got, c.want) || limited != c.limited {
			t.Errorf("spread %g, lag %g: %g, %v", c.spread, c.lag, got, limited)
		}
	}
	a, b := o, o
	b.MaxRaise = 0
	if a.fingerprint() == b.fingerprint() {
		t.Error("picks with and without the limit share a cache entry")
	}
}

func TestStartLag(t *testing.T) {
	smp := []sample{{}, {}, {hard: true, isStart: true}, {hard: true}}
	v := [][]float64{{94, 96}, {92, 94}, {91}, {50}}
	if got := startLag(smp, v); got != 3 {
		t.Errorf("lag %g", got)
	}
	v[2] = []float64{97}
	if got := startLag(smp, v); got != 0 {
		t.Errorf("a better start: %g", got)
	}
	if got := startLag(smp[:2], v[:2]); got != 0 {
		t.Errorf("no start sample: %g", got)
	}
}

// A file that falls short by at most NearMissVMAF (and NearMissLow) is
// kept, not redone: by default whatever its encode took, or with
// NearMissMinutes, only when its full encode took that long.
func TestNearMissIsKept(t *testing.T) {
	base := t.TempDir()
	o := filepath.Join(base, "o")
	makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 100000)
	opts, _ := fakeOptions(t, fakeDefaults())
	if opts.NearMissVMAF != 0.25 || opts.NearMissLow != 1 || opts.NearMissMinutes != 0 {
		t.Fatalf("defaults %g %g %g", opts.NearMissVMAF, opts.NearMissLow, opts.NearMissMinutes)
	}
	// CRF 30 scores 95 on the samples; the whole file 0.2 lower.
	t.Setenv(fakeff.EnvFullVMAFDrop, "0.2")
	// With a 30-minute minimum, the fake's encodes take no time, so
	// they're redone.
	opts.NearMissMinutes = 30
	if j := runFake(t, o, filepath.Join(base, "n1"), opts).Jobs[0]; j.Redos != 1 || j.NearMiss {
		t.Errorf("a quick encode: redos %d, near miss %v: %s", j.Redos, j.NearMiss, j.Note)
	}
	opts.NearMissMinutes = 0 // the default: every encode
	j := runFake(t, o, filepath.Join(base, "n2"), opts).Jobs[0]
	if j.Status != EncodeDone || j.Redos != 0 || j.CheckShort || !j.NearMiss || j.CRF != 30 {
		t.Fatalf("%s, redos %d, short %v, near miss %v, CRF %d: %s", j.Status, j.Redos, j.CheckShort, j.NearMiss, j.CRF, j.Note)
	}
	if !strings.Contains(j.Note, "fell short: VMAF 94.80") || !strings.Contains(j.Note, "accepted as a near miss (within 0.25, worst 5% within 1)") {
		t.Errorf("note %q", j.Note)
	}
	// 0.3 short is past the margin: redone.
	t.Setenv(fakeff.EnvFullVMAFDrop, "0.3")
	if j := runFake(t, o, filepath.Join(base, "n3"), opts).Jobs[0]; j.Redos != 1 || j.NearMiss {
		t.Errorf("0.3 short: redos %d, near miss %v", j.Redos, j.NearMiss)
	}
	// Off.
	t.Setenv(fakeff.EnvFullVMAFDrop, "0.2")
	opts.NearMissVMAF = 0
	if j := runFake(t, o, filepath.Join(base, "n4"), opts).Jobs[0]; j.Redos != 1 || j.NearMiss {
		t.Errorf("off: redos %d, near miss %v", j.Redos, j.NearMiss)
	}
}

// A 4K source aims Target4KPlus higher and is encoded without temporal
// filtering, unless TemporalFilter4K or its folder's settings keep it.
func TestFourKAimsHigherWithoutTemporalFilter(t *testing.T) {
	base := t.TempDir()
	o := filepath.Join(base, "o")
	makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 100000)
	opts, cmds := fakeOptions(t, fakeDefaults())
	if opts.Target4KPlus != 2 || opts.TemporalFilter4K || !opts.TemporalFilter {
		t.Fatalf("defaults: plus %g, 4K filter %v, filter %v", opts.Target4KPlus, opts.TemporalFilter4K, opts.TemporalFilter)
	}
	tfOff := func(c []string) bool { return strings.Contains(argValue(c, "-svtav1-params"), "enable-tf=0") }
	fullTF := func() (off bool) {
		for _, c := range fullEncodes(cmds()) {
			off = tfOff(c)
		}
		return off
	}
	// 1080p: VMAF 110 - 0.5 × CRF reaches 95 at CRF 30, filtered.
	j := runFake(t, o, filepath.Join(base, "n1"), opts).Jobs[0]
	if j.CRF != 30 || fullTF() || j.TargetVMAF != 0 {
		t.Fatalf("1080p: CRF %d, filter off %v, target %g", j.CRF, fullTF(), j.TargetVMAF)
	}
	// 4K: 97 by CRF 26 (25 passes close enough), unfiltered.
	t.Setenv(fakeff.EnvWidth, "3840")
	t.Setenv(fakeff.EnvHeight, "2160")
	j = runFake(t, o, filepath.Join(base, "n2"), opts).Jobs[0]
	if j.Status != EncodeDone || j.CRF < 25 || j.CRF > 26 || j.VMAF < 97 || !fullTF() || j.TargetVMAF != 97 || j.TemporalFilter {
		t.Fatalf("4K: %s, CRF %d, filter off %v, target %g: %s", j.Status, j.CRF, fullTF(), j.TargetVMAF, j.Note)
	}
	// Portrait 4K is treated the same, and scored with the 4K model.
	t.Setenv(fakeff.EnvWidth, "2160")
	t.Setenv(fakeff.EnvHeight, "3840")
	j = runFake(t, o, filepath.Join(base, "portrait"), opts).Jobs[0]
	if j.Status != EncodeDone || j.VMAF < 97 || !fullTF() || j.TargetVMAF != 97 || j.TemporalFilter {
		t.Fatalf("portrait 4K: %s, CRF %d, filter off %v, target %g: %s", j.Status, j.CRF, fullTF(), j.TargetVMAF, j.Note)
	}
	runs := vmafCmds(cmds())
	if last := strings.Join(runs[len(runs)-1], " "); !strings.Contains(last, "vmaf_4k_v0.6.1") {
		t.Errorf("portrait 4K scored with %s", last)
	}
	t.Setenv(fakeff.EnvWidth, "3840")
	t.Setenv(fakeff.EnvHeight, "2160")
	// Kept on by the option, or by the folder.
	opts.TemporalFilter4K = true
	if j := runFake(t, o, filepath.Join(base, "n3"), opts).Jobs[0]; fullTF() || !j.TemporalFilter {
		t.Errorf("4K filter on: off %v", fullTF())
	}
	opts.TemporalFilter4K = false
	if err := os.WriteFile(filepath.Join(o, BatchMarker), []byte("temporal-filter=on\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if j := runFake(t, o, filepath.Join(base, "n4"), opts).Jobs[0]; fullTF() || !j.TemporalFilter {
		t.Errorf("folder on: off %v", fullTF())
	}
	_ = os.Remove(filepath.Join(o, BatchMarker))
	// No raise: the same target as 1080p.
	opts.Target4KPlus = 0
	if j := runFake(t, o, filepath.Join(base, "n5"), opts).Jobs[0]; j.CRF != 30 || j.TargetVMAF != 0 {
		t.Errorf("no raise: CRF %d, target %g", j.CRF, j.TargetVMAF)
	}
}

// Every sampled file gets the start sample by default; with
// StartSampleMinMinutes set, clips under it are searched without one.
func TestShortClipsSkipTheStartSample(t *testing.T) {
	if DefaultEncodeOptions().StartSampleMinMinutes != 0 {
		t.Fatalf("default %g", DefaultEncodeOptions().StartSampleMinMinutes)
	}
	if _, ok := DefaultEncodeOptions().startSampleSpan(&MediaInfo{Duration: 100}); !ok {
		t.Error("by default a 100 s clip should get a start sample")
	}
	if strings.Contains(DefaultEncodeOptions().Mode(), "files from") {
		t.Errorf("mode %q", DefaultEncodeOptions().Mode())
	}
	o := DefaultEncodeOptions()
	o.StartSampleMinMinutes = 5
	for _, tc := range []struct {
		secs float64
		want bool
	}{{100, false}, {299, false}, {300, true}, {1800, true}} {
		if _, ok := o.startSampleSpan(&MediaInfo{Duration: tc.secs}); ok != tc.want {
			t.Errorf("%g s: start sample %v", tc.secs, ok)
		}
	}
	if !strings.Contains(o.Mode(), "(files from 5 minutes)") {
		t.Errorf("mode %q", o.Mode())
	}

	// End to end, set to 5: a 100 s clip takes no start sample.
	for _, tc := range []struct {
		dur  string
		want bool
	}{{"100", false}, {"400", true}} {
		base := t.TempDir()
		src, n := filepath.Join(base, "o"), filepath.Join(base, "n")
		makeVideoFile(t, filepath.Join(src, "a.mkv"), 110, 100000)
		opts, cmds := fakeOptions(t, fakeDefaults())
		opts.StartSampleSeconds, opts.StartSampleMinMinutes = DefaultStartSampleSeconds, 5
		t.Setenv(fakeff.EnvDuration, tc.dur)
		if j := runFake(t, src, n, opts).Jobs[0]; j.Status != EncodeDone {
			t.Fatalf("%s s: %s %s", tc.dur, j.Status, j.Note)
		}
		took := false
		for _, c := range cmds() {
			if strings.HasSuffix(c[len(c)-1], "start.mkv") {
				took = true
			}
		}
		if took != tc.want {
			t.Errorf("%s s: start sample taken %v", tc.dur, took)
		}
	}
}
