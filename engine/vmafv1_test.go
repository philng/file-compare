package engine

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/philng/file-compare/internal/fakeff"
)

func TestVMAFV1Model(t *testing.T) {
	for _, c := range []struct {
		name string
		info *MediaInfo
		want string
	}{
		{"no info", nil, ""},
		{"1080p film", &MediaInfo{Width: 1920, Height: 1080, FrameRate: 23.976}, "vmaf_v1.0.16_3d0h"},
		{"SD, upscaled to 1080p", &MediaInfo{Width: 720, Height: 480, FrameRate: 29.97}, "vmaf_v1.0.16_3d0h"},
		{"1080p60", &MediaInfo{Width: 1920, Height: 1080, FrameRate: 59.94}, "vmaf_v1.0.16_hfr_3d0h"},
		{"4K", &MediaInfo{Width: 3840, Height: 2160, FrameRate: 24}, "vmaf_v1.0.16_1d5h_2160"},
		{"portrait 4K", &MediaInfo{Width: 2160, Height: 3840, FrameRate: 24}, "vmaf_v1.0.16_1d5h_2160"},
		{"portrait 1440p", &MediaInfo{Width: 1440, Height: 2560, FrameRate: 24}, "vmaf_v1.0.16_3d0h"},
		{"4K at 50 fps", &MediaInfo{Width: 3840, Height: 2160, FrameRate: 50}, "vmaf_v1.0.16_hfr_1d5h_2160"},
		{"HDR", &MediaInfo{Width: 3840, Height: 2160, FrameRate: 24, ColorTransfer: "smpte2084"}, ""},
	} {
		if got := vmafV1Model(c.info); got != c.want {
			t.Errorf("%s: %q, want %q", c.name, got, c.want)
		}
	}
}

// encodeForV1 encodes one file with the fake ffmpeg and returns its job,
// its quality checks and New.
func encodeForV1(t *testing.T, v1 bool) (*EncodeJob, [][]string, [][]string, string) {
	t.Helper()
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 100000)
	opts, cmds := fakeOptions(t, fakeDefaults())
	opts.CheckV1 = v1
	plan := runFake(t, o, n, opts)
	j := plan.Jobs[0]
	if j.Status != EncodeDone || j.CheckedEvery != 11 {
		t.Fatalf("%s %s, checked every %d", j.Status, j.Note, j.CheckedEvery)
	}
	_, csvPath, err := WriteEncodeReports(plan, n, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(csvPath)
	if !strings.Contains(string(b), "check_vmaf_v1,check_vmaf_v1_worst_5_percent") {
		t.Errorf("CSV:\n%s", b)
	}
	return j, checkCmds(cmds()), vmafCmds(cmds()), n
}

// The quality check scores the same frames with VMAF v1 in the same pass,
// and nothing is decided on it: the fake v1 score is always 1 lower.
func TestQualityCheckRecordsV1(t *testing.T) {
	j, checks, all, n := encodeForV1(t, true)
	if len(checks) != 1 {
		t.Fatalf("%d checks", len(checks))
	}
	f := argValue(checks[0], "-lavfi")
	if !strings.Contains(f, `:model=version=vmaf_v0.6.1\\:name=vmaf|version=vmaf_v1.0.16_3d0h\\:name=vmaf_v1`) || !strings.Contains(f, "n_subsample=11") {
		t.Errorf("filter %s", f)
	}
	for _, c := range all {
		if f := argValue(c, "-lavfi"); !strings.Contains(f, "log_path=check.json") && strings.Contains(f, "vmaf_v1") {
			t.Errorf("the search scores v1: %s", f)
		}
	}
	if j.CheckV1Model != "vmaf_v1.0.16_3d0h" || !near(j.CheckV1VMAF, j.CheckVMAF-1) || !near(j.CheckV1LowVMAF, j.CheckLowVMAF-1) {
		t.Errorf("v1 %q %.2f / %.2f beside %.2f / %.2f", j.CheckV1Model, j.CheckV1VMAF, j.CheckV1LowVMAF, j.CheckVMAF, j.CheckLowVMAF)
	}
	recs, err := ReadTelemetry(n)
	if err != nil {
		t.Fatal(err)
	}
	v1 := AnalyzeTelemetry(recs).V1
	if len(v1) != 1 || v1[0].CheckV1VMAF != j.CheckV1VMAF || v1[0].CheckV1LowVMAF != j.CheckV1LowVMAF || v1[0].TargetVMAF != fakeDefaults().TargetVMAF {
		t.Errorf("telemetry %+v", v1)
	}
}

// An ffmpeg without the v1 models still checks the file, with the same
// scores and no complaint.
func TestQualityCheckWithoutV1Models(t *testing.T) {
	with, _, _, _ := encodeForV1(t, true)
	t.Setenv(fakeff.EnvNoVMAFV1, "1")
	j, checks, _, _ := encodeForV1(t, true)
	if len(checks) != 2 || strings.Contains(argValue(checks[1], "-lavfi"), "vmaf_v1") {
		t.Errorf("checks %v", checks)
	}
	if j.CheckV1Model != "" || j.CheckV1VMAF != 0 || j.CheckVMAF != with.CheckVMAF || j.CheckLowVMAF != with.CheckLowVMAF || j.CRF != with.CRF {
		t.Errorf("v1 %q, check %.2f / %.2f, CRF %d", j.CheckV1Model, j.CheckVMAF, j.CheckLowVMAF, j.CRF)
	}
	if strings.Contains(j.Note, "Quality check") || j.Spread == nil {
		t.Errorf("note %q, spread %v", j.Note, j.Spread)
	}
}

