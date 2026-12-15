package engine

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// makeVideoFile writes a fake source whose VMAF at CRF c is base - 0.5c.
func makeVideoFile(t *testing.T, path string, base float64, size int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	head := []byte("VMAFBASE=" + strconv.FormatFloat(base, 'g', -1, 64) + ";")
	if err := os.WriteFile(path, append(head, bytes.Repeat([]byte("x"), size-len(head))...), 0o644); err != nil {
		t.Fatal(err)
	}
}

func countVMAF(cmds [][]string) int {
	n := 0
	for _, c := range cmds {
		if strings.Contains(argValue(c, "-lavfi"), "libvmaf") {
			n++
		}
	}
	return n
}

// countSearchVMAF counts the VMAF runs that score every 3rd frame (the
// search's), as opposed to the full re-score of its final pick.
func countSearchVMAF(cmds [][]string) int {
	n := 0
	for _, c := range cmds {
		if strings.Contains(argValue(c, "-lavfi"), "n_subsample=3") {
			n++
		}
	}
	return n
}

func runFake(t *testing.T, o, n string, opts EncodeOptions) *EncodePlan {
	t.Helper()
	plan, err := BuildEncodePlan(o, n, "", opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := RunEncode(context.Background(), plan, EncodeRunOptions{}); err != nil {
		t.Fatal(err)
	}
	return plan
}

func TestBatchReusesGroupCRF(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	// A season of near-identical episodes, and one grainier episode whose
	// score drifts at the group's CRF.
	for _, ep := range []string{"e1", "e2", "e3"} {
		makeVideoFile(t, filepath.Join(o, "s1", ep+".mkv"), 110, 100000)
	}
	makeVideoFile(t, filepath.Join(o, "s1", "e4.mkv"), 107, 100000)
	opts, cmds := fakeOptions(t, fakeDefaults())
	plan := runFake(t, o, n, opts)

	byName := map[string]*EncodeJob{}
	for _, j := range plan.Jobs {
		byName[j.Name()] = j
		if j.Status != EncodeDone {
			t.Fatalf("%s: %s %s", j.Name(), j.Status, j.Note)
		}
	}
	if j := byName["s1/e1.mkv"]; j.CRFFrom != FromSearch || j.CRF != 30 {
		t.Errorf("e1: %s CRF %d", j.CRFFrom, j.CRF)
	}
	for _, ep := range []string{"s1/e2.mkv", "s1/e3.mkv"} {
		if j := byName[ep]; j.CRFFrom != FromBatch || j.CRF != 30 {
			t.Errorf("%s: %s CRF %d", ep, j.CRFFrom, j.CRF)
		}
	}
	// 107 - 0.5c >= 95 up to CRF 24, below the narrowed range 26..34, so
	// it falls back to a full search.
	if j := byName["s1/e4.mkv"]; j.CRF != 24 || j.CRFFrom != FromSearch {
		t.Errorf("e4: %s CRF %d", j.CRFFrom, j.CRF)
	}
	full := 0
	for _, c := range cmds() {
		if argValue(c, "-c:v") == "copy" {
			full++
		}
	}
	// e1: 4 samples; e2, e3: 1 each; e4: 1 for the check + 4 for the search.
	if full != 4+1+1+1+4 {
		t.Errorf("samples taken: %d", full)
	}
	vm := countVMAF(cmds())
	if vm >= 4*4*6 {
		t.Errorf("batching saved nothing: %d VMAF runs", vm)
	}

	// The settings that worked are remembered: a rerun (here after the
	// encodes were deleted) searches nothing.
	if err := os.RemoveAll(filepath.Join(n, "s1")); err != nil {
		t.Fatal(err)
	}
	before := len(cmds())
	plan = runFake(t, o, n, opts)
	for _, j := range plan.Jobs {
		if j.Status != EncodeDone || j.CRFFrom != FromCache {
			t.Errorf("rerun %s: %s %s", j.Name(), j.Status, j.CRFFrom)
		}
	}
	if countVMAF(cmds()[before:]) != 0 {
		t.Error("rerun measured VMAF again")
	}
}

func TestNarrowedSearch(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "a1.mkv"), 110, 100000)
	makeVideoFile(t, filepath.Join(o, "a2.mkv"), 109, 100000) // passes up to CRF 28
	opts, _ := fakeOptions(t, fakeDefaults())
	plan := runFake(t, o, n, opts)
	if j := plan.Jobs[1]; j.CRFFrom != FromNarrowed || j.CRF != 28 {
		t.Errorf("a2: %s CRF %d", j.CRFFrom, j.CRF)
	}
}

func TestBatchOff(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "a1.mkv"), 110, 100000)
	makeVideoFile(t, filepath.Join(o, "a2.mkv"), 110, 100000)
	opts := DefaultEncodeOptions()
	opts.Batch = false
	opts, _ = fakeOptions(t, opts)
	plan := runFake(t, o, n, opts)
	for _, j := range plan.Jobs {
		if j.CRFFrom != FromSearch {
			t.Errorf("%s: %s", j.Name(), j.CRFFrom)
		}
	}
}

