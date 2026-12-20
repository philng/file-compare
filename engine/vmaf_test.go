package engine

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/philng/file-compare/internal/fakeff"
)

func vmafCmds(cmds [][]string) [][]string {
	var out [][]string
	for _, c := range cmds {
		if strings.Contains(argValue(c, "-lavfi"), "libvmaf") {
			out = append(out, c)
		}
	}
	return out
}

func TestWorstFramesMustPassToo(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 100000)
	opts, _ := fakeOptions(t, fakeDefaults())
	opts.CloseEnoughLow = 0 // the search goes on to the highest passing CRF
	// The mean reaches 95 at CRF 30, but one frame in 20 is 8 points lower,
	// so the worst 5% only reach 90 (95 - margin 5) at CRF 24.
	t.Setenv(fakeff.EnvVMAFDip, "8")
	var steps []EncodeEvent
	plan, _ := BuildEncodePlan(o, n, "", opts)
	if err := RunEncode(context.Background(), plan, EncodeRunOptions{OnEvent: func(e EncodeEvent) {
		if e.Kind == EncodeSearchStep {
			steps = append(steps, e)
		}
	}}); err != nil {
		t.Fatal(err)
	}
	if j := plan.Jobs[0]; j.Status != EncodeDone || j.CRF != 24 {
		t.Errorf("%s CRF %d %s", j.Status, j.CRF, j.Note)
	}
	// The search starts at 37 for 1080p: mean 91.5, worst frames 83.5.
	if s := steps[0]; s.CRF != 37 || s.VMAF != 91.5 || s.LowVMAF != 83.5 {
		t.Errorf("first step %+v", s)
	}

	// With the margin off (very large), the mean alone decides.
	_ = os.RemoveAll(n)
	opts.LowVMAFMargin = 100
	plan = runFake(t, o, n, opts)
	if j := plan.Jobs[0]; j.CRF != 30 {
		t.Errorf("margin off: CRF %d", j.CRF)
	}
}

func TestMisalignedSampleFramesFailClearly(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 100000)
	opts, cmds := fakeOptions(t, fakeDefaults())
	t.Setenv(fakeff.EnvFrameMismatch, "1")
	plan := runFake(t, o, n, opts)
	if j := plan.Jobs[0]; j.Status != EncodeFailed || !strings.Contains(j.Note, "99 frames but the original has 100") {
		t.Errorf("%s %s", j.Status, j.Note)
	}
	if len(vmafCmds(cmds())) != 0 {
		t.Error("scored misaligned frames")
	}
}

// A stream-copied sample can hold a packet the decoder drops (open GOP):
// its decoded frames still line up with the encode, so it's scored.
func TestUndecodablePacketStillScores(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 100000)
	opts, cmds := fakeOptions(t, fakeDefaults())
	t.Setenv(fakeff.EnvUndecodablePacket, "1")
	plan := runFake(t, o, n, opts)
	if j := plan.Jobs[0]; j.Status != EncodeDone {
		t.Errorf("%s %s", j.Status, j.Note)
	}
	if len(vmafCmds(cmds())) == 0 {
		t.Error("never scored")
	}
	counted := false
	for _, c := range cmds() {
		if slices.Contains(c, "-count_frames") {
			counted = true
		}
	}
	if !counted {
		t.Error("didn't count the decoded frames")
	}
}

func TestVMAFModelAndGrainHandling(t *testing.T) {
	for _, tc := range []struct {
		name, width string
		grain       int
		want, not   []string
	}{
		{"1080p with synthetic grain", "1920", 8, []string{"-export_side_data film_grain"}, []string{"vmaf_4k"}},
		{"no grain", "1920", 0, nil, []string{"-export_side_data", "vmaf_4k"}},
		{"4K", "3840", 0, []string{"model=version=vmaf_4k_v0.6.1", "log_path=vmaf"}, []string{"scale="}},
		{"SD is upscaled to 1080p", "720", 0, []string{"scale=1920:1080:force_original_aspect_ratio=decrease:force_divisible_by=2:flags=bicubic[dis]", "scale=1920:1080:force_original_aspect_ratio=decrease:force_divisible_by=2:flags=bicubic[ref]"}, []string{"vmaf_4k"}},
		{"letterboxed 1080p isn't upscaled", "1920", 0, nil, []string{"scale="}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := t.TempDir()
			o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
			makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 100000)
			opts := DefaultEncodeOptions()
			opts.FilmGrain = tc.grain
			opts, cmds := fakeOptions(t, opts)
			t.Setenv(fakeff.EnvWidth, tc.width)
			switch tc.width {
			case "720":
				t.Setenv(fakeff.EnvHeight, "480")
			case "1920":
				t.Setenv(fakeff.EnvHeight, "800")
			}
			plan := runFake(t, o, n, opts)
			if plan.Jobs[0].Status != EncodeDone {
				t.Fatalf("%+v", plan.Jobs[0])
			}
			v := vmafCmds(cmds())
			if len(v) == 0 {
				t.Fatal("no VMAF runs")
			}
			line := strings.Join(v[0], " ")
			for _, w := range tc.want {
				if !strings.Contains(line, w) {
					t.Errorf("missing %q in %s", w, line)
				}
			}
			for _, w := range tc.not {
				if strings.Contains(line, w) {
					t.Errorf("unexpected %q in %s", w, line)
				}
			}
		})
	}
}

