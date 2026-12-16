package engine

import (
	"context"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// These tests run the real ffmpeg on a few seconds of generated video. They
// are skipped when ffmpeg (with SVT-AV1, and libvmaf for the search) is not
// installed, unless FILECOMPARE_REQUIRE_FFMPEG=1, which Linux CI sets so
// that they can't be skipped silently there. `mise install` provides a
// suitable ffmpeg.

func realFFmpeg(t *testing.T, needVMAF bool) EncodeOptions {
	t.Helper()
	opts := DefaultEncodeOptions()
	opts.MinSizeBytes, opts.LeanBitsPerPixel = 0, 0 // the test videos are tiny
	if !needVMAF {
		opts.TargetVMAF = 0
	}
	if err := CheckTools(context.Background(), opts); err != nil {
		if os.Getenv("FILECOMPARE_REQUIRE_FFMPEG") == "1" {
			t.Fatalf("FILECOMPARE_REQUIRE_FFMPEG=1 but: %v", err)
		}
		t.Skipf("real ffmpeg not usable: %v", err)
	}
	return opts
}

// makeVideo writes a short MPEG-4 clip with audio, using encoders built into
// every ffmpeg.
func makeVideo(t *testing.T, path string, seconds string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "testsrc2=size=320x240:rate=24:duration="+seconds,
		"-f", "lavfi", "-i", "sine=frequency=440:duration="+seconds,
		"-c:v", "mpeg4", "-q:v", "3", "-c:a", "aac", "-shortest", path)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("making test video: %v\n%s", err, out)
	}
}

