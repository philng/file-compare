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

// When a group's first file can't reach the target, the rest of the
// group check one sample at the lowest CRF before searching: a file that
// falls short there too is skipped, one that passes is searched in full.
func TestUnreachableGroupChecksOneSample(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "a.mkv"), 80, 100000)
	opts, cmds := fakeOptions(t, fakeDefaults())
	runFake(t, o, n, opts)
	vmafRuns := func(cs [][]string) []string {
		var runs []string
		for _, c := range cs {
			if l := argValue(c, "-lavfi"); strings.Contains(l, "libvmaf") {
				for _, a := range c {
					if strings.HasSuffix(a, ".mkv") && strings.Contains(a, "crf") {
						runs = append(runs, filepath.Base(a))
					}
				}
			}
		}
		return runs
	}
	// b, in a's group (a is cached): one VMAF run, at CRF 10, then skipped.
	makeVideoFile(t, filepath.Join(o, "b.mkv"), 80, 100000)
	before := len(cmds())
	plan := runFake(t, o, n, opts)
	b := plan.Jobs[1]
	if b.Group != plan.Jobs[0].Group || b.Status != EncodeSkipped || b.CRFFrom != FromBatch || !strings.Contains(b.Note, "not reached") {
		t.Errorf("b: %s %s %s %s", b.Group, b.Status, b.CRFFrom, b.Note)
	}
	if runs := vmafRuns(cmds()[before:]); len(runs) != 1 || !strings.Contains(runs[0], "crf10") {
		t.Errorf("VMAF runs for b: %v", runs)
	}
	// c passes at CRF 10: searched in full.
	makeVideoFile(t, filepath.Join(o, "c.mkv"), 110, 100000)
	plan = runFake(t, o, n, opts)
	if c := plan.Jobs[2]; c.Group != b.Group || c.Status != EncodeDone || c.CRFFrom != FromSearch {
		t.Errorf("c: %s %s %s", c.Status, c.CRFFrom, c.Note)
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
