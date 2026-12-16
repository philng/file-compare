package engine

import (
	"context"
	"encoding/csv"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseClipTime(t *testing.T) {
	for in, want := range map[string]float64{
		"90": 90, "754.5": 754.5, "12:34": 754, "1:02:03.5": 3723.5, "0:30": 30, "12m30s": 750, "45s": 45, " 5 ": 5,
	} {
		if got, err := ParseClipTime(in); err != nil || got != want {
			t.Errorf("%q: %v, %v; want %v", in, got, err, want)
		}
	}
	for _, in := range []string{"", "abc", "-5", "1:60", "1:2:3:4", "1.5:30", "-3s", "NaN", "Inf"} {
		if _, err := ParseClipTime(in); err == nil {
			t.Errorf("%q: no error", in)
		}
	}
}

func TestFindABVariants(t *testing.T) {
	v, err := FindABVariants(DefaultABVariants)
	if err != nil || len(v) != 5 || v[0].Name != "current" {
		t.Fatalf("%v %v", v, err)
	}
	if v, err := FindABVariants([]string{"all"}); err != nil || len(v) != len(ABVariants) {
		t.Errorf("all: %d %v", len(v), err)
	}
	if v, err := FindABVariants([]string{" TF-off", "tf-off", ""}); err != nil || len(v) != 1 {
		t.Errorf("dedupe: %v %v", v, err)
	}
	if _, err := FindABVariants([]string{"nope"}); err == nil || !strings.Contains(err.Error(), "current, tf-off") {
		t.Errorf("unknown: %v", err)
	}
	if _, err := FindABVariants([]string{""}); err == nil {
		t.Error("empty list accepted")
	}
}

// Each variant changes exactly what it says, starting from the same base.
func TestABVariantSettings(t *testing.T) {
	base := DefaultEncodeOptions()
	want := map[string]func(o EncodeOptions) bool{
		"current":        func(o EncodeOptions) bool { return o.ExtraSVTParams == "" && o.TargetVMAF == 93 },
		"tf-off":         func(o EncodeOptions) bool { return o.ExtraSVTParams == "enable-tf=0" && o.TargetVMAF == 93 },
		"ac-bias":        func(o EncodeOptions) bool { return o.ExtraSVTParams == "ac-bias=1.0" && o.TargetVMAF == 93 },
		"higher-vmaf":    func(o EncodeOptions) bool { return o.ExtraSVTParams == "" && o.TargetVMAF == 94 },
		"tf-off-ac-bias": func(o EncodeOptions) bool { return o.ExtraSVTParams == "enable-tf=0:ac-bias=1.0" },
	}
	for _, v := range ABVariants {
		o := base
		v.apply(&o)
		if check, ok := want[v.Name]; !ok || !check(o) || o.FilmGrain != base.FilmGrain {
			t.Errorf("%s: %+v", v.Name, o)
		}
	}
}

func TestExtraSVTParams(t *testing.T) {
	o := DefaultEncodeOptions()
	info := &MediaInfo{FrameRate: 25}
	o.ExtraSVTParams = "enable-tf=0"
	if p := argValue(videoArgs(o, info, 30, 8), "-svtav1-params"); p != "tune=0:enable-variance-boost=1:film-grain=8:enable-tf=0" {
		t.Errorf("params: %s", p)
	}
	// It changes what is measured, so cached results don't carry over;
	// without it the fingerprints are unchanged.
	plain := DefaultEncodeOptions()
	if o.fingerprint() == plain.fingerprint() || o.encoderFingerprint(8, info) == plain.encoderFingerprint(8, info) {
		t.Error("fingerprints ignore ExtraSVTParams")
	}
	if strings.Contains(plain.fingerprint(), "svt=") || strings.Contains(plain.encoderFingerprint(8, info), "svt=") {
		t.Error("plain fingerprints changed")
	}
}

func TestRunABTest(t *testing.T) {
	base := t.TempDir()
	src := filepath.Join(base, "movie.mkv")
	makeFile(t, src, 200000)
	o, log := fakeOptions(t, DefaultEncodeOptions())
	t.Setenv("FAKEFF_DURATION", "120")
	out := filepath.Join(base, "ab")
	variants, _ := FindABVariants([]string{"current", "tf-off", "ac-bias", "higher-vmaf"})
	var started, finished int
	r, err := RunABTest(context.Background(), ABOptions{
		Source: src, Start: 60, Length: 30, OutDir: out, Variants: variants, Base: o,
		OnEvent: func(e ABEvent) {
			if e.Started {
				started++
			}
			if e.Finished {
				finished++
			}
			if e.Total != 4 || e.Index < 1 || e.Index > 4 {
				t.Errorf("event %+v", e)
			}
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if started != 4 || finished != 4 || len(r.Results) != 4 {
		t.Fatalf("started %d finished %d results %d", started, finished, len(r.Results))
	}
	crfs := map[string]int{}
	for _, res := range r.Results {
		if res.Err != nil || res.Size == 0 || res.VMAF == 0 {
			t.Fatalf("%s: %+v", res.Variant.Name, res)
		}
		if res.Path != filepath.Join(out, res.Variant.Name+".mkv") {
			t.Errorf("path %s", res.Path)
		}
		crfs[res.Variant.Name] = res.CRF
	}
	// The fake scores by CRF alone: the higher target needs a lower CRF
	// and a bigger file.
	if crfs["higher-vmaf"] >= crfs["current"] || crfs["tf-off"] != crfs["current"] {
		t.Errorf("CRFs %v", crfs)
	}
	if r.SizeChange(&r.Results[3]) <= 0 || r.SizeChange(&r.Results[0]) != 0 || r.ABBaseline() != &r.Results[0] {
		t.Errorf("size change %v", r.SizeChange(&r.Results[3]))
	}

	// The clip is a stream copy of the video track from the start, and
	// every variant is searched whole at speed 4 with its own params.
	var cut []string
	params := map[string]bool{}
	for _, l := range log() {
		if argValue(l, "-c:v") == "copy" && argValue(l, "-i") == src {
			cut = l
		}
		if argValue(l, "-c:v") == "libsvtav1" {
			params[argValue(l, "-svtav1-params")] = true
			if argValue(l, "-preset") != "4" {
				t.Errorf("speed: %v", l)
			}
		}
	}
	if argValue(cut, "-ss") != "60.000" || argValue(cut, "-t") != "30.000" || argValue(cut, "-map") != "0:v:1" {
		t.Errorf("cut: %v", cut)
	}
	for _, p := range []string{"tune=0:enable-variance-boost=1:film-grain=8", "tune=0:enable-variance-boost=1:film-grain=8:enable-tf=0", "tune=0:enable-variance-boost=1:film-grain=8:ac-bias=1.0"} {
		if !params[p] {
			t.Errorf("no encode with %s in %v", p, params)
		}
	}

	// Only the clip, the encodes and the CSV are left.
	entries, _ := os.ReadDir(out)
	var names []string
	for _, e := range entries {
		names = append(names, e.Name())
	}
	if strings.Join(names, ",") != "0-original.mkv,ab-test.csv,ac-bias.mkv,current.mkv,higher-vmaf.mkv,tf-off.mkv" {
		t.Errorf("left in the folder: %v", names)
	}
	f, _ := os.Open(r.CSV)
	rows, err := csv.NewReader(f).ReadAll()
	_ = f.Close()
	if err != nil || len(rows) != 5 || rows[1][0] != "current" || rows[1][4] != "0.0" || rows[4][0] != "higher-vmaf" {
		t.Errorf("csv %v %v", rows, err)
	}

	// A second run into the same folder refuses to overwrite.
	if _, err := RunABTest(context.Background(), ABOptions{Source: src, Start: 60, Length: 30, OutDir: out, Variants: variants, Base: o}); err == nil || !strings.Contains(err.Error(), "already has") {
		t.Errorf("rerun: %v", err)
	}
}

func TestRunABTestRejects(t *testing.T) {
	base := t.TempDir()
	src := filepath.Join(base, "movie.mkv")
	makeFile(t, src, 1000)
	o, _ := fakeOptions(t, DefaultEncodeOptions())
	t.Setenv("FAKEFF_DURATION", "120")
	v, _ := FindABVariants([]string{"current"})
	fixed := o
	fixed.TargetVMAF = 0
	for name, opts := range map[string]ABOptions{
		"past the end": {Source: src, Start: 130, Length: 30, Variants: v, Base: o},
		"no length":    {Source: src, Start: 10, Variants: v, Base: o},
		"no variants":  {Source: src, Start: 10, Length: 30, Base: o},
		"fixed CRF":    {Source: src, Start: 10, Length: 30, Variants: v, Base: fixed},
	} {
		opts.OutDir = filepath.Join(base, "out")
		if _, err := RunABTest(context.Background(), opts); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

// A variant that fails is reported and the others still run.
func TestRunABTestVariantFails(t *testing.T) {
	base := t.TempDir()
	src := filepath.Join(base, "movie.mkv")
	makeFile(t, src, 200000)
	o, _ := fakeOptions(t, DefaultEncodeOptions())
	t.Setenv("FAKEFF_DURATION", "120")
	t.Setenv("FAKEFF_NO_SVT", "1")
	v, _ := FindABVariants([]string{"current", "tf-off"})
	r, err := RunABTest(context.Background(), ABOptions{Source: src, Start: 0, Length: 30, OutDir: filepath.Join(base, "out"), Variants: v, Base: o})
	if err != nil {
		t.Fatal(err)
	}
	if len(r.Results) != 2 || r.Results[0].Err == nil || r.Results[1].Err == nil || r.ABBaseline() != nil {
		t.Errorf("%+v", r.Results)
	}
}
