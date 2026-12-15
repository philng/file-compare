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
	Size     int64  `json:"size"`
	ModTime  int64  `json:"mtime"`
	Settings string `json:"settings"`
	Group    string `json:"group"`
	CRF      int    `json:"crf"` // -1: target not reachable
	Speed    int    `json:"speed"`
	Settled  string `json:"settled,omitempty"`
	// Points are the scores the last full search measured, kept so a
	// search under new settings (a new target, say) can start from them;
	// PointsKey says what they were measured with (see pointsKey).
	Points    []cachePoint `json:"points,omitempty"`
	PointsKey string       `json:"points_key,omitempty"`
	Grain     int          `json:"film_grain"`
	VMAF      float64      `json:"vmaf"`
	Percent   float64      `json:"percent"`
	LowVMAF   float64      `json:"low_vmaf"`
	Samples   sampleSizes  `json:"samples"`
	// Extra is how many extra samples re-checked a close call; their
	// sizes are in Samples.
	Extra int `json:"extra_samples,omitempty"`
}

// cachePoint is one CRF a search scored.
type cachePoint struct {
	CRF     int     `json:"crf"`
	VMAF    float64 `json:"vmaf"`
	Low     float64 `json:"low"`
	Src     int64   `json:"src,omitempty"`
	Enc     int64   `json:"enc,omitempty"`
	Seconds float64 `json:"seconds,omitempty"`
}

// pointsKey captures what makes a search's scores comparable: the same
// samples encoded the same way at the same speed. The target and the
// trade-off settings don't change them.
func (o EncodeOptions) pointsKey(speed, grain int) string {
	return fmt.Sprintf("p1 speed=%d grain=%d kf=%g samples=%dx%g", speed, grain, o.KeyframeSeconds, o.Samples, o.SampleSeconds)
}

// hints returns the scores an earlier search of this unchanged file
// measured with comparable settings, by CRF, or nil.
func (b *batchState) hints(j *EncodeJob, key string) map[int]sampleResult {
	e, ok := b.cache.Entries[j.Source.Rel]
	if !ok || e.PointsKey != key || e.Size != j.Source.Size || e.ModTime != modTime(j.Source.Path) || len(e.Points) == 0 {
		return nil
	}
	out := map[int]sampleResult{}
	for _, p := range e.Points {
		sz := sampleSizes{Src: p.Src, Enc: p.Enc, Seconds: p.Seconds}
		out[p.CRF] = sampleResult{vmaf: p.VMAF, low: p.Low, sizes: sz, percent: sz.percent(), hint: true}
	}
	return out
}

type crfCache struct {
	Version int                   `json:"version"`
	Entries map[string]cacheEntry `json:"entries"` // by path relative to Original
}

type batchState struct {
	cachePath string
	cache     crfCache
	groups    map[string]groupChoice
	grouping  *Grouper
}

// remember records what a group's file settled on for the rest of the
// group: its CRF, or (crf < 0) that the target was out of reach, which a
// CRF found by another file overrides.
func (b *batchState) remember(group string, crf, speed int, vmaf float64) {
	if g, ok := b.groups[group]; crf < 0 && ok && g.CRF >= 0 {
		return
	}
	b.groups[group] = groupChoice{CRF: crf, Speed: speed, VMAF: vmaf}
}

func (b *batchState) grouper(root string) *Grouper {
	if b.grouping == nil {
		b.grouping = NewGrouper(root)
	}
	return b.grouping
}

// groupChoice is what the first searched file of a batch group settled
// on, for the rest of the group to check.
type groupChoice struct {
	CRF, Speed int
	VMAF       float64
}

// fingerprint captures every setting that changes the search result.
func (o EncodeOptions) fingerprint() string {
	return fmt.Sprintf("v6 vmaf=%g low=%g crf=%d-%d speed=%d grain=%d kf=%g samples=%dx%g drop=%g knee=%g close=%g ratio=%g pergb=%g",
		o.TargetVMAF, o.LowVMAFMargin, o.MinCRF, o.MaxCRF, o.Preset, o.FilmGrain, o.KeyframeSeconds, o.Samples, o.SampleSeconds,
		o.MaxVMAFDrop, o.KneePercent, o.CloseEnoughVMAF, o.MaxEncodeRatio, o.EncodeRatioPerGB)
}

