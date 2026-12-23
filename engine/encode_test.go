package engine

import (
	"context"
	"errors"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/philng/file-compare/internal/fakeff"
)

// fakeFFmpeg is the fake ffmpeg/ffprobe (see internal/fakeff), built once.
var fakeFFmpeg string

func TestMain(m *testing.M) {
	os.Exit(fakeff.MainWithBuild(m.Run, &fakeFFmpeg))
}

// fakeDefaults are the default options with VMAF target 95, which the
// fake encoder's VMAF curve and these tests' expected CRFs are built
// around (the shipped default target is lower).
func fakeDefaults() EncodeOptions {
	o := DefaultEncodeOptions()
	o.TargetVMAF = 95
	return o
}

// fakeOptions points the encoder at the fake and returns the log of the
// command lines it receives.
func fakeOptions(t *testing.T, o EncodeOptions) (EncodeOptions, func() [][]string) {
	t.Helper()
	exe := fakeFFmpeg
	log := filepath.Join(t.TempDir(), "ff.log")
	t.Setenv(fakeff.EnvEnable, "1")
	t.Setenv(fakeff.EnvLog, log)
	o.FFmpeg, o.FFprobe = exe, exe
	o.MinSizeBytes, o.LeanBitsPerPixel = 0, 0 // the test files are tiny
	// The fake's scores are laid out around the target itself, and most
	// tests count 4 samples; the search aim and the 2-sample default have
	// their own tests.
	if o.SearchAim == DefaultEncodeOptions().SearchAim {
		o.SearchAim = 0
	}
	// The start sample has its own tests.
	if o.StartSampleSeconds == DefaultEncodeOptions().StartSampleSeconds {
		o.StartSampleSeconds = 0
	}
	// They are laid out for 20 s samples too; the 10 s default has its
	// own test (TestSamplePlan).
	if o.SampleSeconds == DefaultEncodeOptions().SampleSeconds {
		o.SampleSeconds = 20
	}
	if o.Samples == DefaultEncodeOptions().Samples {
		o.Samples = 4
	}
	return o, func() [][]string {
		b, _ := os.ReadFile(log)
		var out [][]string
		for _, l := range strings.Split(strings.TrimSpace(string(b)), "\n") {
			// The run's version probe (machineInfo) is no part of the work.
			if l != "" && !strings.Contains(l, machineProbeInput) {
				out = append(out, strings.Split(l, "\x1f"))
			}
		}
		return out
	}
}

func argValue(args []string, flag string) string {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == flag {
			return args[i+1]
		}
	}
	return ""
}

func fullEncodes(cmds [][]string) [][]string {
	var out [][]string
	for _, c := range cmds {
		if argValue(c, "-c:v") == "libsvtav1" && argValue(c, "-map_chapters") != "" {
			out = append(out, c)
		}
	}
	return out
}

func fixedCRF(crf int) EncodeOptions {
	o := DefaultEncodeOptions()
	o.TargetVMAF, o.CRF = 0, crf
	return o
}

func TestPresets(t *testing.T) {
	c, err := EncodeOptionsFor(PresetSmall)
	if err != nil || c.Preset != 4 || c.FixedSpeed || c.TargetVMAF != 93 || c.FilmGrain != 8 || c.KeyframeSeconds != 10 ||
		c.MaxEncodeRatio != 4 || c.EncodeRatioPerGB != 2 || c.MinCRF != 10 || c.MaxCRF != 55 || !reflect.DeepEqual(c, DefaultEncodeOptions()) {
		t.Errorf("small = %+v, %v", c, err)
	}
	if d, err := EncodeOptionsFor(""); err != nil || !reflect.DeepEqual(d, c) {
		t.Errorf("default = %+v, %v", d, err)
	}
	st, err := EncodeOptionsFor(PresetStrict)
	if err != nil || st.Preset != 4 || st.TargetVMAF != 94 || st.MaxEncodeRatio != 6 || st.EncodeRatioPerGB != 2 || st.CloseEnoughVMAF <= 0 {
		t.Errorf("strict = %+v, %v", st, err)
	}
	if _, err := EncodeOptionsFor("tiny"); err == nil {
		t.Error("unknown preset accepted")
	}
	if _, err := EncodeOptionsFor("fast"); err == nil || !strings.Contains(err.Error(), "removed") {
		t.Errorf("fast: %v", err)
	}
}

