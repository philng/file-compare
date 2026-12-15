package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/philng/file-compare/internal/fakeff"
)

func TestComparePresets(t *testing.T) {
	base := t.TempDir()
	a, b := filepath.Join(base, "film.mkv"), filepath.Join(base, "cartoon.mkv")
	makeVideoFile(t, a, 110, 600000)
	makeVideoFile(t, b, 112, 600000)
	opts, cmds := fakeOptions(t, fakeDefaults())
	var seen int
	res, err := ComparePresets(context.Background(), []string{a, b}, PresetCompareOptions{
		FFmpeg: opts.FFmpeg, FFprobe: opts.FFprobe, OnResult: func(PresetResult) { seen++ },
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 4 || seen != 4 {
		t.Fatalf("results %d, callbacks %d", len(res), seen)
	}
	want := []struct {
		file   string
		preset EncodePreset
		crf    int
		bytes  int64
	}{
		// 4 samples × 20 s of a 600 s, 600000-byte file: 80000 bytes;
		// the fake shrinks them to (60 - CRF) / 50. Strict's VMAF 94
		// needs a CRF 2 lower than small's 93. The cartoon would pass at
		// 38 and 36, but CRF 34 is the cap.
		{a, PresetSmall, 34, 41600}, {a, PresetStrict, 32, 44800},
		{b, PresetSmall, 34, 41600}, {b, PresetStrict, 34, 41600},
	}
	for i, w := range want {
		r := res[i]
		if r.File != w.file || r.Preset != w.preset || r.CRF != w.crf || r.Note != "" || r.Bytes != w.bytes {
			t.Errorf("%d: %+v", i, r)
		}
		if r.VMAF < DefaultEncodeOptions().TargetVMAF || r.SampleBytes != 80000 || r.SampleSeconds != 80 || r.FileBytes != 600000 || r.Duration != 600 {
			t.Errorf("%d: %+v", i, r)
		}
		// All of the fake file is video, so the estimate scales it all.
		if est := r.EstimatedBytes(); est != 600000*w.bytes/80000 {
			t.Errorf("%d: estimated %d", i, est)
		}
		if r.EstimatedTime() < r.SearchTime {
			t.Errorf("%d: time %s", i, r.EstimatedTime())
		}
	}
	// The same spread-out 20 s samples the encode uses, at speed 4.
	var samples, speed4 int
	for _, c := range cmds() {
		if argValue(c, "-c:v") == "copy" {
			samples++
			if argValue(c, "-t") != "20.000" {
				t.Errorf("sample: %v", c)
			}
		}
		if argValue(c, "-preset") == "4" {
			speed4++
		}
	}
	if samples != 2*2*4 || speed4 == 0 || speed4 != encodes(cmds()) {
		t.Errorf("samples %d, speed-4 encodes %d", samples, speed4)
	}
}

func TestPresetEstimates(t *testing.T) {
	const mb = 1 << 20
	r := PresetResult{
		FileBytes: 5000 * mb, Duration: 3600, // a film with big audio tracks
		SampleSeconds: 80, SampleBytes: 80 * mb, Bytes: 20 * mb, // video 1 MB/s -> 0.25 MB/s
		SearchTime: 2 * time.Minute, SampleEncodeTime: 10 * time.Second,
	}
	// Only the video shrinks: 5000 MB - 0.75 MB/s × 3600 s.
	if got, want := r.EstimatedBytes(), int64(5000*mb-2700*mb); got != want {
		t.Errorf("bytes %d, want %d", got, want)
	}
	// Search, plus 10 s per 80 s of video over 3600 s.
	if got := r.EstimatedTime(); got != 2*time.Minute+450*time.Second {
		t.Errorf("time %s", got)
	}
	if r.Percent() != 25 {
		t.Errorf("percent %v", r.Percent())
	}
	// Never less than the AV1 video alone.
	r.FileBytes = 10 * mb
	if got := r.EstimatedBytes(); got != int64(0.25*mb*3600) {
		t.Errorf("floor %d", got)
	}
	if (PresetResult{}).EstimatedBytes() != 0 || (PresetResult{}).EstimatedTime() != 0 {
		t.Error("empty result")
	}
}

func TestComparePresetsReportsProblems(t *testing.T) {
	base := t.TempDir()
	a := filepath.Join(base, "dull.mkv")
	makeVideoFile(t, a, 80, 600000) // never reaches the targets
	opts, _ := fakeOptions(t, fakeDefaults())
	res, err := ComparePresets(context.Background(), []string{a}, PresetCompareOptions{FFmpeg: opts.FFmpeg, FFprobe: opts.FFprobe})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range res {
		if !strings.Contains(r.Note, "not reached") {
			t.Errorf("%+v", r)
		}
	}
	t.Setenv(fakeff.EnvNoVMAF, "1")
	if _, err := ComparePresets(context.Background(), []string{a}, PresetCompareOptions{FFmpeg: opts.FFmpeg, FFprobe: opts.FFprobe}); err == nil || !strings.Contains(err.Error(), "libvmaf") {
		t.Errorf("err = %v", err)
	}
}

func TestComparePresetsSavesClipsToWatch(t *testing.T) {
	base := t.TempDir()
	f := filepath.Join(base, "My Film.mkv")
	makeVideoFile(t, f, 110, 600000)
	opts, cmds := fakeOptions(t, fakeDefaults())
	clips := filepath.Join(base, "clips")
	res, err := ComparePresets(context.Background(), []string{f}, PresetCompareOptions{FFmpeg: opts.FFmpeg, FFprobe: opts.FFprobe, ClipsDir: clips})
	if err != nil {
		t.Fatal(err)
	}
	// The fake's windows are all alike, so the darkest is also the
	// busiest: one scene, saved once and named for both.
	for _, name := range []string{"dark+busy-original", "dark+busy-small", "dark+busy-strict"} {
		if st, err := os.Stat(filepath.Join(clips, "My Film-"+name+".mkv")); err != nil || st.Size() == 0 {
			t.Errorf("missing clip %s", name)
		}
	}
	if len(res[0].Clips) != 1 || len(res[1].Clips) != 1 {
		t.Errorf("clips listed: %v %v", res[0].Clips, res[1].Clips)
	}
	// Ten 10-second windows spread over the 600 s file, then the chosen
	// scenes encoded at each preset's CRF.
	windows := 0
	for _, c := range cmds() {
		if argValue(c, "-c:v") == "copy" && argValue(c, "-t") == "10.000" {
			windows++
		}
	}
	if windows != 10 {
		t.Errorf("windows %d", windows)
	}
}

// encodes counts the SVT-AV1 encodes.
func encodes(cmds [][]string) int {
	n := 0
	for _, c := range cmds {
		if argValue(c, "-c:v") == "libsvtav1" {
			n++
		}
	}
	return n
}
