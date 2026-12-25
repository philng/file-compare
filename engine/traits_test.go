package engine

import (
	"context"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestBitDepth(t *testing.T) {
	for in, want := range map[string]int{"yuv420p": 8, "yuv420p10le": 10, "yuv422p12be": 12, "nv12": 8, "p010le": 8, "gray16le": 8, "": 0} {
		if got := bitDepth(in); got != want {
			t.Errorf("%q: %d, want %d", in, got, want)
		}
	}
}

// The spread finds the worst frames and the worst stretches, keeps those
// stretches apart, and says whether a sample covered each.
func TestVMAFSpread(t *testing.T) {
	const fps = 10.0
	var scores []float64
	var frames []int
	for f := 0; f < 1000; f += 2 { // 100 seconds, every 2nd frame
		v := 95.0
		switch {
		case f >= 300 && f < 320: // 30–32 s: the worst stretch
			v = 80
		case f >= 330 && f < 340: // 33–34 s: bad, but next to it
			v = 82
		case f >= 700 && f < 720: // 70–72 s: the second worst
			v = 88
		}
		scores = append(scores, v)
		frames = append(frames, f)
	}
	scores[100] = 70 // one awful frame at 20 s, in an otherwise fine stretch
	sp := vmafSpread(scores, frames, fps, [][2]float64{{65, 75}})
	if sp.Min != 70 || sp.Median != 95 || sp.P1 > 82 || sp.P5 > 95 {
		t.Errorf("%+v", sp)
	}
	if len(sp.Worst) < 2 || sp.Worst[0].Start != 30 || sp.Worst[0].VMAF != 80 || sp.Worst[0].InSample {
		t.Fatalf("worst %+v", sp.Worst)
	}
	for _, w := range sp.Worst[1:] {
		if w.Start > 20 && w.Start < 40 {
			t.Errorf("a stretch within %gs of the worst: %+v", worstGap, w)
		}
	}
	if w := sp.Worst[1]; w.Start != 70 || w.VMAF != 88 || !w.InSample {
		t.Errorf("second %+v", w)
	}
	if len(sp.Worst) > worstSpots {
		t.Errorf("%d stretches", len(sp.Worst))
	}
	// The profile: ten 10-second windows. 30–40 s holds 10 frames at 80
	// and 5 at 82 among 50: mean 90.7; 20–30 s has the 70 among 95s.
	if sp.ProfileSeconds != 10 || len(sp.ProfileVMAF) != 10 || len(sp.ProfileLow) != 10 || len(sp.ProfileFrames) != 10 {
		t.Fatalf("profile %g s, %d/%d/%d windows", sp.ProfileSeconds, len(sp.ProfileVMAF), len(sp.ProfileLow), len(sp.ProfileFrames))
	}
	if sp.ProfileVMAF[3] != 90.7 || sp.ProfileLow[3] != 80 || sp.ProfileFrames[3] != 50 {
		t.Errorf("window 3: %g, low %g, %d frames", sp.ProfileVMAF[3], sp.ProfileLow[3], sp.ProfileFrames[3])
	}
	if sp.ProfileVMAF[2] != 94.5 || sp.ProfileVMAF[1] != 95 || sp.ProfileVMAF[7] != 93.6 {
		t.Errorf("windows %v", sp.ProfileVMAF)
	}
	if len(sp.SampleSpans) != 1 || sp.SampleSpans[0] != [2]float64{65, 75} {
		t.Errorf("sample spans %v", sp.SampleSpans)
	}
	// Without frame numbers or a frame rate, only the percentiles.
	if sp := vmafSpread(scores, nil, fps, nil); sp.Min != 70 || sp.Worst != nil || sp.ProfileVMAF != nil {
		t.Errorf("%+v", sp)
	}
	if vmafSpread(nil, nil, fps, nil) != nil {
		t.Error("no scores, no spread")
	}
}

// sampleSpans are where extractSamples takes its samples.
func TestSampleSpans(t *testing.T) {
	o := DefaultEncodeOptions()
	info := &MediaInfo{Duration: 600}
	spans := sampleSpans(o, info)
	n, secs := o.samplePlan(info)
	// The usual samples, then the start sample.
	if len(spans) != n+1 || spans[n] != [2]float64{0, DefaultStartSampleSeconds} {
		t.Errorf("start sample: %v", spans)
	}
	if len(spans) < n || spans[0][0] != 600.0/(float64(n)+1)-secs/2 || spans[0][1]-spans[0][0] != secs {
		t.Errorf("%v", spans)
	}
	if s := sampleSpans(o, &MediaInfo{Duration: 60}); len(s) != 1 || s[0] != [2]float64{25, 35} {
		t.Errorf("a short clip has one sample, in the middle: %v", s)
	}
	if s := sampleSpans(o, &MediaInfo{Duration: 15}); len(s) != 1 || s[0] != [2]float64{0, 15} {
		t.Errorf("a short file is its own sample: %v", s)
	}
	o.StartSampleSeconds = 0
	if len(sampleSpans(o, info)) != n {
		t.Errorf("without a start sample: %v", sampleSpans(o, info))
	}
	if sampleSpans(o, nil) != nil || sampleSpans(o, &MediaInfo{}) != nil {
		t.Error("no length, no spans")
	}
}

// An encode records the source's traits, the check's spread, and the
// machine and versions.
func TestTelemetrySourceMachineAndSpread(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 100000)
	opts, _ := fakeOptions(t, fakeDefaults())
	opts.AlwaysEncode = true
	plan, err := BuildEncodePlan(o, n, "", opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := RunEncode(context.Background(), plan, EncodeRunOptions{Version: "1.2.3"}); err != nil {
		t.Fatal(err)
	}
	recs := telemetryOf(t, n)
	var file *FileTelemetry
	var machine *MachineTelemetry
	for _, r := range recs {
		if r.Version != "1.2.3" {
			t.Errorf("%s record without the version: %q", r.Kind, r.Version)
		}
		switch r.Kind {
		case "file":
			file, machine = r.File, r.Machine
		case "run":
			if r.Machine == nil {
				t.Error("run record without the machine")
			}
		case "try":
			if r.Machine != nil {
				t.Error("try records don't repeat the machine")
			}
		}
	}
	if file == nil || machine == nil {
		t.Fatalf("file %+v, machine %+v", file, machine)
	}
	if machine.SVTAV1 != "v9.9.9" || !strings.HasPrefix(machine.FFmpeg, "fakeff") || machine.CPUs < 1 || machine.OS == "" {
		t.Errorf("machine %+v", machine)
	}
	if file.PixFmt != "yuv420p" || file.BitDepth != 8 || file.FrameRate < 23 || file.BitrateKbps <= 0 || file.BitsPerPixel <= 0 {
		t.Errorf("source %+v", file)
	}
	// Measured in the quality check's pass: the fake's 3 pairs of frames,
	// TI from the second of each pair only.
	if tr := file.Traits; tr == nil || tr.SI != 42.5 || tr.TI != 15 || tr.TIMax != 15 || tr.Noise != 2.5 || tr.Frames != 6 {
		t.Errorf("traits %+v", file.Traits)
	}
	sp := file.CheckSpread
	if sp == nil || sp.Min > sp.P1 || sp.P1 > sp.P5 || sp.P5 > file.CheckVMAF || len(sp.Worst) == 0 {
		t.Fatalf("spread %+v (check %.2f)", sp, file.CheckVMAF)
	}
	if sp.ProfileSeconds != ProfileSeconds || len(sp.ProfileVMAF) == 0 || len(sp.ProfileVMAF) != len(sp.ProfileFrames) || len(sp.SampleSpans) == 0 {
		t.Errorf("profile %g s %v, frames %v, sample spans %v", sp.ProfileSeconds, sp.ProfileVMAF, sp.ProfileFrames, sp.SampleSpans)
	}
	if w := sp.Worst[0]; w.Start != 2 || w.InSample || w.Min != sp.Min {
		t.Errorf("worst %+v: the fake's dip is at frame 77 (3.2 s; every 11th is scored), before any sample", w)
	}

	d := AnalyzeTelemetry(recs)
	if len(d.Spreads) != 1 || len(d.Sources) != 1 || len(d.Machines) != 1 || d.Machines[0].Runs != 1 || d.Machines[0].Encoded != 1 ||
		d.Machines[0].Versions[0] != "1.2.3" {
		t.Errorf("spreads %d, sources %d, machines %+v", len(d.Spreads), len(d.Sources), d.Machines)
	}
	page := RenderDashboard(d, n, time.Now())
	for _, want := range []string{"Do the samples see the hardest parts?", "Worst stretch inside a sample", "0 of 1", "0:02: ",
		"not sampled", "What the sources are like", "Detail (SI)", "Machines and versions", "v9.9.9", "1.2.3"} {
		if !strings.Contains(page, want) {
			t.Errorf("dashboard lacks %q", want)
		}
	}
}

// The picture measurements and the version probe work with a real ffmpeg.
func TestAnalyzeContentReal(t *testing.T) {
	opts := realFFmpeg(t, false)
	dir := t.TempDir()
	clean, noisy := filepath.Join(dir, "clean.mkv"), filepath.Join(dir, "noisy.mkv")
	for p, src := range map[string]string{clean: "testsrc2=s=640x360:d=2", noisy: "testsrc2=s=640x360:d=2,noise=alls=25:allf=t"} {
		if out, err := exec.Command(opts.FFmpeg, "-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", src,
			"-c:v", "mpeg4", "-q:v", "2", "-y", p).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	ctx := context.Background()
	measure := func(p string) *ContentTraits {
		work := t.TempDir()
		// The branch the quality check adds, on its own here (this
		// ffmpeg may have no libvmaf).
		cmd := exec.Command(opts.FFmpeg, "-hide_banner", "-nostdin", "-i", p, "-lavfi", "[0:v]split[o][pic];"+traitsBranch("pic"),
			"-map", "[o]", "-f", "null", "-")
		cmd.Dir = work
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		tr := readTraits(work)
		if tr == nil {
			t.Fatal("nothing measured")
		}
		return tr
	}
	c, nz := measure(clean), measure(noisy)
	// 2 s at 25 fps: frames 0, 1, 24, 25, 48 and 49.
	if c.SI <= 0 || c.TI <= 0 || c.Frames != 6 || nz.Noise < 3*c.Noise || nz.Noise < 2 {
		t.Errorf("clean %+v, noisy %+v", c, nz)
	}
	m := machineInfo(ctx, opts.FFmpeg)
	if m.FFmpeg == "" || !strings.HasPrefix(m.SVTAV1, "v") {
		t.Errorf("machine %+v", m)
	}
}
