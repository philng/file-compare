package engine

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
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
		if f := argValue(c, "-lavfi"); strings.Contains(f, "libvmaf") && !strings.Contains(f, "log_path=check.json") {
			n++
		}
	}
	return n
}

// countCheckVMAF counts the quality checks of finished encodes.
func countCheckVMAF(cmds [][]string) int {
	n := 0
	for _, c := range cmds {
		if strings.Contains(argValue(c, "-lavfi"), "log_path=check.json") {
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
	// 107 - 0.5c >= 95 up to CRF 24: its search starts at the group's 30
	// and finds it.
	if j := byName["s1/e4.mkv"]; j.CRF != 24 || j.CRFFrom != FromBatch {
		t.Errorf("e4: %s CRF %d", j.CRFFrom, j.CRF)
	}
	full := 0
	for _, c := range cmds() {
		if argValue(c, "-c:v") == "copy" {
			full++
		}
	}
	// Every file is searched on its 4 samples.
	if full != 4*4 {
		t.Errorf("samples taken: %d", full)
	}
	// e2 and e3 land on the group's CRF at the first try (VMAF 95 exactly:
	// close enough), so their searches take one try each.
	if vm := countSearchVMAF(cmds()); vm >= 4*4*4 {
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
	// Only the quality check of each finished file ran.
	if c := countCheckVMAF(cmds()[before:]); c != len(plan.Jobs) {
		t.Errorf("rerun checked %d files, want %d", c, len(plan.Jobs))
	}
}

// A later file of a group is searched in full, starting at the CRF the
// group's first file settled on.
func TestBatchSearchStartsAtGroupCRF(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "a1.mkv"), 110, 100000)
	makeVideoFile(t, filepath.Join(o, "a2.mkv"), 109, 100000) // passes up to CRF 28
	opts, cmds := fakeOptions(t, fakeDefaults())
	plan := runFake(t, o, n, opts)
	if j := plan.Jobs[0]; j.CRFFrom != FromSearch || j.CRF != 30 {
		t.Errorf("a1: %s CRF %d", j.CRFFrom, j.CRF)
	}
	if j := plan.Jobs[1]; j.CRFFrom != FromBatch || j.CRF != 28 {
		t.Errorf("a2: %s CRF %d", j.CRFFrom, j.CRF)
	}
	// a2's first sample encode, after a1's full encode, is at CRF 30.
	a1Done, first := false, ""
	for _, c := range cmds() {
		if argValue(c, "-c:v") != "libsvtav1" {
			continue
		}
		out := c[len(c)-1]
		if strings.Contains(out, "a1.mkv") {
			a1Done = true
		} else if a1Done && first == "" {
			first = argValue(c, "-crf")
		}
	}
	if first != "30" {
		t.Errorf("a2's search started at CRF %q", first)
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
	// Even the first try loses the comparison: the search stops there,
	// and the next run skips the file from the cache.
	runFake(t, o, n, opts)
	before := len(cmds())
	plan := runFake(t, o, n, opts)
	if j := plan.Jobs[0]; j.Status != EncodeSkipped || j.CRFFrom != FromCache || !strings.Contains(j.Note, "lose the comparison") ||
		!strings.Contains(j.Settled, "search stopped") {
		t.Errorf("%+v", j)
	}
	if countVMAF(cmds()[before:]) != 0 {
		t.Error("searched again for a file already known to lose")
	}
	// Out of reach with the comparison check off.
	opts.AlwaysEncode = true
	runFake(t, o, n, opts)
	before = len(cmds())
	plan = runFake(t, o, n, opts)
	if j := plan.Jobs[0]; j.Status != EncodeSkipped || !strings.Contains(j.Note, "not reached") {
		t.Errorf("%+v", j)
	}
	if countVMAF(cmds()[before:]) != 0 {
		t.Error("searched again for a file already known to fall short")
	}
}

// A cached loss is searched again once it would no longer clearly lose,
// e.g. with a looser comparison threshold.
func TestCachedLossRechecked(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "a.mkv"), 80, 100000)
	opts, cmds := fakeOptions(t, fakeDefaults())
	runFake(t, o, n, opts)
	_ = cmds
	opts.AlwaysEncode = true
	// Searched again, not taken from the cache (its CRFs come from the
	// measurements the first search saved).
	if j := runFake(t, o, n, opts).Jobs[0]; j.CRFFrom == FromCache || !strings.Contains(j.Note, "not reached") || j.ReusedTries+j.NewTries == 0 {
		t.Errorf("cached loss reused: %s, %d reused, %d new: %s", j.CRFFrom, j.ReusedTries, j.NewTries, j.Note)
	}
}