func TestBatchFileGrainOverride(t *testing.T) {
	for _, tc := range []struct {
		marker, wantParam, notParam string
		fail                        string
	}{
		{"grain=12\n", "film-grain=12", "film-grain=20", ""},
		{"# animation\ngrain = 0\n", "tune=0", "film-grain", ""},
		{"grain=keep", "enable-tf=0", "film-grain", ""},
		{"temporal-filter=off", "enable-tf=0", "film-grain=8", ""},
		{"grain=0\ntemporal-filter = on", "tune=0", "enable-tf", ""},
		{"tf=maybe", "", "", "must be on or off"},
		{"grain=lots", "", "", "film grain must be"},
		{"speed=2", "", "", "unknown setting"},
	} {
		t.Run(tc.marker, func(t *testing.T) {
			base := t.TempDir()
			o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
			makeVideoFile(t, filepath.Join(o, "show", "s1", "e1.mkv"), 110, 100000)
			if err := os.WriteFile(filepath.Join(o, "show", BatchMarker), []byte(tc.marker), 0o644); err != nil {
				t.Fatal(err)
			}
			opts := DefaultEncodeOptions()
			opts.FilmGrain = 20 // the file wins over this
			opts, cmds := fakeOptions(t, opts)
			plan := runFake(t, o, n, opts)
			j := plan.Jobs[0]
			if tc.fail != "" {
				if j.Status != EncodeFailed || !strings.Contains(j.Note, tc.fail) {
					t.Errorf("%s %s", j.Status, j.Note)
				}
				return
			}
			if j.Status != EncodeDone {
				t.Fatalf("%s %s", j.Status, j.Note)
			}
			params := argValue(fullEncodes(cmds())[0], "-svtav1-params")
			if !strings.Contains(params, tc.wantParam) || strings.Contains(params, tc.notParam) {
				t.Errorf("params %q", params)
			}
		})
	}
}

