package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"path"
	"path/filepath"
	"strconv"
	"strings"
)

// Batch search: similar files (episodes of a season, files from one source)
// usually need almost the same CRF. The first file of a group gets a full
// search; later ones only check one sample at the group's CRF and fall back
// to a short search around it when the score drifts. Search results are
// also cached in the New folder, so a rerun skips the search entirely.

// BatchMarker is a file name that makes its folder (and subfolders) one
// batch, whatever ffprobe says about the files in it.
const BatchMarker = ".filecompare-batch"

// CacheFile holds the search results, in the New folder.
const CacheFile = ".filecompare-cache.json"

// How the CRF of a job was chosen.
const (
	FromSearch     = "search"
	FromBatch      = "batch check"
	FromNarrowed   = "narrowed search"
	FromCache      = "cache"
	FromFixed      = "fixed"
	batchSlackVMAF = 1.0 // a batch check passes when VMAF is within target … target+1
	narrowRange    = 4   // a narrowed search looks this far either side of the group CRF
)

type cacheEntry struct {
	Size      int64   `json:"size"`
	ModTime   int64   `json:"mtime"`
	Settings  string  `json:"settings"`
	Group     string  `json:"group"`
	CRF       int     `json:"crf"` // -1: target not reachable
	Grain     int     `json:"film_grain"`
	GrainPSNR float64 `json:"grain_psnr,omitempty"`
	VMAF      float64 `json:"vmaf"`
	Percent   float64 `json:"percent"`
}

type crfCache struct {
	Version int                   `json:"version"`
	Entries map[string]cacheEntry `json:"entries"` // by path relative to Original
}

type batchState struct {
	cachePath string
	cache     crfCache
	groups    map[string]int // group -> CRF
}

// fingerprint captures every setting that changes the search result.
func (o EncodeOptions) fingerprint() string {
	return fmt.Sprintf("v2 vmaf=%g low=%g crf=%d-%d speed=%d grain=%d kf=%g samples=%dx%g",
		o.TargetVMAF, o.LowVMAFMargin, o.MinCRF, o.MaxCRF, o.Preset, o.FilmGrain, o.KeyframeSeconds, o.Samples, o.SampleSeconds)
}

func loadBatchState(plan *EncodePlan) *batchState {
	b := &batchState{cachePath: filepath.Join(plan.NewRoot, CacheFile), groups: map[string]int{}}
	if data, err := os.ReadFile(b.cachePath); err == nil {
		_ = json.Unmarshal(data, &b.cache) // a damaged cache is simply rebuilt
	}
	if b.cache.Version != 1 || b.cache.Entries == nil {
		b.cache = crfCache{Version: 1, Entries: map[string]cacheEntry{}}
	}
	fp := plan.Options.fingerprint()
	for _, e := range b.cache.Entries {
		if e.Settings == fp && e.CRF >= 0 && e.Group != "" {
			b.groups[e.Group] = e.CRF
		}
	}
	return b
}

func (b *batchState) lookup(j *EncodeJob, fp string) (cacheEntry, bool) {
	e, ok := b.cache.Entries[j.Source.Rel]
	if !ok || e.Settings != fp || e.Size != j.Source.Size || e.ModTime != modTime(j.Source.Path) {
		return e, false
	}
	return e, true
}