func loadBatchState(plan *EncodePlan) *batchState {
	b := &batchState{cachePath: filepath.Join(plan.NewRoot, CacheFile), groups: map[string]groupChoice{}}
	if data, err := os.ReadFile(b.cachePath); err == nil {
		_ = json.Unmarshal(data, &b.cache) // a damaged cache is simply rebuilt
	}
	if b.cache.Version != 1 || b.cache.Entries == nil {
		b.cache = crfCache{Version: 1, Entries: map[string]cacheEntry{}}
	}
	fp := plan.Options.fingerprint()
	for _, e := range b.cache.Entries {
		if e.Settings == fp && e.CRF >= 0 && e.Group != "" {
			b.groups[e.Group] = groupChoice{CRF: e.CRF, Speed: e.Speed, VMAF: e.VMAF}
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
	e := cacheEntry{
		Size: j.Source.Size, ModTime: modTime(j.Source.Path), Settings: fp, Group: group,
		CRF: crf, Grain: j.FilmGrain, VMAF: j.VMAF, Percent: j.PredictedPercent,
		LowVMAF: j.LowVMAF, Samples: j.sizes, Extra: j.ExtraSamples, Speed: j.Speed, Settled: j.Settled,
		Points: j.points, PointsKey: j.pointsKey,
	}
	if old, ok := b.cache.Entries[j.Source.Rel]; ok && j.points == nil && old.Size == j.Source.Size {
		e.Points, e.PointsKey = old.Points, old.PointsKey // keep the last full search's
	}
	b.cache.Entries[j.Source.Rel] = e
	b.remember(group, crf, j.Speed, j.VMAF)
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

// groupBitsSpread is how far apart (as a ratio) two files' bits per
// pixel may be and still share a batch group.
const groupBitsSpread = 1.3

// ResolutionClass names a picture size the way the search treats it: by
// how it compares with a 1920×1080 frame, either way up, so portrait and
// landscape, crops and letterboxed sizes land together. The edges sit
// where the scoring changes (upscaled below 1080p, the 4K model above
// 1440p).
func ResolutionClass(w, h int) string {
	long, short := max(w, h), min(w, h)
	if long <= 0 {
		return "unknown"
	}
	f := max(float64(long)/1920, float64(short)/1080)
	switch {
	case f <= 0.55:
		return "SD"
	case f <= 0.85:
		return "720p"
	case f <= 1.05:
		return "1080p"
	case f <= 1.4:
		return "1440p"
	}
	return "4K"
}

// frameRateFamily puts 23.976–30 fps together, and 50–60 fps.
func frameRateFamily(fps float64) string {
	if fps > 32 {
		return "50-60 fps"
	}
	return "24-30 fps"
}

// Grouper assigns files to batch groups: the nearest folder holding a
// BatchMarker file, otherwise files of the same codec, resolution class,
// frame-rate family and HDR whose bits per pixel are within
// groupBitsSpread of the group's first file (the nearest such group).
// Files are assigned in the order given, so the same files in the same
// order always group the same way.
type Grouper struct {
	root    string
	anchors map[string][]float64 // class key -> each group's first bits per pixel
}

// NewGrouper groups files under originalRoot.
func NewGrouper(originalRoot string) *Grouper {
	return &Grouper{root: originalRoot, anchors: map[string][]float64{}}
}

// Key returns the file's batch group, and remembers it for later files.
func (g *Grouper) Key(src *FileEntry, info *MediaInfo) string {
	if dir, _, ok := findBatchMarker(g.root, src.Rel); ok {
		return "folder:" + dir
	}
	dr := "SDR"
	if info.HDR() {
		dr = "HDR"
	}
	class := fmt.Sprintf("%s · %s · %s · %s", info.Codec, ResolutionClass(info.Width, info.Height), frameRateFamily(info.FrameRate), dr)
	bpp := BitsPerPixel(src.Size, info)
	if bpp <= 0 {
		return class + " · bitrate unknown"
	}
	best, bestDist := -1.0, math.Log(groupBitsSpread)+1e-9
	for _, a := range g.anchors[class] {
		if d := math.Abs(math.Log(bpp / a)); d <= bestDist {
			best, bestDist = a, d
		}
	}
	if best < 0 {
		best = bpp
		g.anchors[class] = append(g.anchors[class], bpp)
	}
	// 2 significant digits tell apart groups at least 30% apart.
	return fmt.Sprintf("%s · %.2g bpp", class, best)
}

// chooseQuality sets j.CRF (and film grain, VMAF, prediction) for target
// mode, using the cache and the batch when it can. It returns -1 as the CRF
// when the target can't be reached. Work is a folder for the samples; when
// a file is short enough to be sampled whole, the encode at the chosen CRF
// is left there as j.reuse for the full encode.
func chooseQuality(ctx context.Context, o EncodeOptions, plan *EncodePlan, b *batchState, j *EncodeJob, work string, emit func(EncodeEvent)) (int, error) {
	fp := o.fingerprint()
	group := b.grouper(plan.OriginalRoot).Key(j.Source, j.Info)
	j.Group = group
	if e, ok := b.lookup(j, fp); ok {
		j.FilmGrain, j.VMAF, j.PredictedPercent, j.CRFFrom = e.Grain, e.VMAF, e.Percent, FromCache
		j.LowVMAF, j.sizes, j.ExtraSamples = e.LowVMAF, e.Samples, e.Extra
		j.Speed, j.Settled = e.Speed, e.Settled
		b.remember(group, e.CRF, e.Speed, e.VMAF)
		return e.CRF, nil
	}

	finish := func(crf int, r sampleResult, from string) (int, error) {
		if len(r.encodes) == 1 {
			j.reuse = r.encodes[0]
		}
		j.VMAF, j.LowVMAF, j.PredictedPercent, j.CRFFrom = r.vmaf, r.low, r.percent, from
		j.sizes = r.sizes
		if err := b.store(j, fp, group, crf); err != nil {
			return 0, fmt.Errorf("saving the search cache: %w", err)
		}
		return crf, nil
	}

	g, known := b.groups[group]
	if o.Batch && known && g.CRF < 0 {
		// The group's target was out of reach: one sample at the lowest
		// CRF tells whether this file's is too, before a full search.
		one := o
		one.Samples = 1
		samples, err := extractSamples(ctx, one, j.Source.Path, j.Info, work)
		if err != nil {
			return 0, err
		}
		check := &searcher{o: one, info: j.Info, samples: samples, work: work, grain: j.FilmGrain, emit: emit, tried: map[int]sampleResult{},
			keep: wholeFileSample(one, j.Info), fileBytes: j.Source.Size}
		r, err := check.try(ctx, o.MinCRF)
		if err != nil {
			return 0, err
		}
		if !check.passes(r) {
			j.Speed = one.Preset
			return finish(-1, r, FromBatch)
		}
		known = false // reachable after all: search in full
	}
	if o.Batch && known {
		one := o
		one.Samples = 1
		if g.Speed > 0 {
			one.Preset = g.Speed
		}
		samples, err := extractSamples(ctx, one, j.Source.Path, j.Info, work)
		if err != nil {
			return 0, err
		}
		check := &searcher{o: one, info: j.Info, samples: samples, work: work, grain: j.FilmGrain, emit: emit, tried: map[int]sampleResult{},
			keep: wholeFileSample(one, j.Info), fileBytes: j.Source.Size}
		r, err := check.try(ctx, g.CRF)
		if err != nil {
			return 0, err
		}
		if check.fitsGroup(r, g) {
			j.Speed = one.Preset
			if one.Preset != o.Preset || r.vmaf < o.TargetVMAF {
				j.Settled = fmt.Sprintf("as its batch group: speed %d, VMAF %.1f", one.Preset, r.vmaf)
			}
			return finish(g.CRF, r, FromBatch)
		}
	}

	samples, err := extractSamples(ctx, o, j.Source.Path, j.Info, work)
	if err != nil {
		return 0, err
	}
	s := &searcher{o: o, info: j.Info, samples: samples, work: work, grain: j.FilmGrain, emit: emit, tried: map[int]sampleResult{},
		keep: wholeFileSample(o, j.Info), subsample: searchSubsample, fileBytes: j.Source.Size,
		hints: func(speed int) map[int]sampleResult { return b.hints(j, o.pointsKey(speed, j.FilmGrain)) }}
	if o.Batch && known {
		lo, hi := max(o.MinCRF, g.CRF-narrowRange), min(o.MaxCRF, g.CRF+narrowRange)
		if g.Speed > 0 {
			s.o.Preset = g.Speed
		}
		crf, r, note, err := s.quality(ctx, lo, hi, g.CRF)
		if err != nil {
			return 0, err
		}
		// Trust it unless it stopped at the top edge (a higher CRF might
		// pass too) or nothing in the range passed.
		if crf >= 0 && (s.targetCRF < hi || hi == o.MaxCRF) {
			j.Speed, j.Settled = s.o.Preset, note
			j.points, j.pointsKey = s.points(), o.pointsKey(s.o.Preset, j.FilmGrain)
			return finish(crf, r, FromNarrowed)
		}
		if s.o.Preset != o.Preset { // its tries were at another speed
			s.o.Preset = o.Preset
			s.drop(-1)
			s.tried, s.trials = map[int]sampleResult{}, 0
		}
	}
	crf, r, note, err := s.quality(ctx, o.MinCRF, o.MaxCRF, SearchStartCRF(j.Info))
	if err != nil {
		return 0, err
	}
	j.Speed, j.Settled = s.o.Preset, note
	j.points, j.pointsKey = s.points(), o.pointsKey(s.o.Preset, j.FilmGrain)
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

// ParseFilmGrain reads a film-grain setting: a level 0-50 or "keep".
func ParseFilmGrain(v string) (int, error) {
	switch v {
	case "keep":
		return FilmGrainKeep, nil
	}
	g, err := strconv.Atoi(v)
	if err != nil || g < 0 || g > 50 {
		return 0, fmt.Errorf("film grain must be 0-50 or keep, not %q", v)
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

// fitsGroup reports whether a file's sample at its batch group's CRF and
// speed can be used as it is: within this file's time budget, at least
// as good as the target (or as where the group settled below it), and
// not much better than the group needed, which would waste bits.
func (s *searcher) fitsGroup(r sampleResult, g groupChoice) bool {
	lower := min(s.o.TargetVMAF, g.VMAF)
	return !s.tooSlow(r) && s.passesFloor(r) && r.vmaf >= lower && r.low >= lower-s.o.LowVMAFMargin &&
		r.vmaf <= max(g.VMAF, s.o.TargetVMAF)+batchSlackVMAF
}