func TestParseFilmGrain(t *testing.T) {
	for in, want := range map[string]int{"keep": FilmGrainKeep, "0": 0, "50": 50} {
		if g, err := ParseFilmGrain(in); err != nil || g != want {
			t.Errorf("%s: %d %v", in, g, err)
		}
	}
	for _, bad := range []string{"51", "-1", "x", "", "auto"} {
		if _, err := ParseFilmGrain(bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	if GrainLabel(FilmGrainKeep) != "keep real grain" || GrainLabel(8) != "8" {
		t.Error("labels")
	}
}

func TestPercentile(t *testing.T) {
	v := []float64{5, 1, 4, 2, 3, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18, 19, 20}
	if p := percentile(v, 5); p != 1 {
		t.Errorf("p5 = %v", p)
	}
	if p := percentile(v, 50); p != 10 {
		t.Errorf("p50 = %v", p)
	}
	if mean(nil) != 0 || percentile(nil, 5) != 0 {
		t.Error("empty")
	}
}

// A pass whose worst 5% is already within CloseEnoughLow of its floor is
// close enough, however far its mean is above the target: the search
// doesn't push the worst frames lower for a slightly smaller file.
func TestCloseEnoughOnWorstFrames(t *testing.T) {
	if d := DefaultEncodeOptions(); d.CloseEnoughLow != 1.5 || d.TargetVMAF-d.LowVMAFMargin+d.CloseEnoughLow != 89.5 {
		t.Errorf("default %g: stops at a worst 5%% of %g", d.CloseEnoughLow, d.TargetVMAF-d.LowVMAFMargin+d.CloseEnoughLow)
	}
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 100000)
	opts, _ := fakeOptions(t, fakeDefaults())
	opts.CloseEnoughLow = 1.5
	t.Setenv(fakeff.EnvVMAFDip, "8") // as above: CRF 22 is mean 99, worst frames 91
	var notes []string
	tries := 0
	plan, _ := BuildEncodePlan(o, n, "", opts)
	if err := RunEncode(context.Background(), plan, EncodeRunOptions{OnEvent: func(e EncodeEvent) {
		switch {
		case e.Kind == EncodeSearchStep && strings.HasPrefix(e.Why, "start"):
			tries++
		case e.Kind == EncodeSearchNote:
			notes = append(notes, e.Stage)
		}
	}}); err != nil {
		t.Fatal(err)
	}
	if j := plan.Jobs[0]; j.Status != EncodeDone || j.CRF != 22 || tries != 1 {
		t.Errorf("%s CRF %d after %d tries, want 22 at once: %s", j.Status, j.CRF, tries, j.Note)
	}
	if !slices.ContainsFunc(notes, func(s string) bool {
		return strings.Contains(s, "CRF 22 passes with its worst 5% at 91.00, within 1.5 of the 90 floor: close enough")
	}) {
		t.Errorf("notes %q", notes)
	}
}

// Temporal filtering is on by default; off adds enable-tf=0, and results
// measured with it on are cached apart from those with it off (which
// match 0.4.10's, when it was always off).
func TestTemporalFilterSetting(t *testing.T) {
	info := &MediaInfo{FrameRate: 25}
	on := DefaultEncodeOptions()
	if !on.TemporalFilter || strings.Contains(argValue(videoArgs(on, info, 30, 8), "-svtav1-params"), "enable-tf") {
		t.Error("default should keep temporal filtering on")
	}
	off := on
	off.TemporalFilter = false
	if p := argValue(videoArgs(off, info, 30, 8), "-svtav1-params"); p != "tune=0:enable-variance-boost=1:enable-tf=0:film-grain=8" {
		t.Errorf("off: %s", p)
	}
	if p := argValue(videoArgs(on, info, 30, FilmGrainKeep), "-svtav1-params"); !strings.Contains(p, "enable-tf=0") {
		t.Errorf("keep grain: %s", p)
	}
	if on.fingerprint() == off.fingerprint() || on.encoderFingerprint(8, info) == off.encoderFingerprint(8, info) {
		t.Error("fingerprints ignore temporal filtering")
	}
	if strings.Contains(off.fingerprint(), "tf=") || strings.Contains(off.encoderFingerprint(8, info), "tf=") {
		t.Error("off changed the 0.4.10 fingerprints")
	}
	if on.encoderFingerprint(FilmGrainKeep, info) != off.encoderFingerprint(FilmGrainKeep, info) {
		t.Error("keep grain encodes the same either way")
	}
	// On: only 4K sources go without it, and the summary says so.
	if strings.Contains(on.Mode(), "film grain 8, temporal") || !strings.HasSuffix(on.Mode(), "; 4K sources: VMAF 95, temporal filtering off") ||
		!strings.Contains(off.Mode(), "temporal filtering off") || !strings.HasSuffix(off.Mode(), "; 4K sources: VMAF 95") {
		t.Errorf("modes: %s / %s", on.Mode(), off.Mode())
	}
}

// A 4K source's search says how its settings differ from the run's.
func TestFourKNote(t *testing.T) {
	run := DefaultEncodeOptions()
	k := &MediaInfo{Width: 3840, Height: 2160}
	if got := fourKNote(run, run.for4K(k), k); got != "4K source: target VMAF 95 (93 + 2), temporal filtering off" {
		t.Errorf("4K: %q", got)
	}
	hd := &MediaInfo{Width: 1920, Height: 1080}
	if got := fourKNote(run, run.for4K(hd), hd); got != "" {
		t.Errorf("1080p: %q", got)
	}
	run.Target4KPlus, run.TemporalFilter4K = 0, true
	if got := fourKNote(run, run.for4K(k), k); got != "" || run.FourKMode() != "" {
		t.Errorf("4K the same: %q, %q", got, run.FourKMode())
	}
}
