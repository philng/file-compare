package engine

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// ClipsFolder is where the app saves compare-presets clips, inside New.
// Scans skip it, so the clips are never compared or encoded.
const ClipsFolder = "filecompare-clips"

// PresetGroup is a batch group of files in Original (see GroupKey), as
// encode would form it, with the files picked to test presets on.
type PresetGroup struct {
	Key   string
	Files []*FileEntry // smallest first
	// Durations are the files' lengths in seconds, in the order of Files.
	Durations []float64
	// Picks index Files: the files to test. Empty means the group is not
	// tested.
	Picks []int
}

// Bytes is the size of all the group's files.
func (g *PresetGroup) Bytes() int64 {
	var n int64
	for _, f := range g.Files {
		n += f.Size
	}
	return n
}

// Seconds is the length of all the group's files.
func (g *PresetGroup) Seconds() float64 {
	var s float64
	for _, d := range g.Durations {
		s += d
	}
	return s
}

// PickTypical sets n picks spread evenly over the group's files by size,
// starting from the median for one pick.
func (g *PresetGroup) PickTypical(n int) {
	g.Picks = nil
	n = min(n, len(g.Files))
	for i := 0; i < n; i++ {
		g.Picks = append(g.Picks, (2*i+1)*len(g.Files)/(2*n))
	}
}

// GroupOriginals scans Original and sorts the files encode would handle
// into batch groups, largest group first, with one typical file picked in
// each. Files encode would skip (already AV1, Dolby Vision profile 5) are
// left out. onProbe, if set, reports progress, as probing reads every file.
func GroupOriginals(ctx context.Context, original string, o EncodeOptions, onProbe func(done, total int)) ([]*PresetGroup, []Warning, error) {
	if info, err := os.Stat(original); err != nil || !info.IsDir() {
		return nil, nil, fmt.Errorf("Original folder does not exist or is not a folder: %s", original)
	}
	scan, err := ScanFolder(original, "Original", extSet(Options{Extensions: o.Extensions, AllFiles: o.AllFiles}))
	if err != nil {
		return nil, nil, fmt.Errorf("scanning Original folder: %w", err)
	}
	warnings := scan.Warnings
	files := make([]*FileEntry, 0, len(scan.Files))
	for _, f := range scan.Files {
		files = append(files, f)
	}
	sort.Slice(files, func(i, j int) bool { return files[i].Rel < files[j].Rel })
	byKey := map[string]*PresetGroup{}
	grouper := NewGrouper(original)
	var groups []*PresetGroup
	for i, f := range files {
		if onProbe != nil {
			onProbe(i, len(files))
		}
		if ctx.Err() != nil {
			return nil, nil, ctx.Err()
		}
		info, err := Probe(ctx, o.FFprobe, f.Path)
		if err != nil {
			if ctx.Err() != nil {
				return nil, nil, ctx.Err()
			}
			warnings = append(warnings, Warning{Folder: "Original", Path: f.Path, Rel: f.Rel, Message: "Could not be read by ffprobe: " + err.Error()})
			continue
		}
		if info.Codec == "av1" || info.DolbyVision == 5 {
			continue
		}
		k := grouper.Key(f, info)
		g := byKey[k]
		if g == nil {
			g = &PresetGroup{Key: k}
			byKey[k] = g
			groups = append(groups, g)
		}
		g.Files = append(g.Files, f)
		g.Durations = append(g.Durations, info.Duration)
	}
	if onProbe != nil {
		onProbe(len(files), len(files))
	}
	for _, g := range groups {
		idx := make([]int, len(g.Files))
		for i := range idx {
			idx[i] = i
		}
		sort.SliceStable(idx, func(a, b int) bool { return g.Files[idx[a]].Size < g.Files[idx[b]].Size })
		fs, ds := make([]*FileEntry, len(idx)), make([]float64, len(idx))
		for i, k := range idx {
			fs[i], ds[i] = g.Files[k], g.Durations[k]
		}
		g.Files, g.Durations = fs, ds
		g.PickTypical(1)
	}
	sort.SliceStable(groups, func(i, j int) bool { return groups[i].Bytes() > groups[j].Bytes() })
	return groups, warnings, nil
}

// PickedFiles lists the paths of the picked files of all groups.
func PickedFiles(groups []*PresetGroup) []string {
	var out []string
	for _, g := range groups {
		for _, i := range g.Picks {
			out = append(out, g.Files[i].Path)
		}
	}
	return out
}

// FolderEstimate predicts what encoding all of Original with one preset
// would give, from the results on the picked files: each group's size and
// time scale with the picks' ratios.
type FolderEstimate struct {
	Preset EncodePreset
	// SourceBytes and Files cover the groups with a usable result;
	// UntestedBytes and UntestedFiles are the rest.
	SourceBytes, Bytes int64
	Files              int
	Time               time.Duration
	UntestedBytes      int64
	UntestedFiles      int
}

// EstimateFolder totals the presets' results over the groups.
func EstimateFolder(groups []*PresetGroup, results []PresetResult) []FolderEstimate {
	byFile := map[string]map[EncodePreset]PresetResult{}
	var order []EncodePreset
	seen := map[EncodePreset]bool{}
	for _, r := range results {
		if r.Preset == "" {
			continue
		}
		if !seen[r.Preset] {
			seen[r.Preset] = true
			order = append(order, r.Preset)
		}
		if byFile[r.File] == nil {
			byFile[r.File] = map[EncodePreset]PresetResult{}
		}
		byFile[r.File][r.Preset] = r
	}
	var out []FolderEstimate
	for _, p := range order {
		e := FolderEstimate{Preset: p}
		for _, g := range groups {
			// Pool the group's picks: total estimated bytes over total
			// source bytes, and time per second of video.
			var src, est int64
			var secs float64
			var t time.Duration
			for _, i := range g.Picks {
				r, ok := byFile[g.Files[i].Path][p]
				if !ok || r.Note != "" || r.EstimatedBytes() <= 0 || r.Duration <= 0 {
					continue
				}
				src += r.FileBytes
				est += r.EstimatedBytes()
				secs += r.Duration
				t += r.EstimatedTime()
			}
			if src == 0 {
				e.UntestedBytes += g.Bytes()
				e.UntestedFiles += len(g.Files)
				continue
			}
			e.SourceBytes += g.Bytes()
			e.Files += len(g.Files)
			e.Bytes += int64(float64(g.Bytes()) * float64(est) / float64(src))
			if gs := g.Seconds(); gs > 0 {
				e.Time += time.Duration(float64(t) * gs / secs)
			}
		}
		out = append(out, e)
	}
	return out
}

// relTo returns path relative to root with '/', or "" if it isn't inside.
func relTo(root, path string) string {
	rel, err := filepath.Rel(root, path)
	if err != nil || filepath.IsAbs(rel) || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
		return ""
	}
	return filepath.ToSlash(rel)
}