func TestEncodeOptionsValidated(t *testing.T) {
	base := t.TempDir()
	o := filepath.Join(base, "o")
	makeFile(t, filepath.Join(o, "a.mkv"), 10)
	bad := []func(*EncodeOptions){
		func(e *EncodeOptions) { e.Preset = 14 },
		func(e *EncodeOptions) { e.CRF = 0 },
		func(e *EncodeOptions) { e.TargetVMAF = 101 },
		func(e *EncodeOptions) { e.MinCRF, e.MaxCRF = 40, 20 },
		func(e *EncodeOptions) { e.FilmGrain = 51 },
		func(e *EncodeOptions) { e.Samples = 0 },
	}
	for i, f := range bad {
		opts := DefaultEncodeOptions()
		f(&opts)
		if _, err := BuildEncodePlan(o, filepath.Join(base, "n"), "", opts); err == nil {
			t.Errorf("case %d accepted", i)
		}
	}
}

func TestEncodePlanSkipsWhatIsDone(t *testing.T) {
	base := t.TempDir()
	o, n, out := filepath.Join(base, "o"), filepath.Join(base, "n"), filepath.Join(base, "out")
	makeFile(t, filepath.Join(o, "todo.mp4"), 10)
	makeFile(t, filepath.Join(o, "sub", "Deep.avi"), 10)
	makeFile(t, filepath.Join(o, "encoded.mkv"), 10)
	makeFile(t, filepath.Join(n, "ENCODED.mkv"), 5) // name match ignores case and extension
	makeFile(t, filepath.Join(o, "moved.mkv"), 10)
	makeFile(t, filepath.Join(out, "moved.mkv"), 5) // compared and moved earlier
	makeFile(t, filepath.Join(o, "twin.mkv"), 10)
	makeFile(t, filepath.Join(o, "twin.mp4"), 10)
	makeFile(t, filepath.Join(o, "notes.txt"), 10)
	makeFile(t, filepath.Join(n, ".todo.mkv.filecompare-partial"), 3) // interrupted run

	plan, err := BuildEncodePlan(o, n, out, DefaultEncodeOptions())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]*EncodeJob{}
	for _, j := range plan.Jobs {
		got[j.Name()] = j
	}
	if len(plan.Jobs) != 5 {
		t.Fatalf("jobs: %d", len(plan.Jobs))
	}
	if j := got["todo.mp4"]; j.Status != EncodeQueued || j.Dest != filepath.Join(n, "todo.mkv") {
		t.Errorf("todo: %+v", j)
	}
	if j := got["sub/Deep.avi"]; j.Status != EncodeQueued || j.Dest != filepath.Join(n, "sub", "Deep.mkv") {
		t.Errorf("deep: %+v", j)
	}
	if j := got["encoded.mkv"]; j.Status != EncodeSkipped || !strings.Contains(j.Note, "New") {
		t.Errorf("encoded: %+v", j)
	}
	if j := got["moved.mkv"]; j.Status != EncodeSkipped || !strings.Contains(j.Note, "Output") {
		t.Errorf("moved: %+v", j)
	}
	if j := got["twin.mkv"]; j == nil || j.Status != EncodeSkipped || !strings.Contains(j.Note, "Ambiguous") {
		t.Errorf("twin: %+v", j)
	}
	if len(plan.Queued()) != 2 {
		t.Errorf("queued: %d", len(plan.Queued()))
	}
}

func TestEncodePlanFolderChecks(t *testing.T) {
	base := t.TempDir()
	o := filepath.Join(base, "o")
	makeFile(t, filepath.Join(o, "a.mkv"), 10)
	if _, err := BuildEncodePlan(filepath.Join(base, "missing"), filepath.Join(base, "n"), "", DefaultEncodeOptions()); err == nil {
		t.Error("missing Original accepted")
	}
	for _, n := range []string{o, filepath.Join(o, "av1"), base} {
		if _, err := BuildEncodePlan(o, n, "", DefaultEncodeOptions()); err == nil {
			t.Errorf("New %s accepted", n)
		}
	}
}

