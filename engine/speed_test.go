package engine

import (
	"context"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/philng/file-compare/internal/fakeff"
)

// The search lands on the same CRF bisection would (the highest that
// passes) in fewer tries, and never takes many more than bisection.
func TestSearchFindsHighestPassingCRFQuickly(t *testing.T) {
	base := t.TempDir()
	opts, cmds := fakeOptions(t, fakeDefaults())
	totalTries, runs := 0, 0
	for _, slope := range []float64{0.3, 0.5, 1, 2} {
		t.Setenv(fakeff.EnvVMAFSlope, strconv.FormatFloat(slope, 'g', -1, 64))
		for _, vbase := range []float64{94, 100, 103.5, 110, 117, 130} {
			f := filepath.Join(base, "v.mkv")
			makeVideoFile(t, f, vbase, 60000)
			before := len(cmds())
			res, err := ComparePresets(context.Background(), []string{f}, PresetCompareOptions{
				FFmpeg: opts.FFmpeg, FFprobe: opts.FFprobe, Presets: []EncodePreset{PresetSmall},
				Adjust: func(o *EncodeOptions) { o.MaxVMAFDrop, o.MaxCRF = 0, 55 }}) // the target search alone, over 10–55 (past the default cap of 34)
			if err != nil {
				t.Fatal(err)
			}
			tries := countVMAF(cmds()[before:]) / 4
			totalTries += tries
			runs++
			// Fake VMAF = base - slope × CRF; worst frames are 2 lower,
			// well within the 5-point margin, so the mean decides.
			want := -1
			for c := 10; c <= 55; c++ {
				if vbase-slope*float64(c) >= DefaultEncodeOptions().TargetVMAF-1e-9 {
					want = c
				}
			}
			r := res[0]
			if want < 0 {
				if !strings.Contains(r.Note, "not reached") {
					t.Errorf("slope %g base %g: want unreachable, got %+v", slope, vbase, r)
				}
			} else if got := vbase - slope*float64(r.CRF) - DefaultEncodeOptions().TargetVMAF; r.Note != "" ||
				(r.CRF != want && (got < -1e-9 || got >= DefaultEncodeOptions().CloseEnoughVMAF)) {
				// The highest passing CRF, or one that passes by less
				// than the close-enough margin.
				t.Errorf("slope %g base %g: CRF %d, want %d (%s)", slope, vbase, r.CRF, want, r.Note)
			}
			t.Logf("slope %g base %g: want %d, %d tries", slope, vbase, want, tries)
			if tries > 7 {
				t.Errorf("slope %g base %g: %d tries", slope, vbase, tries)
			}
		}
	}
	// Plain bisection over CRF 10–55 takes 5 or 6 tries every time.
	if avg := float64(totalTries) / float64(runs); avg > 4 {
		t.Errorf("average %.1f tries", avg)
	}
}

// compare-presets reuses the search's encode at the chosen CRF instead of
// encoding the samples again, and the second preset starts its search at
// the first one's CRF.
func TestComparePresetsReusesSearchEncodes(t *testing.T) {
	base := t.TempDir()
	f := filepath.Join(base, "film.mkv")
	makeVideoFile(t, f, 110, 600000)
	opts, cmds := fakeOptions(t, fakeDefaults())
	res, err := ComparePresets(context.Background(), []string{f}, PresetCompareOptions{FFmpeg: opts.FFmpeg, FFprobe: opts.FFprobe})
	if err != nil {
		t.Fatal(err)
	}
	encodes, vmafs := 0, countSearchVMAF(cmds())
	// Strict's first encode follows small's full-frame scores.
	var firstStrict string
	scored := false
	for _, c := range cmds() {
		if l := argValue(c, "-lavfi"); strings.Contains(l, "libvmaf") && !strings.Contains(l, "n_subsample") {
			scored = true
		}
		if argValue(c, "-c:v") != "libsvtav1" {
			continue
		}
		encodes++
		if strings.Contains(c[len(c)-1], "final") {
			t.Errorf("extra encode of the samples: %v", c)
		}
		if scored && firstStrict == "" {
			firstStrict = argValue(c, "-crf")
		}
	}
	if encodes != vmafs {
		t.Errorf("%d encodes for %d VMAF scores: some encodes were not part of the search", encodes, vmafs)
	}
	// Each preset's pick is scored again on every frame: 4 samples each.
	if full := countVMAF(cmds()) - vmafs; full != 2*4 {
		t.Errorf("%d full-frame VMAF scores, want 8", full)
	}
	if firstStrict != strconv.Itoa(res[0].CRF) {
		t.Errorf("strict started at CRF %s, small chose %d", firstStrict, res[0].CRF)
	}
	for _, r := range res {
		if r.SampleEncodeTime <= 0 || r.SampleEncodeTime > r.SearchTime || r.WholeFile {
			t.Errorf("%+v", r)
		}
	}
}

