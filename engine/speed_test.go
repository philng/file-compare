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

// estimateOne runs the estimate on a folder holding the one file f.
func estimateOne(t *testing.T, f string, opts EncodeOptions, clips bool) (*EncodeEstimate, *EncodePlan) {
	t.Helper()
	plan, err := BuildEncodePlan(filepath.Dir(f), filepath.Join(t.TempDir(), "new"), "", opts)
	if err != nil {
		t.Fatal(err)
	}
	est, err := EstimateEncode(context.Background(), plan, EstimateOptions{Clips: clips})
	if err != nil {
		t.Fatal(err)
	}
	return est, plan
}

// The search lands on the same CRF bisection would (the highest that
// passes) in fewer tries, and never takes many more than bisection.
func TestSearchFindsHighestPassingCRFQuickly(t *testing.T) {
	opts, cmds := fakeOptions(t, fakeDefaults())
	opts.AlwaysEncode = true // the target search alone
	opts.MaxCRF = 55
	totalTries, runs := 0, 0
	for _, slope := range []float64{0.3, 0.5, 1, 2} {
		t.Setenv(fakeff.EnvVMAFSlope, strconv.FormatFloat(slope, 'g', -1, 64))
		for _, vbase := range []float64{94, 100, 103.5, 110, 117, 130} {
			f := filepath.Join(t.TempDir(), "v.mkv")
			makeVideoFile(t, f, vbase, 60000)
			before := len(cmds())
			_, plan := estimateOne(t, f, opts, false)
			tries := countSearchVMAF(cmds()[before:]) / 4
			totalTries += tries
			runs++
			// Fake VMAF = base - slope × CRF; worst frames are 2 lower,
			// well within the 5-point margin, so the mean decides.
			want := -1
			for c := 10; c <= 55; c++ {
				if vbase-slope*float64(c) >= opts.TargetVMAF-1e-9 {
					want = c
				}
			}
			r := plan.Jobs[0]
			if want < 0 {
				if !strings.Contains(r.Note, "not reached") {
					t.Errorf("slope %g base %g: want unreachable, got %s %s", slope, vbase, r.Status, r.Note)
				}
			} else if got := vbase - slope*float64(r.CRF) - opts.TargetVMAF; r.Status != EncodeQueued ||
				(r.CRF != want && (got < -1e-9 || got >= opts.CloseEnoughVMAF)) {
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

// A file no longer than a clip is its own sample and both its scenes: the
// search's encode becomes the clip, so nothing is encoded twice.
func TestShortFileClipsNotEncodedAgain(t *testing.T) {
	f := filepath.Join(t.TempDir(), "o", "short.mkv")
	makeVideoFile(t, f, 110, 6000)
	opts, cmds := fakeOptions(t, fakeDefaults())
	opts.AlwaysEncode = true
	t.Setenv(fakeff.EnvDuration, "10")
	est, plan := estimateOne(t, f, opts, true)
	encodes := 0
	for _, c := range cmds() {
		if argValue(c, "-c:v") == "libsvtav1" {
			encodes++
		}
	}
	if vm := countSearchVMAF(cmds()); encodes != vm || countVMAF(cmds())-vm != 1 {
		t.Errorf("%d encodes, %d search VMAF scores, %d in all", encodes, vm, countVMAF(cmds()))
	}
	j := plan.Jobs[0]
	if len(est.Clips) != 2 || !strings.Contains(est.Clips[0], "dark+busy") {
		t.Fatalf("clips %v", est.Clips)
	}
	for _, c := range est.Clips {
		if !strings.HasPrefix(c, filepath.Join(plan.NewRoot, ClipsFolder)) {
			t.Errorf("clip %s outside %s", c, ClipsFolder)
		}
		if !strings.HasSuffix(c, "-av1.mkv") {
			continue
		}
		b, err := os.ReadFile(c)
		if err != nil || !strings.HasPrefix(string(b), "FAKEAV1 crf="+strconv.Itoa(j.CRF)+" ") {
			t.Errorf("clip %s: %.20q %v", c, b, err)
		}
	}
	// Scans of New leave the clips out.
	res, err := ScanFolder(plan.NewRoot, "New", nil)
	if err != nil || len(res.Files) != 0 {
		t.Errorf("scan of New found %d files, %v", len(res.Files), err)
	}
}

// Longer files get a separate encode for each distinct scene, but a
// window chosen as both dark and busy is encoded once.
func TestSameSceneEncodedOnce(t *testing.T) {
	f := filepath.Join(t.TempDir(), "o", "mid.mkv")
	makeVideoFile(t, f, 110, 60000)
	opts, cmds := fakeOptions(t, fakeDefaults())
	opts.AlwaysEncode = true
	t.Setenv(fakeff.EnvDuration, "30") // one 10 s window, sampled whole
	est, plan := estimateOne(t, f, opts, true)
	clipEncodes := 0
	for _, c := range cmds() {
		if argValue(c, "-c:v") == "libsvtav1" && strings.HasPrefix(c[len(c)-1], filepath.Join(plan.NewRoot, ClipsFolder)) {
			clipEncodes++
		}
	}
	if clipEncodes != 1 || len(est.Clips) != 2 {
		t.Errorf("clip encodes: %d, clips %v", clipEncodes, est.Clips)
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
	var stage, prog, check []float64
	if err := RunEncode(context.Background(), plan, EncodeRunOptions{OnEvent: func(e EncodeEvent) {
		switch e.Kind {
		case EncodeCheck:
			check = append(check, e.Done)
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
	// The quality check of the whole file takes the last part.
	if len(check) == 0 {
		t.Fatal("no quality check progress")
	}
	if p := prog[len(prog)-1]; p < 0.8 || p > 0.9 {
		t.Errorf("encode ended at %.3f", p)
	}
	if c := check[len(check)-1]; math.Abs(c-1) > 1e-9 {
		t.Errorf("check ended at %.3f", c)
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
		f := filepath.Join(base, w.w, "a.mkv")
		makeVideoFile(t, f, 110, 60000)
		before := len(cmds())
		estimateOne(t, f, opts, false)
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
