package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGroupOriginals(t *testing.T) {
	o := t.TempDir()
	// Two episodes at a similar bitrate, a much bigger film, a folder
	// marked as one batch, and an AV1 file encode would skip.
	makeFile(t, filepath.Join(o, "show", "e1.mkv"), 100000)
	makeFile(t, filepath.Join(o, "show", "e2.mkv"), 101000)
	makeFile(t, filepath.Join(o, "show", "e3.mkv"), 102000)
	makeFile(t, filepath.Join(o, "film.mkv"), 900000)
	makeFile(t, filepath.Join(o, "anime", "a1.mkv"), 50000)
	makeFile(t, filepath.Join(o, "anime", "a2.mkv"), 400000)
	if err := os.WriteFile(filepath.Join(o, "anime", BatchMarker), []byte("grain=0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(o, "done.mkv"), []byte("FAKEAV1 crf=30 base=110\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	opts, _ := fakeOptions(t, DefaultEncodeOptions())
	var probed []int
	groups, warnings, err := GroupOriginals(context.Background(), o, opts, func(done, total int) { probed = append(probed, done) })
	if err != nil || len(warnings) != 0 {
		t.Fatal(err, warnings)
	}
	if len(groups) != 3 {
		for _, g := range groups {
			t.Logf("%s: %d", g.Key, len(g.Files))
		}
		t.Fatalf("%d groups", len(groups))
	}
	// Largest first: the film, then the anime folder, then the show.
	if groups[0].Files[0].Rel != "film.mkv" || groups[1].Key != "folder:anime" || len(groups[2].Files) != 3 {
		t.Errorf("order: %s, %s, %s", groups[0].Key, groups[1].Key, groups[2].Key)
	}
	show := groups[2]
	if got := show.Files[show.Picks[0]].Rel; got != "show/e2.mkv" {
		t.Errorf("typical pick %s, want the median show/e2.mkv", got)
	}
	if show.Bytes() != 303000 || show.Seconds() != 1800 {
		t.Errorf("show totals %d bytes, %g s", show.Bytes(), show.Seconds())
	}
	if len(probed) == 0 || probed[len(probed)-1] != 7 {
		t.Errorf("progress %v", probed)
	}
	show.PickTypical(2)
	if len(show.Picks) != 2 || show.Picks[0] != 0 || show.Picks[1] != 2 {
		t.Errorf("two picks %v", show.Picks)
	}
	show.PickTypical(9)
	if len(show.Picks) != 3 {
		t.Errorf("picks capped at the group: %v", show.Picks)
	}
	if got := PickedFiles(groups); len(got) != 5 || !strings.HasSuffix(got[0], "film.mkv") {
		t.Errorf("picked %v", got)
	}
}

func TestComparePresetsUsesFolderGrain(t *testing.T) {
	o := t.TempDir()
	makeFile(t, filepath.Join(o, "anime", "a1.mkv"), 50000)
	if err := os.WriteFile(filepath.Join(o, "anime", BatchMarker), []byte("grain=0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	opts, cmds := fakeOptions(t, DefaultEncodeOptions())
	results, err := ComparePresets(context.Background(), []string{filepath.Join(o, "anime", "a1.mkv")},
		PresetCompareOptions{FFmpeg: opts.FFmpeg, FFprobe: opts.FFprobe, OriginalRoot: o})
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range results {
		if r.FilmGrain != 0 {
			t.Errorf("%s: grain %d, want the folder's 0", r.Preset, r.FilmGrain)
		}
	}
	for _, c := range cmds() {
		if strings.Contains(argValue(c, "-svtav1-params"), "film-grain") {
			t.Fatalf("grain used despite grain=0: %v", c)
		}
	}
}

func TestEstimateFolder(t *testing.T) {
	g1 := &PresetGroup{Key: "a", Files: []*FileEntry{{Path: "/o/a1", Size: 100}, {Path: "/o/a2", Size: 300}}, Durations: []float64{10, 30}, Picks: []int{0}}
	g2 := &PresetGroup{Key: "b", Files: []*FileEntry{{Path: "/o/b1", Size: 1000}}, Durations: []float64{100}, Picks: []int{0}}
	g3 := &PresetGroup{Key: "c", Files: []*FileEntry{{Path: "/o/c1", Size: 50}}, Durations: []float64{5}} // not tested
	res := func(file string, p EncodePreset, size int64, dur float64, ratio float64, t time.Duration) PresetResult {
		return PresetResult{File: file, Preset: p, FileBytes: size, Duration: dur, SampleSeconds: dur,
			SampleBytes: size, Bytes: int64(float64(size) * ratio), SampleEncodeTime: t}
	}
	results := []PresetResult{
		res("/o/a1", PresetQuality, 100, 10, 0.5, time.Minute),
		res("/o/a1", PresetCompact, 100, 10, 0.4, 2*time.Minute),
		res("/o/b1", PresetQuality, 1000, 100, 0.6, 10*time.Minute),
		{File: "/o/b1", Preset: PresetCompact, Note: "VMAF 94 not reached"},
	}
	est := EstimateFolder([]*PresetGroup{g1, g2, g3}, results)
	if len(est) != 2 || est[0].Preset != PresetQuality || est[1].Preset != PresetCompact {
		t.Fatalf("%+v", est)
	}
	q, c := est[0], est[1]
	// Quality: group a 400 bytes at 50% = 200 over 40 s at 1 min per 10 s;
	// group b 1000 at 60% = 600, 10 min.
	if q.Files != 3 || q.SourceBytes != 1400 || q.Bytes != 800 || q.Time != 14*time.Minute || q.UntestedFiles != 1 || q.UntestedBytes != 50 {
		t.Errorf("quality %+v", q)
	}
	// Compact has no result for group b.
	if c.Files != 2 || c.Bytes != 160 || c.Time != 8*time.Minute || c.UntestedFiles != 2 || c.UntestedBytes != 1050 {
		t.Errorf("compact %+v", c)
	}
}

func TestScansSkipClipsFolder(t *testing.T) {
	dir := t.TempDir()
	makeFile(t, filepath.Join(dir, "movie.mkv"), 10)
	makeFile(t, filepath.Join(dir, ClipsFolder, "movie-dark-original.mkv"), 10)
	res, err := ScanFolder(dir, "New", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Files) != 1 {
		t.Errorf("files: %v", res.Files)
	}
}