// A file no longer than a clip is its own sample and both its scenes: the
// search's encode becomes the clips, so nothing is encoded twice.
func TestShortFileClipsNotEncodedAgain(t *testing.T) {
	base := t.TempDir()
	f := filepath.Join(base, "short.mkv")
	makeVideoFile(t, f, 110, 6000)
	opts, cmds := fakeOptions(t, fakeDefaults())
	t.Setenv(fakeff.EnvDuration, "10")
	clips := filepath.Join(base, "clips")
	res, err := ComparePresets(context.Background(), []string{f}, PresetCompareOptions{FFmpeg: opts.FFmpeg, FFprobe: opts.FFprobe, ClipsDir: clips})
	if err != nil {
		t.Fatal(err)
	}
	encodes := 0
	for _, c := range cmds() {
		if argValue(c, "-c:v") == "libsvtav1" {
			encodes++
		}
	}
	if vm := countSearchVMAF(cmds()); encodes != vm || countVMAF(cmds())-vm != 2 {
		t.Errorf("%d encodes, %d search VMAF scores, %d in all", encodes, vm, countVMAF(cmds()))
	}
	for _, r := range res {
		if !r.WholeFile || len(r.Clips) != 1 || !strings.Contains(r.Clips[0], "dark+busy") {
			t.Fatalf("%+v", r)
		}
		for _, c := range r.Clips {
			b, err := os.ReadFile(c)
			if err != nil || !strings.HasPrefix(string(b), "FAKEAV1 crf="+strconv.Itoa(r.CRF)+" ") {
				t.Errorf("clip %s: %.20q %v", c, b, err)
			}
		}
		// Encode would reuse the search's encode too: no full encode.
		if r.EstimatedTime() != r.SearchTime {
			t.Errorf("time %s, search %s", r.EstimatedTime(), r.SearchTime)
		}
	}
}

// Longer files still get a separate encode for each distinct scene, but a
// window chosen as both dark and busy is encoded once.
func TestSameSceneEncodedOnce(t *testing.T) {
	base := t.TempDir()
	f := filepath.Join(base, "mid.mkv")
	makeVideoFile(t, f, 110, 60000)
	opts, cmds := fakeOptions(t, fakeDefaults())
	t.Setenv(fakeff.EnvDuration, "30") // one 10 s window, sampled whole
	clips := filepath.Join(base, "clips")
	res, err := ComparePresets(context.Background(), []string{f}, PresetCompareOptions{FFmpeg: opts.FFmpeg, FFprobe: opts.FFprobe, ClipsDir: clips})
	if err != nil {
		t.Fatal(err)
	}
	clipEncodes := 0
	for _, c := range cmds() {
		if argValue(c, "-c:v") == "libsvtav1" && strings.HasPrefix(filepath.Dir(c[len(c)-1]), clips) {
			clipEncodes++
		}
	}
	if clipEncodes != 2 { // one per preset
		t.Errorf("clip encodes: %d", clipEncodes)
	}
	for _, r := range res {
		if len(r.Clips) != 1 {
			t.Errorf("%+v", r)
		}
	}
}

