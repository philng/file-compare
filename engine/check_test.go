package engine

import (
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
// every 5th frame, and a file that matches the search passes.
func TestQualityCheckScoresWholeFile(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	src := filepath.Join(o, "a.mkv")
	makeVideoFile(t, src, 110, 100000)
	opts, cmds := fakeOptions(t, fakeDefaults())
	if opts.CheckEvery != 5 {
		t.Fatalf("default CheckEvery %d", opts.CheckEvery)
	}
	plan := runFake(t, o, n, opts)
	j := plan.Jobs[0]
	if j.Status != EncodeDone {
		t.Fatalf("%s %s", j.Status, j.Note)
	}
	if j.CheckedEvery != 5 || j.CheckShort || j.CheckVMAF < opts.TargetVMAF {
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
	if f := argValue(c, "-lavfi"); !strings.Contains(f, "n_subsample=5") || !strings.Contains(f, fmt.Sprintf("[1:v:%d]", j.Info.VideoIndex)) {
		t.Errorf("check filter %s", f)
	}
	if !strings.Contains(opts.Mode(), "each encode checked on every 5th frame") {
		t.Errorf("mode %q", opts.Mode())
	}
	if line := SearchResultLine(j); !strings.Contains(line, "checked on every 5th frame: VMAF") || strings.Contains(line, "SHORT") {
		t.Errorf("result line %q", line)
	}
}

// A file whose whole-file score comes in under the target is kept but
// flagged, in the note, the summary and the reports.
func TestQualityCheckFlagsShortFile(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 100000)
	opts, _ := fakeOptions(t, fakeDefaults())
	t.Setenv(fakeff.EnvFullVMAFDrop, "3")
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
	if !strings.Contains(j.Note, "Quality check (every 5th frame) fell short") {
		t.Errorf("note %q", j.Note)
	}
	if s := SummarizeEncode(plan); s.CheckShort != 1 {
		t.Errorf("summary short %d", s.CheckShort)
	}
	if !strings.Contains(CheckText(j), "SHORT OF THE TARGET") {
		t.Errorf("check text %q", CheckText(j))
	}
	page := RenderEncodeHTML(plan, time.Now())
	if !strings.Contains(page, "Short in the quality check (1)") || !strings.Contains(page, "<span class='bad'>") {
		t.Error("HTML report doesn't flag the file")
	}
	htmlPath, csvPath, err := WriteEncodeReports(plan, t.TempDir(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	_ = htmlPath
	b, _ := os.ReadFile(csvPath)
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	if !strings.Contains(lines[0], "check_vmaf,check_vmaf_worst_5_percent,check_every,check_short") || !strings.Contains(lines[1], ",5,true,") {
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
	if checkStage(1) != "every frame" || checkStage(10) != "every 10th frame" {
		t.Error(checkStage(1), checkStage(10))
	}
}