func TestGroupKey(t *testing.T) {
	base := t.TempDir()
	info := &MediaInfo{Codec: "h264", Width: 1920, Height: 1080, FrameRate: 23.976, Duration: 1000}
	a := &FileEntry{Rel: "show/s1/e1.mkv", Size: 1_000_000_000}
	b := &FileEntry{Rel: "show/s1/e2.mkv", Size: 1_050_000_000}
	c := &FileEntry{Rel: "show/s1/e3.mkv", Size: 3_000_000_000}
	g := NewGrouper(base)
	ka := g.Key(a, info)
	if g.Key(b, info) != ka {
		t.Error("similar bitrates split")
	}
	if g.Key(c, info) == ka {
		t.Error("3× the bitrate grouped together")
	}
	hdr := *info
	hdr.ColorTransfer = "smpte2084"
	if g.Key(a, &hdr) == ka {
		t.Error("HDR grouped with SDR")
	}
	makeFile(t, filepath.Join(base, "show", BatchMarker), 0)
	g = NewGrouper(base)
	if k := g.Key(c, &hdr); k != "folder:show" || g.Key(a, info) != k {
		t.Errorf("marker ignored: %s", k)
	}
	if k := g.Key(&FileEntry{Rel: "other.mkv", Size: 1}, info); strings.HasPrefix(k, "folder:") {
		t.Errorf("marker leaked: %s", k)
	}
}

// Portrait and landscape, crops, letterboxing and 24–30 fps share a
// group when their bits per pixel are close; bitrates either side of a
// fixed edge join the nearest group instead of splitting.
func TestGroupsMergeSimilarVideos(t *testing.T) {
	g := NewGrouper(t.TempDir())
	vid := func(w, h int, fps float64) *MediaInfo {
		return &MediaInfo{Codec: "h264", Width: w, Height: h, FrameRate: fps, Duration: 1000}
	}
	// size for a bits-per-pixel value over 1000 s.
	size := func(info *MediaInfo, bpp float64) *FileEntry {
		return &FileEntry{Rel: "x.mkv", Size: int64(bpp * float64(info.Width*info.Height) * info.FrameRate * 1000 / 8)}
	}
	hd := vid(1920, 1080, 23.976)
	k := g.Key(size(hd, 0.1), hd)
	for _, tc := range []struct {
		info *MediaInfo
		bpp  float64
	}{
		{vid(1080, 1920, 23.976), 0.1}, // portrait
		{vid(1920, 800, 24), 0.1},      // letterboxed
		{vid(1916, 1076, 25), 0.12},    // cropped, PAL
		{vid(1440, 1080, 29.97), 0.09}, // anamorphic HDV
		{hd, 0.128},                    // 28% higher
		{hd, 0.078},                    // 22% lower
	} {
		if got := g.Key(size(tc.info, tc.bpp), tc.info); got != k {
			t.Errorf("%dx%d %gfps %g bpp: %s, want %s", tc.info.Width, tc.info.Height, tc.info.FrameRate, tc.bpp, got, k)
		}
	}
	for _, tc := range []struct {
		info *MediaInfo
		bpp  float64
	}{
		{hd, 0.14},                    // 40% higher
		{vid(1280, 720, 23.976), 0.1}, // 720p
		{vid(3840, 2160, 23.976), 0.1},
		{vid(1920, 1080, 59.94), 0.1},
	} {
		if got := g.Key(size(tc.info, tc.bpp), tc.info); got == k {
			t.Errorf("%dx%d %gfps %g bpp grouped with 1080p 0.1", tc.info.Width, tc.info.Height, tc.info.FrameRate, tc.bpp)
		}
	}
	// A file between two groups joins the nearer one.
	g = NewGrouper(t.TempDir())
	lo, hi := g.Key(size(hd, 0.1), hd), g.Key(size(hd, 0.16), hd)
	if lo == hi || g.Key(size(hd, 0.125), hd) != lo || g.Key(size(hd, 0.135), hd) != hi {
		t.Error("not the nearest group")
	}
}

func TestResolutionClassAndUpscale(t *testing.T) {
	for _, tc := range []struct {
		w, h  int
		class string
		box   string
	}{
		{720, 480, "SD", "1920:1080"}, {720, 576, "SD", "1920:1080"}, {1280, 720, "720p", "1920:1080"}, {720, 1280, "720p", "1080:1920"},
		{1920, 1080, "1080p", ""}, {1920, 800, "1080p", ""}, {1080, 1920, "1080p", ""}, {1440, 1080, "1080p", ""},
		{2560, 1440, "1440p", ""}, {3840, 2160, "4K", ""}, {3840, 1600, "4K", ""},
	} {
		box, ok := upscaleBox(tc.w, tc.h)
		if c := ResolutionClass(tc.w, tc.h); c != tc.class || box != tc.box && ok || ok != (tc.box != "") {
			t.Errorf("%dx%d: %s, upscale %q %v", tc.w, tc.h, c, box, ok)
		}
	}
}

func TestGroupStartIsMedian(t *testing.T) {
	g := &groupChoice{CRFs: map[string]int{}}
	b := &batchState{groups: map[string]*groupChoice{"g": g}}
	for _, c := range []struct {
		rel  string
		crf  int
		want int
	}{{"a", 44, 44}, {"b", 31, 38}, {"c", 27, 31}, {"d", 45, 38}, {"e", 41, 41}, {"b", 33, 41}} {
		b.remember("g", c.rel, c.crf, false)
		if got := g.start(); got != c.want {
			t.Errorf("after %s=%d: %d, want %d (%v)", c.rel, c.crf, got, c.want, g.CRFs)
		}
	}
	b.remember("g", "f", 10, true) // a file that would lose doesn't count
	b.remember("g", "h", -1, false)
	if len(g.CRFs) != 5 {
		t.Errorf("%v", g.CRFs)
	}
}