func TestComparePresetsReportsProgress(t *testing.T) {
	base := t.TempDir()
	f := filepath.Join(base, "film.mkv")
	makeVideoFile(t, f, 108, 600000) // VMAF 93 (the presets' target) at CRF 30
	opts, _ := fakeOptions(t, fakeDefaults())
	var events []PresetProgress
	res, err := ComparePresets(context.Background(), []string{f}, PresetCompareOptions{
		FFmpeg: opts.FFmpeg, FFprobe: opts.FFprobe, ClipsDir: filepath.Join(base, "clips"),
		OnProgress: func(p PresetProgress) { events = append(events, p) }})
	if err != nil {
		t.Fatal(err)
	}
	last, tried := -1.0, map[EncodePreset]int{}
	var stages []string
	for _, e := range events {
		if e.File != f || e.Done < last-1e-9 || e.Done > 1 || e.Percent < 0 || e.Percent > 100 {
			t.Errorf("event %+v after %.3f", e, last)
		}
		last = e.Done
		if e.Tried {
			tried[e.Preset]++
		} else {
			stages = append(stages, e.Stage)
		}
	}
	if last < 0.95 {
		t.Errorf("ended at %.3f", last)
	}
	for _, r := range res {
		if tried[r.Preset] == 0 {
			t.Errorf("no tries reported for %s", r.Preset)
		}
	}
	all := strings.Join(stages, "\n")
	for _, want := range []string{"finding the darkest", "taking samples", "CRF 30: encoding sample 1 of 4", "scoring VMAF of sample 4 of 4", "clip to watch"} {
		if !strings.Contains(all, want) {
			t.Errorf("no stage %q in:\n%s", want, all)
		}
	}
}

// A file short enough to be sampled whole is encoded once: the full
// encode takes the search's encode and adds the original's other tracks.
func TestEncodeReusesWholeFileSearch(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeFile(t, filepath.Join(o, "clip.mkv"), 30000)
	opts, cmds := fakeOptions(t, fakeDefaults())
	t.Setenv(fakeff.EnvDuration, "30")
	t.Setenv(fakeff.EnvSubCodec, "mov_text")
	plan, err := BuildEncodePlan(o, n, "", opts)
	if err != nil {
		t.Fatal(err)
	}
	var dones []float64
	if err := RunEncode(context.Background(), plan, EncodeRunOptions{OnEvent: func(e EncodeEvent) {
		if e.Kind == EncodeStage || e.Kind == EncodeSearchStep || e.Kind == EncodeProgress {
			dones = append(dones, e.Done)
		}
	}}); err != nil {
		t.Fatal(err)
	}
	j := plan.Jobs[0]
	if j.Status != EncodeDone || j.CRF != 30 {
		t.Fatalf("%+v", j)
	}
	if full := fullEncodes(cmds()); len(full) != 0 {
		t.Errorf("encoded again: %v", full)
	}
	var mux []string
	for _, c := range cmds() {
		if argValue(c, "-map_chapters") != "" {
			mux = c
		}
	}
	a := strings.Join(mux, " ")
	for _, want := range []string{"-map 0:v:0 -map 1:a? -map 1:s? -map 1:t?", "-map_metadata 1 -map_chapters 1", "-c:v copy", "-c:a copy", "-c:s:0 srt"} {
		if !strings.Contains(a, want) {
			t.Errorf("mux %q lacks %q", a, want)
		}
	}
	if b, err := os.ReadFile(j.Dest); err != nil || !strings.HasPrefix(string(b), "FAKEAV1 crf=30 ") {
		t.Errorf("output %.20q %v", b, err)
	}
	for i := 1; i < len(dones); i++ {
		if dones[i] < dones[i-1]-1e-9 {
			t.Errorf("progress went back: %v", dones)
			break
		}
	}
}

// For a long file the search is a small part of the work: the file's
// progress reaches the full encode early and ends at 1.
func TestEncodeProgressCoversSearchAndEncode(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeFile(t, filepath.Join(o, "film.mkv"), 600000)
	opts, _ := fakeOptions(t, fakeDefaults())
	t.Setenv(fakeff.EnvDuration, "7200")
	plan, _ := BuildEncodePlan(o, n, "", opts)
	var stage, prog []float64
	if err := RunEncode(context.Background(), plan, EncodeRunOptions{OnEvent: func(e EncodeEvent) {
		switch e.Kind {
		case EncodeStage:
			stage = append(stage, e.Done)
			if e.Stage == "" || e.CRF == 0 {
				t.Errorf("stage %+v", e)
			}
		case EncodeProgress:
			prog = append(prog, e.Done)
		}
	}}); err != nil {
		t.Fatal(err)
	}
	if len(stage) == 0 || len(prog) == 0 {
		t.Fatalf("stage %d, progress %d events", len(stage), len(prog))
	}
	// 4 tries × 80 s of samples (with scoring) against 7200 s of video.
	if s := stage[len(stage)-1]; s <= 0 || s > 0.2 {
		t.Errorf("search ended at %.3f", s)
	}
	if p := prog[len(prog)-1]; math.Abs(p-1) > 1e-9 {
		t.Errorf("encode ended at %.3f", p)
	}
}

