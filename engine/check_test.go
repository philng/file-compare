package engine

import (
	"context"
	"fmt"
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
	if j.CheckedEvery != 10 || j.CheckShort || j.CheckVMAF < opts.TargetVMAF {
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
	if !strings.Contains(joined, "CRF 30 fell short on the whole file (VMAF 92.00") || !strings.Contains(joined, "samples needing VMAF 98.10") {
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