func (b *batchState) store(j *EncodeJob, fp, group string, crf int) error {
	b.cache.Entries[j.Source.Rel] = cacheEntry{
		Size: j.Source.Size, ModTime: modTime(j.Source.Path), Settings: fp, Group: group,
		CRF: crf, Grain: j.FilmGrain, GrainPSNR: j.GrainPSNR, VMAF: j.VMAF, Percent: j.PredictedPercent,
	}
	if crf >= 0 {
		b.groups[group] = crf
	}
	data, err := json.MarshalIndent(b.cache, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(b.cachePath), 0o755); err != nil {
		return err
	}
	tmp := b.cachePath + ".tmp"
	if err := os.WriteFile(tmp, append(data, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, b.cachePath)
}

func modTime(p string) int64 {
	if st, err := os.Stat(p); err == nil {
		return st.ModTime().UnixNano()
	}
	return 0
}

// GroupKey is the batch a file belongs to: the nearest folder holding a
// BatchMarker file, otherwise a signature of codec, resolution, frame
// rate, HDR and bitrate (in steps of about 30%).
func GroupKey(originalRoot string, src *FileEntry, info *MediaInfo) string {
	if dir, _, ok := findBatchMarker(originalRoot, src.Rel); ok {
		return "folder:" + dir
	}
	bucket := 0
	if info.Duration > 0 && src.Size > 0 {
		bitrate := float64(src.Size) * 8 / info.Duration
		bucket = int(math.Floor(math.Log(bitrate) / math.Log(1.3)))
	}
	return fmt.Sprintf("%s %dx%d %.0ffps hdr=%t br%d", info.Codec, info.Width, info.Height, info.FrameRate, info.HDR(), bucket)
}

// chooseQuality sets j.CRF (and film grain, VMAF, prediction) for target
// mode, using the cache and the batch when it can. It returns -1 as the CRF
// when the target can't be reached.
func chooseQuality(ctx context.Context, o EncodeOptions, plan *EncodePlan, b *batchState, j *EncodeJob, emit func(EncodeEvent)) (int, error) {
	fp := o.fingerprint()
	group := GroupKey(plan.OriginalRoot, j.Source, j.Info)
	if e, ok := b.lookup(j, fp); ok {
		j.FilmGrain, j.GrainPSNR, j.VMAF, j.PredictedPercent, j.CRFFrom = e.Grain, e.GrainPSNR, e.VMAF, e.Percent, FromCache
		if e.CRF >= 0 {
			b.groups[group] = e.CRF
		}
		return e.CRF, nil
	}

	work, err := os.MkdirTemp("", "filecompare-encode-")
	if err != nil {
		return 0, err
	}
	defer func() { _ = os.RemoveAll(work) }()

	measureGrain := func(samples []sample) error {
		if o.FilmGrain != FilmGrainAuto {
			return nil
		}
		psnr, err := grainPSNR(ctx, o.FFmpeg, samples)
		if err != nil {
			return err
		}
		j.GrainPSNR, j.FilmGrain = psnr, grainLevel(psnr)
		emit(EncodeEvent{Kind: EncodeGrain})
		return nil
	}
	finish := func(crf int, r sampleResult, from string) (int, error) {
		j.VMAF, j.PredictedPercent, j.CRFFrom = r.vmaf, r.percent, from
		if err := b.store(j, fp, group, crf); err != nil {
			return 0, fmt.Errorf("saving the search cache: %w", err)
		}
		return crf, nil
	}

	gcrf, known := b.groups[group]
	grainDone := false
	if o.Batch && known {
		one := o
		one.Samples = 1
		samples, err := extractSamples(ctx, one, j.Source.Path, j.Info, work)
		if err != nil {
			return 0, err
		}
		if err := measureGrain(samples); err != nil {
			return 0, err
		}
		grainDone = true
		check := &searcher{o: o, info: j.Info, samples: samples, work: work, grain: j.FilmGrain, emit: emit, tried: map[int]sampleResult{}}
		r, err := check.try(ctx, gcrf)
		if err != nil {
			return 0, err
		}
		if check.passes(r) && r.vmaf <= o.TargetVMAF+batchSlackVMAF {
			return finish(gcrf, r, FromBatch)
		}
	}

	samples, err := extractSamples(ctx, o, j.Source.Path, j.Info, work)
	if err != nil {
		return 0, err
	}
	if !grainDone {
		if err := measureGrain(samples); err != nil {
			return 0, err
		}
	}
	s := &searcher{o: o, info: j.Info, samples: samples, work: work, grain: j.FilmGrain, emit: emit, tried: map[int]sampleResult{}}
	if o.Batch && known {
		lo, hi := max(o.MinCRF, gcrf-narrowRange), min(o.MaxCRF, gcrf+narrowRange)
		crf, r, err := s.search(ctx, lo, hi, gcrf)
		if err != nil {
			return 0, err
		}
		// Trust it unless it stopped at the top edge (a higher CRF might
		// pass too) or nothing in the range passed.
		if crf >= 0 && (crf < hi || hi == o.MaxCRF) {
			return finish(crf, r, FromNarrowed)
		}
	}
	crf, r, err := s.search(ctx, o.MinCRF, o.MaxCRF, o.CRF)
	if err != nil {
		return 0, err
	}
	return finish(crf, r, FromSearch)
}

// findBatchMarker looks for a BatchMarker in the file's folder and its
// parents up to originalRoot, and returns the folder and the settings in
// the marker file: one key=value per line, # for comments.
func findBatchMarker(originalRoot, rel string) (dir string, settings map[string]string, ok bool) {
	for dir := path.Dir(rel); ; dir = path.Dir(dir) {
		data, err := os.ReadFile(filepath.Join(originalRoot, filepath.FromSlash(dir), BatchMarker))
		if err == nil {
			settings := map[string]string{}
			for _, line := range strings.Split(string(data), "\n") {
				line, _, _ = strings.Cut(line, "#")
				if k, v, found := strings.Cut(line, "="); found {
					settings[strings.ToLower(strings.TrimSpace(k))] = strings.ToLower(strings.TrimSpace(v))
				}
			}
			return dir, settings, true
		}
		if dir == "." || dir == "/" {
			return "", nil, false
		}
	}
}

// ParseFilmGrain reads a film-grain setting: a level 0-50, "auto" or "keep".
func ParseFilmGrain(v string) (int, error) {
	switch v {
	case "auto":
		return FilmGrainAuto, nil
	case "keep":
		return FilmGrainKeep, nil
	}
	g, err := strconv.Atoi(v)
	if err != nil || g < 0 || g > 50 {
		return 0, fmt.Errorf("film grain must be 0-50, auto or keep, not %q", v)
	}
	return g, nil
}

// applyBatchSettings returns o with the overrides of the file's batch
// marker (grain=) applied.
func applyBatchSettings(o EncodeOptions, originalRoot, rel string) (EncodeOptions, error) {
	_, settings, ok := findBatchMarker(originalRoot, rel)
	if !ok {
		return o, nil
	}
	for k, v := range settings {
		switch k {
		case "grain", "film-grain", "film_grain":
			g, err := ParseFilmGrain(v)
			if err != nil {
				return o, fmt.Errorf("%s: %w", BatchMarker, err)
			}
			o.FilmGrain = g
		default:
			return o, fmt.Errorf("%s: unknown setting %q (only grain= is supported)", BatchMarker, k)
		}
	}
	return o, nil
}