// v1 is off by default: the check scores only the target's VMAF, once.
func TestQualityCheckLeavesV1OutByDefault(t *testing.T) {
	if DefaultEncodeOptions().CheckV1 {
		t.Fatal("v1 is on by default")
	}
	with, _, _, _ := encodeForV1(t, true)
	j, checks, _, _ := encodeForV1(t, false)
	if len(checks) != 1 || strings.Contains(argValue(checks[0], "-lavfi"), "vmaf_v1") {
		t.Errorf("checks %v", checks)
	}
	if j.CheckV1Model != "" || j.CheckV1VMAF != 0 || j.CheckVMAF != with.CheckVMAF || j.CRF != with.CRF {
		t.Errorf("v1 %q %.2f, check %.2f, CRF %d", j.CheckV1Model, j.CheckV1VMAF, j.CheckVMAF, j.CRF)
	}
}

func TestV1Matches(t *testing.T) {
	file := func(model string, target, v0, v1 float64) FileTelemetry {
		return FileTelemetry{CheckV1Model: model, TargetVMAF: target, CheckVMAF: v0, CheckV1VMAF: v1, CheckV1LowVMAF: v1 - 2}
	}
	const hd, uhd = "vmaf_v1.0.16_3d0h", "vmaf_v1.0.16_1d5h_2160"
	ms := V1Matches([]FileTelemetry{
		file(uhd, 95, 95.2, 90),
		file(hd, 93, 93.2, 92), file(hd, 93, 92.9, 90), file(hd, 93, 93.8, 94),
		file(hd, 93, 97, 99),       // far above the target: says nothing about it
		file("", 93, 93, 0),        // not scored with v1
		file(hd, 0, 93, 92),        // target unknown (run still going)
		file(hd, 94, 90, 88),       // another target, and no file near it
		file("other", 93, 93, 100), // another model
	})
	if len(ms) != 4 {
		t.Fatalf("%+v", ms)
	}
	m := ms[0]
	if m.Model != hd || m.Target != 93 || m.Files != 4 || m.Near != 3 || quantile(m.Scores, 0.5) != 92 || quantile(m.LowScores, 0.5) != 90 {
		t.Errorf("%+v", m)
	}
}

func TestDashboardShowsV1(t *testing.T) {
	when := time.Date(2026, 12, 25, 10, 0, 0, 0, time.UTC)
	recs := versionRecs(when)
	if page := DashboardPage(recs, "New", when); !strings.Contains(page, "What is the target worth on VMAF v1?") || !strings.Contains(page, "an ffmpeg with the VMAF v1 models") {
		t.Error("no empty note without v1 scores")
	}
	for i := range recs {
		if f := recs[i].File; f != nil {
			f.CheckV1Model, f.CheckV1VMAF, f.CheckV1LowVMAF = "vmaf_v1.0.16_3d0h", f.CheckVMAF-1.5, f.CheckVMAF-4
		}
	}
	// Within 1 of 93: 92, 94 and 93.5, so 90.5, 92.5 and 92 on v1; not 95.
	page := DashboardPage(recs, "New", when)
	want := "<td>vmaf_v1.0.16_3d0h</td><td class='n'>93</td><td class='n'>4</td><td class='n'>3</td><td class='n'>92.0</td><td class='n'>90.5 to 92.5</td><td class='n'>90.5 to 92.5</td><td class='n'>89.5</td>"
	if !strings.Contains(page, want) {
		t.Errorf("no row %s", want)
	}
}

// The pinned ffmpeg has every v1 model the check can ask for, and scoring
// with one leaves the current VMAF's scores exactly as they are alone.
func TestRealFFmpegV1Models(t *testing.T) {
	opts := realFFmpeg(t, true)
	if os.Getenv("FILECOMPARE_REQUIRE_FFMPEG") != "1" {
		t.Skip("needs the pinned ffmpeg (FILECOMPARE_REQUIRE_FFMPEG=1)")
	}
	dir := t.TempDir()
	ref, enc := filepath.Join(dir, "ref.mkv"), filepath.Join(dir, "enc.mkv")
	makeVideo(t, ref, "1")
	if out, err := exec.Command("ffmpeg", "-v", "error", "-i", ref, "-an", "-c:v", "mpeg4", "-q:v", "20", enc).CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	for _, info := range []*MediaInfo{
		{Width: 1920, Height: 1080, FrameRate: 24}, {Width: 1920, Height: 1080, FrameRate: 60},
		{Width: 3840, Height: 2160, FrameRate: 24}, {Width: 3840, Height: 2160, FrameRate: 60},
	} {
		model := vmafV1Model(info)
		run := vmafRun{o: opts, info: info, work: dir, log: "check.json", encoded: enc, ref: ref, subsample: 3}
		alone, err := scoreVMAF(context.Background(), run)
		if err != nil {
			t.Fatal(err)
		}
		var v1 []float64
		run.v1Model, run.v1 = model, &v1
		both, err := scoreVMAF(context.Background(), run)
		if err != nil {
			t.Fatalf("%s: %v", model, err)
		}
		if len(v1) != len(both) || len(both) != len(alone) || mean(v1) <= 0 {
			t.Errorf("%s: %d v1 scores (mean %.2f), %d and %d current ones", model, len(v1), mean(v1), len(both), len(alone))
			continue
		}
		for i := range both {
			if both[i] != alone[i] {
				t.Errorf("%s: frame score %d is %v beside v1, %v alone", model, i, both[i], alone[i])
			}
		}
	}
}