func TestWholeFileEstimate(t *testing.T) {
	r := PresetResult{Duration: 30, SampleSeconds: 30, SearchTime: time.Minute, SampleEncodeTime: 10 * time.Second, WholeFile: true}
	if r.EstimatedTime() != time.Minute {
		t.Errorf("time %s", r.EstimatedTime())
	}
}

func TestRemaining(t *testing.T) {
	if _, ok := Remaining(time.Minute, 0.01); ok {
		t.Error("estimate from 1% done")
	}
	if _, ok := Remaining(time.Second, 0.5); ok {
		t.Error("estimate after one second")
	}
	if left, ok := Remaining(10*time.Minute, 0.25); !ok || left != 30*time.Minute {
		t.Errorf("left %s %v", left, ok)
	}
	for d, want := range map[time.Duration]string{
		20 * time.Second: "under a minute left", 12*time.Minute + 20*time.Second: "about 12 min left", 95 * time.Minute: "about 1h 35m left",
	} {
		if got := LeftText(d); got != want {
			t.Errorf("%s: %q", d, got)
		}
	}
}

func TestPresetResultSummary(t *testing.T) {
	const mb = 1 << 20
	r := PresetResult{CRF: 33, VMAF: 95.087, FileBytes: 100 * mb, Duration: 3600,
		SampleSeconds: 80, SampleBytes: 80 * mb, Bytes: 32 * mb, SearchTime: 5 * time.Minute, SampleEncodeTime: 40 * time.Second}
	// Video at 40%: 1 MB/s -> 0.4 MB/s over an hour, floored at the AV1 video.
	want := "CRF 33, VMAF 95.09, about " + strconv.FormatFloat(float64(r.EstimatedBytes())/float64(r.FileBytes)*100, 'f', 0, 64) +
		"% of original (" + HumanSize(r.EstimatedBytes()) + "), about 35m0s to encode"
	if got := r.Summary(); got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	if got := (PresetResult{Note: "VMAF 95 not reached"}).Summary(); got != "VMAF 95 not reached" {
		t.Errorf("note: %q", got)
	}
}

func TestSearchStartCRFByResolution(t *testing.T) {
	for _, c := range []struct{ w, h, want int }{
		{720, 480, 20}, {1280, 720, 20}, {1920, 1080, 22}, {1920, 800, 22}, {2560, 1440, 22}, {3840, 2160, 27}, {3840, 1600, 27}, {0, 0, 22},
	} {
		if got := SearchStartCRF(&MediaInfo{Width: c.w, Height: c.h}); got != c.want {
			t.Errorf("%dx%d: %d, want %d", c.w, c.h, got, c.want)
		}
	}
	// The search starts there for each size.
	base := t.TempDir()
	opts, cmds := fakeOptions(t, DefaultEncodeOptions())
	for _, w := range []struct{ w, h string }{{"1280", "720"}, {"3840", "2160"}} {
		t.Setenv(fakeff.EnvWidth, w.w)
		t.Setenv(fakeff.EnvHeight, w.h)
		f := filepath.Join(base, w.w+".mkv")
		makeVideoFile(t, f, 110, 60000)
		before := len(cmds())
		if _, err := ComparePresets(context.Background(), []string{f}, PresetCompareOptions{
			FFmpeg: opts.FFmpeg, FFprobe: opts.FFprobe, Presets: []EncodePreset{PresetSmall}}); err != nil {
			t.Fatal(err)
		}
		first := ""
		for _, c := range cmds()[before:] {
			if argValue(c, "-c:v") == "libsvtav1" {
				first = argValue(c, "-crf")
				break
			}
		}
		want, _ := strconv.Atoi(first)
		w2, _ := strconv.Atoi(w.w)
		if want != SearchStartCRF(&MediaInfo{Width: w2}) {
			t.Errorf("%s wide: first CRF %s", w.w, first)
		}
	}
}