func checkAV1(t *testing.T, path string) *MediaInfo {
	t.Helper()
	info, err := Probe(context.Background(), "ffprobe", path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Codec != "av1" || info.Width != 320 || info.PixFmt != "yuv420p10le" {
		t.Errorf("output: %+v", info)
	}
	return info
}

func TestRealFFmpegFixedCRF(t *testing.T) {
	opts := realFFmpeg(t, false)
	opts.Preset, opts.CRF = 12, 35 // fastest
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideo(t, filepath.Join(o, "clip.mp4"), "3")
	plan, err := BuildEncodePlan(o, n, "", opts)
	if err != nil {
		t.Fatal(err)
	}
	progress := 0
	err = RunEncode(context.Background(), plan, EncodeRunOptions{OnEvent: func(e EncodeEvent) {
		if e.Kind == EncodeProgress {
			progress++
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	j := plan.Jobs[0]
	if j.Status != EncodeDone {
		t.Fatalf("%s: %s", j.Status, j.Note)
	}
	if progress == 0 {
		t.Error("no progress events")
	}
	checkAV1(t, filepath.Join(n, "clip.mkv"))
	out, err := exec.Command("ffprobe", "-v", "error", "-show_entries", "stream=codec_type", "-of", "csv=p=0", filepath.Join(n, "clip.mkv")).Output()
	if err != nil || !strings.Contains(string(out), "audio") {
		t.Errorf("audio not copied: %q %v", out, err)
	}
}

func TestRealFFmpegTargetQuality(t *testing.T) {
	opts := realFFmpeg(t, true)
	opts.Preset = 12
	opts.TargetVMAF = 90
	opts.AlwaysEncode = true
	opts.FixedSpeed = true // see TestRealFFmpegTargetQuality
	// Every 10th frame of a 3-second clip is 8 frames: too few to agree
	// with the search's every-frame score. Every 2nd is enough.
	opts.CheckEvery = 2
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideo(t, filepath.Join(o, "clip.mp4"), "3")
	plan, err := BuildEncodePlan(o, n, "", opts)
	if err != nil {
		t.Fatal(err)
	}
	steps := 0
	err = RunEncode(context.Background(), plan, EncodeRunOptions{OnEvent: func(e EncodeEvent) {
		if e.Kind == EncodeSearchStep {
			steps++
			t.Logf("CRF %d: VMAF %.2f, %.0f%%", e.CRF, e.VMAF, e.Percent)
		}
	}})
	if err != nil {
		t.Fatal(err)
	}
	j := plan.Jobs[0]
	if j.Status != EncodeDone {
		t.Fatalf("%s: %s", j.Status, j.Note)
	}
	if steps < 2 || j.VMAF < opts.TargetVMAF || j.CRF < opts.MinCRF || j.CRF > opts.MaxCRF {
		t.Errorf("steps %d, job %+v", steps, j)
	}
	t.Logf("chose CRF %d (VMAF %.2f)", j.CRF, j.VMAF)
	// The whole-file check ran with real libvmaf and agrees with the
	// search (the clip is short enough to be sampled whole).
	if j.CheckedEvery != opts.CheckEvery || j.CheckVMAF <= 0 || math.Abs(j.CheckVMAF-j.VMAF) > 2 {
		t.Errorf("check: every %d, VMAF %.2f / %.2f (search %.2f), note %q", j.CheckedEvery, j.CheckVMAF, j.CheckLowVMAF, j.VMAF, j.Note)
	}
	// The picture was measured in the same pass, beside real libvmaf.
	if tr := j.Traits; tr == nil || tr.SI <= 0 || tr.Frames < 4 {
		t.Errorf("traits %+v", j.Traits)
	}
	t.Logf("checked: VMAF %.2f, worst 5%% %.2f", j.CheckVMAF, j.CheckLowVMAF)
	checkAV1(t, filepath.Join(n, "clip.mkv"))
}

func TestRealFFmpegEstimate(t *testing.T) {
	opts := realFFmpeg(t, true)
	opts.Preset = 12
	opts.AlwaysEncode = true
	opts.FixedSpeed = true // see TestRealFFmpegTargetQuality
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideo(t, filepath.Join(o, "clip.mp4"), "2")
	plan, err := BuildEncodePlan(o, n, "", opts)
	if err != nil {
		t.Fatal(err)
	}
	est, err := EstimateEncode(context.Background(), plan, EstimateOptions{Clips: true})
	if err != nil {
		t.Fatal(err)
	}
	var out strings.Builder
	WriteEstimate(&out, est, nil)
	t.Log(out.String())
	// A 2 s clip is one scene, both dark and busy: one clip, as the
	// original and as the encode.
	if est.Files != 1 || est.Bytes <= 0 || est.Time <= 0 || len(est.Clips) != 2 {
		t.Errorf("%+v", est)
	}
	for _, c := range est.Clips {
		if _, err := os.Stat(c); err != nil {
			t.Error(err)
		}
	}
}

func TestRealFFmpegKeepsHDR10(t *testing.T) {
	opts := realFFmpeg(t, false)
	if out, _ := exec.Command("ffmpeg", "-hide_banner", "-encoders").Output(); !strings.Contains(string(out), "libx265") {
		t.Skip("no libx265 to make an HDR10 source")
	}
	opts.Preset, opts.CRF = 12, 35
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	src := filepath.Join(o, "hdr.mkv")
	if err := os.MkdirAll(o, 0o755); err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("ffmpeg", "-hide_banner", "-loglevel", "error", "-y",
		"-f", "lavfi", "-i", "testsrc2=size=320x240:rate=24:duration=2",
		"-c:v", "libx265", "-pix_fmt", "yuv420p10le",
		"-color_primaries", "bt2020", "-color_trc", "smpte2084", "-colorspace", "bt2020nc",
		"-x265-params", "log-level=error:hdr10=1:colorprim=bt2020:transfer=smpte2084:colormatrix=bt2020nc:master-display=G(13250,34500)B(7500,3000)R(34000,16000)WP(15635,16450)L(10000000,50):max-cll=1000,400",
		src)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("making HDR10 source: %v\n%s", err, out)
	}
	info, err := Probe(context.Background(), "ffprobe", src)
	if err != nil {
		t.Fatal(err)
	}
	if err := ProbeHDR10(context.Background(), "ffprobe", src, info); err != nil {
		t.Fatal(err)
	}
	if info.MasteringDisplay == "" || info.ContentLight != "1000,400" {
		t.Fatalf("source metadata not read: %+v", info)
	}
	plan, _ := BuildEncodePlan(o, n, "", opts)
	if err := RunEncode(context.Background(), plan, EncodeRunOptions{}); err != nil {
		t.Fatal(err)
	}
	if j := plan.Jobs[0]; j.Status != EncodeDone {
		t.Fatalf("%s: %s", j.Status, j.Note)
	}
	out, err := Probe(context.Background(), "ffprobe", filepath.Join(n, "hdr.mkv"))
	if err != nil {
		t.Fatal(err)
	}
	if err := ProbeHDR10(context.Background(), "ffprobe", filepath.Join(n, "hdr.mkv"), out); err != nil {
		t.Fatal(err)
	}
	if !out.HDR() || out.ColorPrimaries != "bt2020" || out.MasteringDisplay != info.MasteringDisplay || out.ContentLight != "1000,400" {
		t.Errorf("HDR10 not kept:\nsource %+v\noutput %+v", info, out)
	}
}

func TestRealFFmpegHasVMAFModels(t *testing.T) {
	opts := realFFmpeg(t, true)
	if err := CheckVMAF(context.Background(), opts.FFmpeg); err != nil {
		t.Fatal(err)
	}
}

// Real ffmpeg's progress for a VMAF pass reaches the end of the frames.
// The filter's setpts=N leaves out_time near 0, which once made the
// whole-file check sit at 0% until it finished.
func TestRealFFmpegVMAFProgress(t *testing.T) {
	opts := realFFmpeg(t, true)
	dir := t.TempDir()
	clip := filepath.Join(dir, "clip.mp4")
	makeVideo(t, clip, "3")
	info, err := Probe(context.Background(), opts.FFprobe, clip)
	if err != nil {
		t.Fatal(err)
	}
	var pcts []float64
	if _, err := scoreVMAF(context.Background(), vmafRun{o: opts, info: info, work: dir, log: "v.json",
		encoded: clip, ref: clip, refStream: info.VideoIndex, subsample: 10,
		report: func(pct float64) { pcts = append(pcts, pct) }}); err != nil {
		t.Fatal(err)
	}
	if len(pcts) == 0 || pcts[len(pcts)-1] < 99 {
		t.Errorf("progress %v never reached the end", pcts)
	}
}

// Every A/B variant's SVT-AV1 options are accepted by the pinned ffmpeg,
// and each encode of the clip is scored.
func TestRealFFmpegABTest(t *testing.T) {
	opts := realFFmpeg(t, true)
	opts.Preset = 12 // fastest
	base := t.TempDir()
	src := filepath.Join(base, "movie.mp4")
	makeVideo(t, src, "8")
	r, err := RunABTest(context.Background(), ABOptions{Source: src, Start: 2, Length: 4, OutDir: filepath.Join(base, "ab"), Variants: ABVariants, Base: opts})
	if err != nil {
		t.Fatal(err)
	}
	for _, res := range r.Results {
		if res.Err != nil {
			t.Errorf("%s: %v", res.Variant.Name, res.Err)
			continue
		}
		checkAV1(t, res.Path)
		if res.VMAF < 50 || res.Size == 0 {
			t.Errorf("%s: %+v", res.Variant.Name, res)
		}
	}
	if r.ClipLength < 3 || r.ClipLength > 5 {
		t.Errorf("clip length %g", r.ClipLength)
	}
}