func TestFixedCRFEncode(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeFile(t, filepath.Join(o, "movie.mp4"), 1000)
	makeFile(t, filepath.Join(o, "show", "ep1.mkv"), 1000)
	opts, cmds := fakeOptions(t, fixedCRF(30))
	t.Setenv(fakeff.EnvSubCodec, "mov_text")
	plan, err := BuildEncodePlan(o, n, "", opts)
	if err != nil {
		t.Fatal(err)
	}
	var progress, finished int
	err = RunEncode(context.Background(), plan, EncodeRunOptions{OnEvent: func(e EncodeEvent) {
		switch e.Kind {
		case EncodeProgress:
			progress++
			if e.Percent < 0 || e.Percent > 100 || e.Speed != "2.5x" {
				t.Errorf("progress event %+v", e)
			}
		case EncodeJobFinished:
			finished++
		case EncodeSearchStep:
			t.Error("fixed CRF must not search")
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	if finished != 2 || progress == 0 {
		t.Errorf("finished %d, progress %d", finished, progress)
	}
	for _, j := range plan.Jobs {
		if j.Status != EncodeDone || j.CRF != 30 || j.OutputSize != 600 {
			t.Errorf("%s: %+v", j.Name(), j)
		}
		if info, err := os.Stat(j.Dest); err != nil || info.Size() != 600 {
			t.Errorf("%s not written", j.Dest)
		}
		if _, err := os.Stat(partialPath(j.Dest)); err == nil {
			t.Error("partial file left behind")
		}
	}
	full := fullEncodes(cmds())
	if len(full) != 2 {
		t.Fatalf("full encodes: %d", len(full))
	}
	a := strings.Join(full[0], " ")
	for _, want := range []string{
		"-c:v libsvtav1", "-preset 4", "-crf 30", "-pix_fmt yuv420p10le",
		"-g 240", // 23.976 fps × 10 s
		"-svtav1-params tune=0:enable-variance-boost=1:film-grain=8",
		"-map 0:v:1", // the main video, not the cover art
		"-map 0:a?", "-map 0:s?", "-c:a copy", "-c:s copy", "-c:s:0 srt", "-map_chapters 0",
		"-color_primaries bt709", "-f matroska",
	} {
		if !strings.Contains(a, want) {
			t.Errorf("missing %q in %s", want, a)
		}
	}
	if last := full[0][len(full[0])-1]; !strings.Contains(filepath.Base(last), "filecompare-partial") {
		t.Errorf("not written to a temp name: %s", last)
	}

	// A second run has nothing left to do.
	plan2, err := BuildEncodePlan(o, n, "", opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan2.Queued()) != 0 {
		t.Errorf("rerun would encode %d files again", len(plan2.Queued()))
	}
}

func TestHDRColourKept(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeFile(t, filepath.Join(o, "hdr.mkv"), 100)
	opts, cmds := fakeOptions(t, fixedCRF(28))
	t.Setenv(fakeff.EnvTransfer, "smpte2084")
	plan, _ := BuildEncodePlan(o, n, "", opts)
	if err := RunEncode(context.Background(), plan, EncodeRunOptions{}); err != nil {
		t.Fatal(err)
	}
	if !plan.Jobs[0].Info.HDR() {
		t.Error("HDR not detected")
	}
	if a := strings.Join(fullEncodes(cmds())[0], " "); !strings.Contains(a, "-color_trc smpte2084") {
		t.Errorf("transfer not kept: %s", a)
	}
}

func TestAlreadyAV1Skipped(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeFile(t, filepath.Join(o, "a.mkv"), 100)
	opts, _ := fakeOptions(t, fixedCRF(30))
	t.Setenv(fakeff.EnvCodec, "av1")
	plan, _ := BuildEncodePlan(o, n, "", opts)
	if err := RunEncode(context.Background(), plan, EncodeRunOptions{}); err != nil {
		t.Fatal(err)
	}
	if j := plan.Jobs[0]; j.Status != EncodeSkipped || !strings.Contains(j.Note, "AV1") {
		t.Errorf("%+v", j)
	}
}

func TestTargetQualitySearch(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeFile(t, filepath.Join(o, "a.mkv"), 100000)
	opts, cmds := fakeOptions(t, fakeDefaults())
	// Fake VMAF = 110 - 0.5 × CRF, so VMAF 95 is reached up to CRF 30.
	plan, _ := BuildEncodePlan(o, n, "", opts)
	var steps []EncodeEvent
	err := RunEncode(context.Background(), plan, EncodeRunOptions{OnEvent: func(e EncodeEvent) {
		if e.Kind == EncodeSearchStep {
			steps = append(steps, e)
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	j := plan.Jobs[0]
	if j.Status != EncodeDone || j.CRF != 30 || j.VMAF != 95 {
		t.Fatalf("%+v", j)
	}
	if len(steps) == 0 || len(steps) > 7 {
		t.Errorf("search took %d steps", len(steps))
	}
	if steps[0].CRF != 37 {
		t.Errorf("a 1080p search should start at CRF 37, started at %d", steps[0].CRF)
	}
	if p := j.PredictedPercent; p < 59 || p > 61 {
		t.Errorf("predicted %v%%", p)
	}
	samples := 0
	for _, c := range cmds() {
		if argValue(c, "-c:v") == "copy" {
			samples++
			// The fake runs 10 minutes: 12% of it is 72 s, so 4 × 18 s.
			if argValue(c, "-t") != "18.000" {
				t.Errorf("sample length: %v", c)
			}
		}
	}
	if samples != 4 {
		t.Errorf("samples: %d", samples)
	}

	// A harder target needs a lower CRF.
	t.Setenv(fakeff.EnvVMAFSlope, "1") // VMAF = 110 - CRF
	o2, n2 := filepath.Join(base, "o2"), filepath.Join(base, "n2")
	makeFile(t, filepath.Join(o2, "b.mkv"), 100000)
	opts.TargetVMAF = 93
	opts.AlwaysEncode = true
	plan, _ = BuildEncodePlan(o2, n2, "", opts)
	if err := RunEncode(context.Background(), plan, EncodeRunOptions{}); err != nil {
		t.Fatal(err)
	}
	if j := plan.Jobs[0]; j.Status != EncodeDone || j.CRF != 17 {
		t.Errorf("%+v", j)
	}
}

func TestTargetUnreachableOrNotWorthIt(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeFile(t, filepath.Join(o, "a.mkv"), 100000)
	opts, cmds := fakeOptions(t, fakeDefaults())
	t.Setenv(fakeff.EnvVMAFBase, "80") // never reaches 95
	opts.AlwaysEncode = true           // not stopped early as a loss
	plan, _ := BuildEncodePlan(o, n, "", opts)
	if err := RunEncode(context.Background(), plan, EncodeRunOptions{}); err != nil {
		t.Fatal(err)
	}
	if j := plan.Jobs[0]; j.Status != EncodeSkipped || !strings.Contains(j.Note, "not reached") {
		t.Errorf("%+v", j)
	}
	opts.AlwaysEncode = false
	if len(fullEncodes(cmds())) != 0 {
		t.Error("encoded although the target was unreachable")
	}

	// Reachable only at a low CRF, where the file would barely shrink.
	_ = os.Remove(filepath.Join(n, CacheFile)) // the cache would remember the first answer
	t.Setenv(fakeff.EnvVMAFBase, "100")        // VMAF 95 at CRF 10: size 100%
	plan, _ = BuildEncodePlan(o, n, "", opts)
	if err := RunEncode(context.Background(), plan, EncodeRunOptions{}); err != nil {
		t.Fatal(err)
	}
	if j := plan.Jobs[0]; j.Status != EncodeSkipped || !strings.Contains(j.Note, "Not worth encoding") {
		t.Errorf("%+v", j)
	}
	if _, err := os.Stat(filepath.Join(n, "a.mkv")); err == nil {
		t.Error("file written although skipped")
	}
}

func TestEncodeFailureReported(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeFile(t, filepath.Join(o, "a.mkv"), 100)
	makeFile(t, filepath.Join(o, "b.mkv"), 100)
	opts, _ := fakeOptions(t, fixedCRF(30))
	t.Setenv(fakeff.EnvFail, "1")
	plan, _ := BuildEncodePlan(o, n, "", opts)
	if err := RunEncode(context.Background(), plan, EncodeRunOptions{}); err != nil {
		t.Fatal(err)
	}
	for _, j := range plan.Jobs {
		if j.Status != EncodeFailed || !strings.Contains(j.Note, "fake encoder failure") {
			t.Errorf("%+v", j)
		}
		if _, err := os.Stat(partialPath(j.Dest)); err == nil {
			t.Error("partial file left behind")
		}
	}
	if s := SummarizeEncode(plan); s.Failed != 2 {
		t.Errorf("summary %+v", s)
	}
}

func TestEncodeCancel(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeFile(t, filepath.Join(o, "a.mkv"), 100)
	makeFile(t, filepath.Join(o, "b.mkv"), 100)
	opts, _ := fakeOptions(t, fixedCRF(30))
	t.Setenv(fakeff.EnvSlowMS, "2000")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	plan, _ := BuildEncodePlan(o, n, "", opts)
	err := RunEncode(ctx, plan, EncodeRunOptions{OnEvent: func(e EncodeEvent) {
		if e.Kind == EncodeJobStarted {
			cancel()
		}
	}})
	if err == nil {
		t.Fatal("no error after cancel")
	}
	for _, j := range plan.Jobs {
		if j.Status != EncodeCancelled {
			t.Errorf("%s: %s", j.Name(), j.Status)
		}
	}
	entries, _ := os.ReadDir(n)
	for _, e := range entries {
		if e.Name() == TelemetryFile { // the run's telemetry is kept
			continue
		}
		t.Errorf("left in New: %s", e.Name())
	}
}

func TestMissingToolsReported(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeFile(t, filepath.Join(o, "a.mkv"), 100)

	opts, _ := fakeOptions(t, fakeDefaults())
	t.Setenv(fakeff.EnvNoVMAF, "1")
	plan, _ := BuildEncodePlan(o, n, "", opts)
	if err := RunEncode(context.Background(), plan, EncodeRunOptions{}); err == nil || !strings.Contains(err.Error(), "libvmaf") {
		t.Errorf("err = %v", err)
	}
	// Fixed CRF does not need VMAF.
	plan, _ = BuildEncodePlan(o, n, "", func() EncodeOptions { f := opts; f.TargetVMAF = 0; return f }())
	if err := RunEncode(context.Background(), plan, EncodeRunOptions{}); err != nil {
		t.Errorf("fixed CRF: %v", err)
	}

	t.Setenv(fakeff.EnvNoSVT, "1")
	plan, _ = BuildEncodePlan(o, filepath.Join(base, "n2"), "", opts)
	if err := RunEncode(context.Background(), plan, EncodeRunOptions{}); err == nil || !strings.Contains(err.Error(), "libsvtav1") {
		t.Errorf("err = %v", err)
	}

	opts.FFmpeg = filepath.Join(base, "no-such-ffmpeg")
	plan, _ = BuildEncodePlan(o, filepath.Join(base, "n3"), "", opts)
	if err := RunEncode(context.Background(), plan, EncodeRunOptions{}); !errors.Is(err, ErrTools) || !strings.Contains(err.Error(), "ffmpeg not found") {
		t.Errorf("err = %v", err)
	}
}

func TestDryRunEncodesNothing(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeFile(t, filepath.Join(o, "a.mkv"), 100)
	opts, cmds := fakeOptions(t, fakeDefaults())
	plan, _ := BuildEncodePlan(o, n, "", opts)
	if err := RunEncode(context.Background(), plan, EncodeRunOptions{DryRun: true}); err != nil {
		t.Fatal(err)
	}
	if len(cmds()) != 0 || plan.Jobs[0].Status != EncodeQueued {
		t.Error("dry run ran ffmpeg")
	}
}

func TestParseProbe(t *testing.T) {
	info, err := parseProbe([]byte(`{"streams":[
		{"codec_type":"audio","codec_name":"aac"},
		{"codec_type":"video","codec_name":"hevc","width":3840,"height":2160,"avg_frame_rate":"0/0","r_frame_rate":"25/1",
		 "color_transfer":"arib-std-b67","color_primaries":"bt2020","color_space":"unknown","duration":"12.5"}],
		"format":{}}`))
	if err != nil {
		t.Fatal(err)
	}
	if info.Codec != "hevc" || info.VideoIndex != 0 || info.FrameRate != 25 || !info.HDR() || info.ColorSpace != "" || info.Duration != 12.5 {
		t.Errorf("%+v", info)
	}
	if _, err := parseProbe([]byte(`{"streams":[{"codec_type":"audio"}]}`)); err == nil {
		t.Error("no video accepted")
	}
	if g := videoArgs(DefaultEncodeOptions(), info, 30, 0); argValue(g, "-g") != "250" || argValue(g, "-svtav1-params") != "tune=0:enable-variance-boost=1" {
		t.Errorf("args %v", g)
	}
}

func TestEncodeCancelledBeforeStart(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeFile(t, filepath.Join(o, "a.mkv"), 100)
	opts, _ := fakeOptions(t, fixedCRF(30))
	plan, _ := BuildEncodePlan(o, n, "", opts)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := RunEncode(ctx, plan, EncodeRunOptions{}); err != context.Canceled {
		t.Errorf("err = %v", err)
	}
	if plan.Jobs[0].Status != EncodeCancelled {
		t.Errorf("%+v", plan.Jobs[0])
	}
}

func TestCheckToolsErrorsMatchErrTools(t *testing.T) {
	base := t.TempDir()
	opts, _ := fakeOptions(t, fakeDefaults())
	missing := opts
	missing.FFprobe = filepath.Join(base, "no-such-ffprobe")
	err := CheckTools(context.Background(), missing)
	if !errors.Is(err, ErrTools) || !strings.Contains(err.Error(), "ffprobe not found") {
		t.Errorf("missing ffprobe: %v", err)
	}
	t.Setenv(fakeff.EnvNoVMAF, "1")
	err = CheckTools(context.Background(), opts)
	if !errors.Is(err, ErrTools) || !strings.Contains(err.Error(), opts.FFmpeg) || !strings.Contains(err.Error(), "--crf") {
		t.Errorf("no VMAF: %v", err)
	}
	if err := CheckTools(context.Background(), func() EncodeOptions { o := opts; o.TargetVMAF = 0; return o }()); err != nil {
		t.Errorf("fixed CRF needs no VMAF: %v", err)
	}
}

func TestEncodeLogRecordsFFmpeg(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeFile(t, filepath.Join(o, "a.mkv"), 100)
	opts, _ := fakeOptions(t, fakeDefaults())
	plan, err := BuildEncodePlan(o, n, "", opts)
	if err != nil {
		t.Fatal(err)
	}
	log, err := OpenEncodeLog(plan, base, time.Now(), "test")
	if err != nil {
		t.Fatal(err)
	}
	runErr := RunEncode(context.Background(), plan, EncodeRunOptions{Log: log})
	if err := CloseEncodeLog(log, plan, runErr); err != nil {
		t.Fatal(err)
	}
	b, err := os.ReadFile(log.Path())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(b), `"tools"`) || !strings.Contains(string(b), "ffmpeg version fakeff") {
		t.Errorf("log does not record the ffmpeg used:\n%s", b)
	}
}

func TestCheckVMAF(t *testing.T) {
	opts, _ := fakeOptions(t, fakeDefaults())
	if err := CheckVMAF(context.Background(), opts.FFmpeg); err != nil {
		t.Errorf("fake with VMAF: %v", err)
	}
	t.Setenv(fakeff.EnvNoVMAF, "1")
	if err := CheckVMAF(context.Background(), opts.FFmpeg); !errors.Is(err, ErrTools) || !strings.Contains(err.Error(), "vmaf_v0.6.1") {
		t.Errorf("fake without VMAF: %v", err)
	}
}

// Samples are capped at MaxSampleShare of the running time: shorter
// first, down to MinSampleSeconds, then fewer, never under 2.
func TestSamplePlan(t *testing.T) {
	o := DefaultEncodeOptions()
	o.ShortClipSeconds = 0 // short clips have their own tests
	if o.SampleSeconds != 10 || o.Samples != 2 {
		t.Fatalf("default samples %d × %g s", o.Samples, o.SampleSeconds)
	}
	// By default every file from 40 s up to 16 minutes gets 2 × 10 s.
	for _, dur := range []float64{40, 65, 300, 960} {
		if n, secs := o.samplePlan(&MediaInfo{Duration: dur}); n != 2 || secs != 10 || wholeFileSample(o, &MediaInfo{Duration: dur}) {
			t.Errorf("default, %g s: %d × %g s", dur, n, secs)
		}
	}
	// Longer files get one per 8 minutes, up to 6.
	for _, tc := range []struct {
		dur float64
		n   int
	}{{961, 3}, {1440, 3}, {1777, 4}, {2219, 5}, {2400, 5}, {2401, 6}, {7200, 6}} {
		if n, secs := o.samplePlan(&MediaInfo{Duration: tc.dur}); n != tc.n || secs != 10 {
			t.Errorf("%g s: %d × %g s, want %d", tc.dur, n, secs, tc.n)
		}
	}
	more := o
	more.Samples = 8 // more asked for than the scaling gives: kept
	if n, _ := more.samplePlan(&MediaInfo{Duration: 7200}); n != 8 {
		t.Errorf("8 asked for: %d", n)
	}
	o.SampleEveryMinutes = 0
	if n, _ := o.samplePlan(&MediaInfo{Duration: 3600}); n != 2 {
		t.Errorf("scaling off: %d", n)
	}
	o.SampleSeconds = 20 // 2 × 20 s, 12%, whole below 40 s
	for _, tc := range []struct {
		dur  float64
		n    int
		secs float64
	}{
		{3600, 2, 20}, // a long file keeps the settings
		{334, 2, 20},  // 12% is just over 40 s
		{300, 2, 18},  // 36 s
		{200, 2, 12},  // 24 s
		{170, 2, 10.2},
		{150, 2, 10}, // 18 s: two at the 10 s minimum
		{65, 2, 10},  // a one-minute clip: 2 × 10 s, not the whole file
		{41, 2, 10},  // the samples still cover under half
		{39, 2, 20},  // they'd cover half: sampled whole (keeps the settings)
	} {
		info := &MediaInfo{Duration: tc.dur}
		n, secs := o.samplePlan(info)
		if n != tc.n || math.Abs(secs-tc.secs) > 1e-9 {
			t.Errorf("%g s: %d × %g s, want %d × %g s", tc.dur, n, secs, tc.n, tc.secs)
		}
		if whole := wholeFileSample(o, info); whole != (tc.dur < 40) {
			t.Errorf("%g s: whole %v", tc.dur, whole)
		}
	}
	// With more samples, they get shorter first, then fewer.
	o.Samples = 4
	for _, tc := range []struct {
		dur  float64
		n    int
		secs float64
	}{{600, 4, 18}, {400, 4, 12}, {300, 3, 12}, {200, 2, 12}} {
		if n, secs := o.samplePlan(&MediaInfo{Duration: tc.dur}); n != tc.n || math.Abs(secs-tc.secs) > 1e-9 {
			t.Errorf("4 samples, %g s: %d × %g s, want %d × %g s", tc.dur, n, secs, tc.n, tc.secs)
		}
	}
	// Without the cap, 4 × 20 s cover half of anything under 160 s.
	o.MaxSampleShare = 0
	if !wholeFileSample(o, &MediaInfo{Duration: 150}) || wholeFileSample(o, &MediaInfo{Duration: 170}) {
		t.Error("uncapped: whole below 160 s")
	}
	if n, secs := o.samplePlan(&MediaInfo{Duration: 300}); n != 4 || secs != 20 {
		t.Errorf("no cap: %d × %g", n, secs)
	}
	o.MaxSampleShare = 1.5
	if o.validate() == nil {
		t.Error("a share over 1 is accepted")
	}
}

// With ShortClipSeconds off, a one-minute clip is searched on two 10-second
// samples: each CRF tried costs a third of a whole encode, not all of it.
func TestShortClipSearchedOnSamples(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "clip.mkv"), 110, 100000)
	t.Setenv(fakeff.EnvDuration, "65")
	opts, cmds := fakeOptions(t, fakeDefaults())
	opts.ShortClipSeconds = 0
	opts.AlwaysEncode = true
	plan, err := BuildEncodePlan(o, n, "", opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := RunEncode(context.Background(), plan, EncodeRunOptions{}); err != nil {
		t.Fatal(err)
	}
	var cuts []string
	for _, c := range cmds() {
		if argValue(c, "-c:v") == "copy" && strings.Contains(strings.Join(c, " "), "sample") {
			cuts = append(cuts, argValue(c, "-t"))
		}
	}
	if len(cuts) != 2 || cuts[0] != "10.000" || cuts[1] != "10.000" {
		t.Errorf("sample cuts %q, want two of 10 s", cuts)
	}
	if j := plan.Jobs[0]; j.Status != EncodeDone {
		t.Errorf("%s: %s", j.Status, j.Note)
	}
}

// Easy video can go past the old cap of 45: the default range is 10–55,
// and the search still finds the answer in a few tries across it.
func TestSearchReachesAboveOldCap(t *testing.T) {
	for _, tc := range []struct {
		base float64
		want int
	}{{120, 50}, {130, 55}} { // 95 = base − 0.5 × CRF; 130 would pass at 70, capped at 55
		base := t.TempDir()
		o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
		makeVideoFile(t, filepath.Join(o, "easy.mkv"), tc.base, 100000)
		opts, _ := fakeOptions(t, fakeDefaults())
		opts.AlwaysEncode = true
		plan, err := BuildEncodePlan(o, n, "", opts)
		if err != nil {
			t.Fatal(err)
		}
		if err := RunEncode(context.Background(), plan, EncodeRunOptions{}); err != nil {
			t.Fatal(err)
		}
		if j := plan.Jobs[0]; j.CRF != tc.want || j.NewTries > 5 {
			t.Errorf("base %g: CRF %d in %d tries, want %d", tc.base, j.CRF, j.NewTries, tc.want)
		}
	}
}

// Any try reaching the target (93 by default) passes, but the
// search's guesses aim SearchAim above it (93.3), the upper part of the
// close-enough range 93–93.5.
func TestSearchAim(t *testing.T) {
	d := DefaultEncodeOptions()
	if d.TargetVMAF != 93 || d.SearchAim != 0.3 || d.Samples != 2 || d.CheckEvery != 11 || d.CloseEnoughVMAF != 0.5 || d.TargetVMAF-d.LowVMAFMargin != 88 {
		t.Errorf("defaults: target %g, aim %g, %d samples, check every %d, close enough %g", d.TargetVMAF, d.SearchAim, d.Samples, d.CheckEvery, d.CloseEnoughVMAF)
	}
	if m := d.Mode(); !strings.Contains(m, "target VMAF 93,") || !strings.Contains(m, "search aiming for VMAF 93.3") {
		t.Errorf("mode %q", m)
	}
	// VMAF falls 0.5 per CRF from 94.5 at CRF 20: 93 is reached up to
	// CRF 23, 93.3 at CRF 22.4.
	line := func(crf int) sampleResult {
		v := 94.5 - 0.5*float64(crf-20)
		return sampleResult{vmaf: v, low: v - 2}
	}
	s := &searcher{o: d, tried: map[int]sampleResult{20: line(20), 26: line(26)}}
	if crf, _ := s.guess(21, 25, 0, false); crf != 22 {
		t.Errorf("interpolated guess with the aim: CRF %d, want 22 (VMAF 93.5)", crf)
	}
	s.o.SearchAim = 0
	if crf, _ := s.guess(21, 25, 0, false); crf != 23 {
		t.Errorf("interpolated guess without the aim: CRF %d, want 23 (VMAF 93)", crf)
	}
	// All failed: the guess aims past the aim, for a pass.
	s.o.SearchAim = d.SearchAim
	s.tried = map[int]sampleResult{26: line(26)}
	if !s.passes(line(23)) || s.passes(line(24)) {
		t.Error("anything from 93 passes")
	}
	// A pass just over the target is still a pass, and close enough.
	if r := (sampleResult{vmaf: 93.01, low: 89}); !s.passes(r) || s.slack(r) > d.CloseEnoughVMAF {
		t.Errorf("93.01 passes: %v, slack %g", s.passes(r), s.slack(r))
	}

	run := func(aim float64) *EncodeJob {
		base := t.TempDir()
		o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
		makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 100000) // VMAF 95 (the target) at CRF 30
		opts, _ := fakeOptions(t, fakeDefaults())
		opts.AlwaysEncode, opts.SearchAim = true, aim
		plan, err := BuildEncodePlan(o, n, "", opts)
		if err != nil {
			t.Fatal(err)
		}
		if err := RunEncode(context.Background(), plan, EncodeRunOptions{}); err != nil {
			t.Fatal(err)
		}
		return plan.Jobs[0]
	}
	if j := run(0); j.CRF != 30 || j.Status != EncodeDone {
		t.Errorf("no aim: CRF %d %s, want 30", j.CRF, j.Status)
	}
	if j := run(0.3); j.VMAF < 95 || j.Status != EncodeDone {
		t.Errorf("aim 0.3: CRF %d, VMAF %.2f %s", j.CRF, j.VMAF, j.Status)
	}
}

// A long file is searched on more samples, spread evenly through it.
func TestLongFileGetsMoreSamples(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 100000)
	opts, cmds := fakeOptions(t, fakeDefaults())
	opts.SampleSeconds = 10
	t.Setenv(fakeff.EnvDuration, "1800") // 30 minutes: 4 samples
	j := runFake(t, o, n, opts).Jobs[0]
	if j.Status != EncodeDone {
		t.Fatalf("%s: %s", j.Status, j.Note)
	}
	var at []string
	for _, c := range cmds() {
		if strings.HasPrefix(filepath.Base(c[len(c)-1]), "sample") && argValue(c, "-c:v") == "copy" {
			at = append(at, argValue(c, "-ss"))
		}
	}
	want := []string{"355.000", "715.000", "1075.000", "1435.000"} // centred on 1/5 … 4/5
	if !slices.Equal(at, want) {
		t.Errorf("samples at %v, want %v", at, want)
	}
}

// Every AV1 encode, sample or whole file, passes each decoded frame
// through with its timestamp, so a variable-frame-rate source keeps all
// its frames and the encode lines up with the original.
func TestEncodesKeepEveryFrame(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 100000)
	opts, cmds := fakeOptions(t, fakeDefaults())
	opts.AlwaysEncode = true
	if j := runFake(t, o, n, opts).Jobs[0]; j.Status != EncodeDone {
		t.Fatalf("%s %s", j.Status, j.Note)
	}
	encodes := 0
	for _, c := range cmds() {
		if argValue(c, "-c:v") != "libsvtav1" {
			continue
		}
		encodes++
		if argValue(c, "-fps_mode") != "passthrough" {
			t.Errorf("encode without -fps_mode passthrough: %v", c)
		}
		if i, j := slices.Index(c, "-fps_mode"), slices.Index(c, "-i"); i < j {
			t.Errorf("-fps_mode before the input, where it does nothing: %v", c)
		}
	}
	if encodes < 2 {
		t.Errorf("%d encodes", encodes)
	}
}