// Each file of a batch group starts at the median CRF of the group's
// files so far, not at the last one's.
func TestBatchStartsAtGroupMedian(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	for i, vb := range []float64{118, 111, 104, 111} {
		makeVideoFile(t, filepath.Join(o, "s1", fmt.Sprintf("e%d.mkv", i+1)), vb, 100000)
	}
	opts, _ := fakeOptions(t, fakeDefaults())
	opts.AlwaysEncode = true
	plan, err := BuildEncodePlan(o, n, "", opts)
	if err != nil {
		t.Fatal(err)
	}
	var notes []string
	if err := RunEncode(context.Background(), plan, EncodeRunOptions{OnEvent: func(e EncodeEvent) {
		if e.Kind == EncodeSearchStep && strings.HasPrefix(e.Why, "start") {
			notes = append(notes, e.Why)
		}
	}}); err != nil {
		t.Fatal(err)
	}
	var crfs []int
	for _, j := range plan.Jobs {
		crfs = append(crfs, j.CRF)
	}
	last := plan.Jobs[3]
	sorted := slices.Clone(crfs[:3])
	slices.Sort(sorted)
	if last.StartFrom != FromBatch || last.StartCRF != sorted[1] || sorted[1] == crfs[2] {
		t.Errorf("CRFs %v: the 4th file started at %d (%s), want the median %d, not the last %d", crfs, last.StartCRF, last.StartFrom, sorted[1], crfs[2])
	}
	if len(notes) != 4 || !strings.Contains(notes[3], "median CRF of the 3 files") {
		t.Errorf("%q", notes)
	}
}

// A restart no longer sees the files already done, yet the next file of
// their group still starts at the group's median, and so does a file
// after a change of settings (from the earlier settings' CRFs).
func TestBatchMedianSurvivesRestart(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	for i, vb := range []float64{118, 104, 111} {
		makeVideoFile(t, filepath.Join(o, "s1", fmt.Sprintf("e%d.mkv", i+1)), vb, 100000)
	}
	opts, _ := fakeOptions(t, fakeDefaults())
	opts.AlwaysEncode = true
	run := func(o2 EncodeOptions) (*EncodeJob, []string) {
		t.Helper()
		plan, err := BuildEncodePlan(o, n, "", o2)
		if err != nil {
			t.Fatal(err)
		}
		var notes []string
		if err := RunEncode(context.Background(), plan, EncodeRunOptions{OnEvent: func(e EncodeEvent) {
			if e.Kind == EncodeSearchStep && strings.HasPrefix(e.Why, "start") {
				notes = append(notes, e.Why)
			}
		}}); err != nil {
			t.Fatal(err)
		}
		q := plan.Jobs[len(plan.Jobs)-1]
		return q, notes
	}
	run(opts)
	b := loadBatchState(&EncodePlan{NewRoot: n, OriginalRoot: o, Options: opts})
	if len(b.groups) != 1 {
		t.Fatalf("groups %v", b.groups)
	}
	var median int
	for _, g := range b.groups {
		median = g.start()
	}

	makeVideoFile(t, filepath.Join(o, "s1", "e4.mkv"), 108, 120000)
	j, notes := run(opts)
	if j.Source.Rel != "s1/e4.mkv" || j.StartFrom != FromBatch || j.StartCRF != median {
		t.Errorf("after a restart %s started at %d (%s), want the group median %d", j.Source.Rel, j.StartCRF, j.StartFrom, median)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "median CRF of the 3 files") {
		t.Errorf("%q", notes)
	}

	makeVideoFile(t, filepath.Join(o, "s1", "e5.mkv"), 114, 115000)
	other := opts
	other.TargetVMAF += 0.5
	j, notes = run(other)
	if j.Source.Rel != "s1/e5.mkv" || j.StartFrom != FromBatch {
		t.Errorf("after new settings %s started at %d (%s), want its group's earlier CRFs", j.Source.Rel, j.StartCRF, j.StartFrom)
	}
	if len(notes) != 1 || !strings.Contains(notes[0], "under earlier settings") {
		t.Errorf("%q", notes)
	}
}

func TestGrouperSeed(t *testing.T) {
	g := NewGrouper(t.TempDir())
	g.seed("h264 · 1080p · 24-30 fps · SDR · 0.12 bpp")
	g.seed("folder:x")
	g.seed("h264 · 1080p · 24-30 fps · SDR · bitrate unknown")
	if a := g.anchors["h264 · 1080p · 24-30 fps · SDR"]; len(a) != 1 || a[0] != 0.12 || len(g.anchors) != 1 {
		t.Errorf("anchors %v", g.anchors)
	}
}
