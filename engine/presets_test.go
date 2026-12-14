package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/philng/file-compare/internal/fakeff"
)

func TestComparePresets(t *testing.T) {
	base := t.TempDir()
	a, b := filepath.Join(base, "film.mkv"), filepath.Join(base, "cartoon.mkv")
	makeVideoFile(t, a, 110, 600000)
	makeVideoFile(t, b, 112, 600000)
	opts, cmds := fakeOptions(t, DefaultEncodeOptions())
	t.Setenv(fakeff.EnvGrainPSNR, "40") // grainy: compact picks film grain 10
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
		grain  int
	}{
		{a, PresetQuality, 30, 8}, {a, PresetCompact, 32, 10},
		{b, PresetQuality, 34, 8}, {b, PresetCompact, 36, 10},
	}
	for i, w := range want {
		r := res[i]
		if r.File != w.file || r.Preset != w.preset || r.CRF != w.crf || r.FilmGrain != w.grain || r.Note != "" {
			t.Errorf("%d: %+v", i, r)
		}
		if r.VMAF < 94 || r.Bytes == 0 || r.ClipBytes != 60000 || r.Percent() <= 0 {
			t.Errorf("%d: %+v", i, r)
		}
	}
	// One 60 s clip from the middle of each file; compact uses speed 4.
	var clips, speed4 int
	for _, c := range cmds() {
		if argValue(c, "-c:v") == "copy" {
			clips++
			if argValue(c, "-t") != "60.000" || argValue(c, "-ss") != "270.000" {
				t.Errorf("clip: %v", c)
			}
		}
		if argValue(c, "-preset") == "4" {
			speed4++
		}
	}
	if clips != 2 || speed4 == 0 {
		t.Errorf("clips %d, speed-4 encodes %d", clips, speed4)
	}
}

func TestComparePresetsReportsProblems(t *testing.T) {
	base := t.TempDir()
	a := filepath.Join(base, "dull.mkv")
	makeVideoFile(t, a, 80, 600000) // never reaches the targets
	opts, _ := fakeOptions(t, DefaultEncodeOptions())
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
	opts, cmds := fakeOptions(t, DefaultEncodeOptions())
	clips := filepath.Join(base, "clips")
	res, err := ComparePresets(context.Background(), []string{f}, PresetCompareOptions{FFmpeg: opts.FFmpeg, FFprobe: opts.FFprobe, ClipsDir: clips})
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"dark-original", "busy-original", "dark-quality", "busy-quality", "dark-compact", "busy-compact"} {
		if st, err := os.Stat(filepath.Join(clips, "My Film-"+name+".mkv")); err != nil || st.Size() == 0 {
			t.Errorf("missing clip %s", name)
		}
	}
	if len(res[0].Clips) != 2 || len(res[1].Clips) != 2 {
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