func TestCacheIgnoredWhenSettingsOrFileChange(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 100000)
	opts, _ := fakeOptions(t, fakeDefaults())
	runFake(t, o, n, opts)
	_ = os.Remove(filepath.Join(n, "a.mkv"))

	opts.TargetVMAF = 93
	plan := runFake(t, o, n, opts)
	if j := plan.Jobs[0]; j.CRFFrom == FromCache || j.CRF != 34 {
		t.Errorf("new target: %s CRF %d", j.CRFFrom, j.CRF)
	}
	_ = os.Remove(filepath.Join(n, "a.mkv"))

	makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 90000) // replaced source
	plan = runFake(t, o, n, opts)
	if j := plan.Jobs[0]; j.CRFFrom == FromCache {
		t.Error("used the cache for a changed file")
	}

	// A damaged cache is rebuilt, not fatal.
	_ = os.Remove(filepath.Join(n, "a.mkv"))
	if err := os.WriteFile(filepath.Join(n, CacheFile), []byte("{nope"), 0o644); err != nil {
		t.Fatal(err)
	}
	if j := runFake(t, o, n, opts).Jobs[0]; j.Status != EncodeDone {
		t.Errorf("%s %s", j.Status, j.Note)
	}
	// The cache file is hidden from comparisons and from the encode plan.
	plan, _ = BuildEncodePlan(o, n, "", opts)
	if len(plan.Jobs) != 1 {
		t.Errorf("jobs %d", len(plan.Jobs))
	}
}

func TestUnreachableIsCachedToo(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "a.mkv"), 80, 100000)
	opts, cmds := fakeOptions(t, fakeDefaults())
	runFake(t, o, n, opts)
	before := len(cmds())
	plan := runFake(t, o, n, opts)
	if j := plan.Jobs[0]; j.Status != EncodeSkipped || !strings.Contains(j.Note, "not reached") {
		t.Errorf("%+v", j)
	}
	if countVMAF(cmds()[before:]) != 0 {
		t.Error("searched again for a file already known to fall short")
	}
}

func TestGroupKey(t *testing.T) {
	base := t.TempDir()
	info := &MediaInfo{Codec: "h264", Width: 1920, Height: 1080, FrameRate: 23.976, Duration: 1000}
	a := &FileEntry{Rel: "show/s1/e1.mkv", Size: 1_000_000_000}
	b := &FileEntry{Rel: "show/s1/e2.mkv", Size: 1_050_000_000}
	c := &FileEntry{Rel: "show/s1/e3.mkv", Size: 3_000_000_000}
	if GroupKey(base, a, info) != GroupKey(base, b, info) {
		t.Error("similar bitrates split")
	}
	if GroupKey(base, a, info) == GroupKey(base, c, info) {
		t.Error("3× the bitrate grouped together")
	}
	hdr := *info
	hdr.ColorTransfer = "smpte2084"
	if GroupKey(base, a, info) == GroupKey(base, a, &hdr) {
		t.Error("HDR grouped with SDR")
	}
	makeFile(t, filepath.Join(base, "show", BatchMarker), 0)
	if k := GroupKey(base, c, &hdr); k != "folder:show" || GroupKey(base, a, info) != k {
		t.Errorf("marker ignored: %s", k)
	}
	if k := GroupKey(base, &FileEntry{Rel: "other.mkv", Size: 1}, info); strings.HasPrefix(k, "folder:") {
		t.Errorf("marker leaked: %s", k)
	}
}

// After a settings change, the search starts from the scores the last
// search of the unchanged file measured: it lands in fewer tries, and
// still encodes the CRF it chooses.
func TestSearchStartsFromEarlierScores(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "a.mkv"), 110, 100000) // VMAF 110 - 0.5 × CRF
	opts, cmds := fakeOptions(t, fakeDefaults())
	opts.MaxVMAFDrop, opts.CloseEnoughVMAF = 0, 0 // the target search alone
	runFake(t, o, n, opts)
	first := countSearchVMAF(cmds())
	_ = os.Remove(filepath.Join(n, "a.mkv"))

	opts.TargetVMAF = 96 // CRF 28: below the scores already measured
	before := len(cmds())
	plan := runFake(t, o, n, opts)
	again := countSearchVMAF(cmds()[before:])
	if j := plan.Jobs[0]; j.CRFFrom != FromSearch || j.CRF != 28 || j.Status != EncodeDone {
		t.Fatalf("%s CRF %d %s", j.CRFFrom, j.CRF, j.Note)
	}
	if again >= first || again == 0 {
		t.Errorf("search VMAF runs: %d at first, %d with the earlier scores", first, again)
	}
	// The chosen CRF was encoded and scored, not taken from the cache.
	var encoded bool
	for _, c := range cmds()[before:] {
		if argValue(c, "-crf") == "28" && strings.Contains(c[len(c)-1], "enc") {
			encoded = true
		}
	}
	if !encoded {
		t.Error("CRF 28 not encoded again")
	}
	// Scores at another speed aren't used.
	_ = os.Remove(filepath.Join(n, "a.mkv"))
	opts.Preset, opts.TargetVMAF = 6, 94
	before = len(cmds())
	runFake(t, o, n, opts)
	if got := countSearchVMAF(cmds()[before:]); got < first-1 {
		t.Errorf("speed 6 used speed 4 scores: %d runs", got)
	}
}
