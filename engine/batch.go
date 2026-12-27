package engine

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"math"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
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
	FromSearch = "search"
	FromBatch  = "batch" // searched from its batch group's CRF and speed
	FromCache  = "cache"
	FromFixed  = "fixed"
	FromRedo   = "redo" // searched again after falling short in the quality check
)

type cacheEntry struct {
	Size     int64  `json:"size"`
	ModTime  int64  `json:"mtime"`
	Settings string `json:"settings"`
	Group    string `json:"group"`
	CRF      int    `json:"crf"` // -1: target not reachable
	Speed    int    `json:"speed"`
	Settled  string `json:"settled,omitempty"`
	// Lost says the search stopped early at a CRF below the target,
	// because even that would lose the comparison (see searcher.loses).
	Lost      bool        `json:"lost,omitempty"`
	TimeRatio float64     `json:"time_ratio,omitempty"`
	Grain     int         `json:"film_grain"`
	VMAF      float64     `json:"vmaf"`
	Percent   float64     `json:"percent"`
	LowVMAF   float64     `json:"low_vmaf"`
	Samples   sampleSizes `json:"samples"`
	// Extra is how many extra samples re-checked a close call; their
	// sizes are in Samples.
	Extra int `json:"extra_samples,omitempty"`
}

type crfCache struct {
	Version int                   `json:"version"`
	Entries map[string]cacheEntry `json:"entries"` // by path relative to Original
	// SpeedCost is the encode time measured per pixel of video at each
	// speed (see speedCost), for picking the starting speed.
	SpeedCost map[string]speedCost `json:"speed_cost,omitempty"`
	// Points keeps every CRF a search measured on each file, by path
	// relative to Original, so a search under other settings (target,
	// floor, budget, close-enough margin) can pick from them and encode
	// only the CRFs it lacks.
	Points map[string]filePoints `json:"points,omitempty"`
	// LastEstimate is the latest estimate, for the next one to compare
	// with.
	LastEstimate *EstimateRecord `json:"last_estimate,omitempty"`
}

// filePoints are the measurements of one file's samples, valid while the
// file and the encoder settings (Encoder) are unchanged.
type filePoints struct {
	Size    int64         `json:"size"`
	ModTime int64         `json:"mtime"`
	Encoder string        `json:"encoder"`
	Points  []samplePoint `json:"points"`
}

// samplePoint is one CRF's sample encodes at one speed: the scores, the
// sizes and the encode time. AllFrames says the scores are from every
// frame, not every 3rd.
type samplePoint struct {
	Speed     int         `json:"speed"`
	CRF       int         `json:"crf"`
	VMAF      float64     `json:"vmaf"`
	LowVMAF   float64     `json:"low_vmaf"`
	AllFrames bool        `json:"all_frames,omitempty"`
	Sizes     sampleSizes `json:"samples"`
	EncodeSec float64     `json:"encode_seconds"`
	// Spread is how far apart the samples' own means were (nil: saved
	// before it was recorded).
	// (Saved as spread2: a "spread" from before it was scaled for the
	// sample count, see meanSpread, isn't reused.)
	Spread *float64 `json:"spread2,omitempty"`
	// StartLag is how far the start sample trailed the others (see
	// startLag); nil when it was measured before that was recorded.
	StartLag *float64 `json:"start_lag,omitempty"`
}

// encoderFingerprint captures the settings that change what a sample
// encode at a given speed and CRF measures: the samples taken and the
// encoder's own settings. The search settings (target, floor, range,
// budget) are left out, so measurements outlive changes to them.
func (o EncodeOptions) encoderFingerprint(grain int, info *MediaInfo) string {
	n, secs := o.samplePlan(info) // the samples this file is measured on
	return fmt.Sprintf("p2 grain=%d kf=%g samples=%dx%g sub=%d", grain, o.KeyframeSeconds, n, secs, searchSubsample) + o.startFingerprint(info) + o.tfFingerprint(grain) + modelFingerprint(info)
}

// modelFingerprint marks portrait 4K results, scored with the 1080p model
// until 0.4.32, so those older ones aren't mixed in.
func modelFingerprint(info *MediaInfo) string {
	if uses4KModel(info) && info.Width <= 2560 {
		return " model=4k"
	}
	return ""
}

// tfFingerprint marks results measured with temporal filtering on. Off
// adds nothing, so results from 0.4.10, when it was always off, still count.
func (o EncodeOptions) tfFingerprint(grain int) string {
	if o.TemporalFilter && grain != FilmGrainKeep {
		return " tf=on"
	}
	return ""
}

// knownPoint returns a saved measurement of j at this speed and CRF,
// preferring one scored on every frame.
func (b *batchState) knownPoint(j *EncodeJob, efp string, speed, crf int) (sampleResult, bool) {
	fp, ok := b.cache.Points[j.Source.Rel]
	if !ok || fp.Encoder != efp || fp.Size != j.Source.Size || fp.ModTime != modTime(j.Source.Path) {
		return sampleResult{}, false
	}
	var best *samplePoint
	for i := range fp.Points {
		p := &fp.Points[i]
		if p.Speed == speed && p.CRF == crf && (best == nil || p.AllFrames && !best.AllFrames) {
			best = p
		}
	}
	if best == nil {
		return sampleResult{}, false
	}
	return best.result(), true
}

func (p samplePoint) result() sampleResult {
	r := sampleResult{vmaf: p.VMAF, low: p.LowVMAF, percent: p.Sizes.percent(), sizes: p.Sizes,
		encodeTime: time.Duration(p.EncodeSec * float64(time.Second)), subsampled: !p.AllFrames}
	if p.Spread != nil {
		r.spread, r.spreadKnown = *p.Spread, true
	}
	if p.StartLag != nil {
		r.startLag, r.startLagKnown = *p.StartLag, true
	}
	return r
}

// recordPoint saves a measurement of j (written with the next save).
func (b *batchState) recordPoint(j *EncodeJob, efp string, speed, crf int, r sampleResult) {
	if b.cache.Points == nil {
		b.cache.Points = map[string]filePoints{}
	}
	mt := modTime(j.Source.Path)
	fp := b.cache.Points[j.Source.Rel]
	if fp.Encoder != efp || fp.Size != j.Source.Size || fp.ModTime != mt {
		fp = filePoints{Size: j.Source.Size, ModTime: mt, Encoder: efp}
	}
	p := samplePoint{Speed: speed, CRF: crf, VMAF: r.vmaf, LowVMAF: r.low, AllFrames: !r.subsampled, Sizes: r.sizes, EncodeSec: r.encodeTime.Seconds()}
	if r.spreadKnown {
		spread := r.spread
		p.Spread = &spread
	}
	if r.startLagKnown {
		lag := r.startLag
		p.StartLag = &lag
	}
	for i, q := range fp.Points {
		if q.Speed == speed && q.CRF == crf && q.AllFrames == p.AllFrames {
			fp.Points[i] = p
			b.cache.Points[j.Source.Rel] = fp
			return
		}
	}
	fp.Points = append(fp.Points, p)
	b.cache.Points[j.Source.Rel] = fp
}

// pointsFor returns the saved measurements of j under these encoder
// settings, or nil.
func (b *batchState) pointsFor(j *EncodeJob, efp string) []samplePoint {
	fp, ok := b.cache.Points[j.Source.Rel]
	if !ok || fp.Encoder != efp || fp.Size != j.Source.Size || fp.ModTime != modTime(j.Source.Path) {
		return nil
	}
	return fp.Points
}

type batchState struct {
	cachePath string
	cache     crfCache
	groups    map[string]*groupChoice
	// hints are the groups' CRFs from earlier runs with other settings:
	// a start for a group none of whose files settled under these.
	hints    map[string]*groupChoice
	grouping *Grouper
	// checks are each group's quality-check results this run, oldest
	// first (see safeMargin).
	checks map[string][]groupCheck
}

// groupCheck is one file's quality-check result: whether its first encode
// passed, and by how much its samples overrated that encode (gap on the
// mean VMAF, lowGap on the worst 5%; 0 if they didn't).
type groupCheck struct {
	firstPassed bool
	gap, lowGap float64
}

// safeAfter and safeWindow: once safeAfter of a group's last safeWindow
// checked files fell short in the quality check, the samples of later
// files of the group must beat the target by the gap seen (see
// safeMargin).
const (
	safeAfter  = 2
	safeWindow = 4
)

// recordCheck remembers a checked file's result for its group.
func (b *batchState) recordCheck(j *EncodeJob) {
	if j.Group == "" || j.CheckedEvery <= 0 {
		return
	}
	if b.checks == nil {
		b.checks = map[string][]groupCheck{}
	}
	b.checks[j.Group] = append(b.checks[j.Group], groupCheck{firstPassed: j.Redos == 0 && !j.CheckShort, gap: j.firstGap, lowGap: j.firstLowGap})
}

// safeMargin is how much a file's samples must beat the target by,
// because its group keeps falling short in the quality check: once
// safeAfter of the group's last safeWindow checked files fell short at
// first, the largest gap between those files' samples and their whole
// file, plus redoGapMargin, on the mean (gap) and on the worst 5%
// (lowGap). Each file still searches its own CRF; only the bar rises.
// 0, 0 means no margin. The file's group is worked out the way
// chooseQuality does, and set on j.
func (b *batchState) safeMargin(j *EncodeJob, root string) (gap, lowGap float64, why string) {
	if len(b.checks) == 0 || j.Info == nil {
		return 0, 0, ""
	}
	group := j.Group
	if group == "" {
		group = b.grouper(root).Key(j.Source, j.Info)
		j.Group = group
	}
	last := b.checks[group]
	if len(last) > safeWindow {
		last = last[len(last)-safeWindow:]
	}
	fails := 0
	for _, c := range last {
		if !c.firstPassed {
			fails++
			gap, lowGap = max(gap, c.gap), max(lowGap, c.lowGap)
		}
	}
	if fails < safeAfter {
		return 0, 0, ""
	}
	gap, lowGap = gap+redoGapMargin, lowGap+redoGapMargin
	return gap, lowGap, fmt.Sprintf("%d of the last %d checked files of this batch group fell short on the whole file, their samples overrating it by up to %.2f (worst 5%%: %.2f): the samples must beat the target by %.2f (worst 5%% by %.2f)",
		fails, len(last), gap-redoGapMargin, lowGap-redoGapMargin, gap, lowGap)
}

// remember records the CRF a group's file settled on, for the rest of
// the group to start from.
func (b *batchState) remember(group, rel string, crf int, lost bool) {
	rememberIn(b.groups, group, rel, crf, lost)
}

func rememberIn(groups map[string]*groupChoice, group, rel string, crf int, lost bool) {
	if crf < 0 || lost {
		return
	}
	g := groups[group]
	if g == nil {
		g = &groupChoice{CRFs: map[string]int{}}
		groups[group] = g
	}
	g.CRFs[rel] = crf
}

// groupStart is where a file of the group starts its search: the
// group's CRFs under these settings, else from earlier runs with other
// settings, other than rel's own (its measurements are reused anyway).
// earlier says which; ok is false when the group has none.
func (b *batchState) groupStart(group, rel string) (g *groupChoice, earlier, ok bool) {
	if g := b.groups[group]; g != nil {
		return g, false, true
	}
	if h := b.hints[group]; h != nil {
		g := &groupChoice{CRFs: map[string]int{}}
		for r, c := range h.CRFs {
			if r != rel {
				g.CRFs[r] = c
			}
		}
		if len(g.CRFs) > 0 {
			return g, true, true
		}
	}
	return nil, false, false
}

func (b *batchState) grouper(root string) *Grouper {
	if b.grouping == nil {
		b.grouping = NewGrouper(root)
	}
	return b.grouping
}

// groupChoice is what the group's files settled on so far, by path, for
// the rest of the group to start from.
type groupChoice struct {
	CRFs map[string]int
}

// start is the median of the group's CRFs (the mean of the middle two,
// rounded, for an even count): one file that needed an unusually high or
// low CRF doesn't move the next file's start, as following the last
// file's CRF did.
func (g *groupChoice) start() int {
	v := make([]int, 0, len(g.CRFs))
	for _, c := range g.CRFs {
		v = append(v, c)
	}
	sort.Ints(v)
	n := len(v)
	if n%2 == 1 {
		return v[n/2]
	}
	return int(math.Round(float64(v[n/2-1]+v[n/2]) / 2))
}

// fingerprint captures every setting that changes the search result.
func (o EncodeOptions) fingerprint() string {
	return fmt.Sprintf("v10 vmaf=%g low=%g crf=%d-%d speed=%d grain=%d kf=%g samples=%dx%g close=%g ratio=%g pergb=%g",
		o.TargetVMAF, o.LowVMAFMargin, o.MinCRF, o.MaxCRF, o.Preset, o.FilmGrain, o.KeyframeSeconds, o.Samples, o.SampleSeconds,
		o.CloseEnoughVMAF, o.MaxEncodeRatio, o.EncodeRatioPerGB) + fmt.Sprintf(" fixed=%v share=%g aim=%g lowclose=%g", o.FixedSpeed, o.MaxSampleShare, o.SearchAim, o.CloseEnoughLow) + o.spreadFingerprint() + o.startMarginFingerprint() + o.maxRaiseFingerprint() + o.sampleEveryFingerprint() + o.landFingerprint() + o.shortFingerprint() + o.startFingerprint(nil) + o.tfFingerprint(o.FilmGrain)
}

// startFingerprint is " start=N" when the file gets a start sample, else
// nothing, so results measured without one still count.
func (o EncodeOptions) startFingerprint(info *MediaInfo) string {
	if info == nil {
		if o.StartSampleSeconds > 0 {
			if o.StartSampleMinMinutes > 0 {
				return fmt.Sprintf(" start=%g from=%gm", o.StartSampleSeconds, o.StartSampleMinMinutes)
			}
			return fmt.Sprintf(" start=%g", o.StartSampleSeconds)
		}
		return ""
	}
	if span, ok := o.startSampleSpan(info); ok {
		return fmt.Sprintf(" start=%g", span[1]-span[0])
	}
	return ""
}

// spreadFingerprint is " spread=N" with a spread margin, else nothing, so
// results found without one still count.
func (o EncodeOptions) spreadFingerprint() string {
	if o.SpreadMargin == 0 {
		return ""
	}
	return fmt.Sprintf(" spread=%g/%d", o.SpreadMargin, spreadBaseSamples)
}

// sampleEveryFingerprint is " every=N" when long files get more samples,
// else nothing, so results found without them still count.
func (o EncodeOptions) sampleEveryFingerprint() string {
	if o.SampleEveryMinutes == 0 {
		return ""
	}
	return fmt.Sprintf(" every=%g", o.SampleEveryMinutes)
}

// landFingerprint is " land=N" when the search may pick a CRF it hasn't
// measured, else nothing, so results found without it still count.
func (o EncodeOptions) landFingerprint() string {
	if o.LandWithin == 0 {
		return ""
	}
	return fmt.Sprintf(" land=%d", o.LandWithin)
}

// shortFingerprint is the short clips' settings, each left out when off, so
// results found without them still count.
func (o EncodeOptions) shortFingerprint() string {
	fp := ""
	if o.ShortClipSeconds > 0 {
		fp += fmt.Sprintf(" short=%g/%g", o.ShortClipSeconds, o.ShortClipMargin)
	}
	if o.WholeCloseEnough > 0 {
		fp += fmt.Sprintf(" wholeclose=%g", o.WholeCloseEnough)
	}
	return fp
}

// maxRaiseFingerprint is " maxraise=N" when the raised bar has a limit,
// else nothing, so results found without one still count.
func (o EncodeOptions) maxRaiseFingerprint() string {
	if o.MaxRaise == 0 || o.SpreadMargin == 0 && o.StartMargin == 0 {
		return ""
	}
	return fmt.Sprintf(" maxraise=%g", o.MaxRaise)
}

// startMarginFingerprint is " startmargin=N" with a start margin and a
// start sample, else nothing, so results found without one still count.
func (o EncodeOptions) startMarginFingerprint() string {
	if o.StartMargin == 0 || o.StartSampleSeconds == 0 {
		return ""
	}
	return fmt.Sprintf(" startmargin=%g", o.StartMargin)
}

func loadBatchState(plan *EncodePlan) *batchState {
	b := &batchState{cachePath: filepath.Join(plan.NewRoot, CacheFile), groups: map[string]*groupChoice{}, hints: map[string]*groupChoice{}}
	if data, err := os.ReadFile(b.cachePath); err == nil {
		_ = json.Unmarshal(data, &b.cache) // a damaged cache is simply rebuilt
	}
	if b.cache.Version != 1 || b.cache.Entries == nil {
		b.cache = crfCache{Version: 1, Entries: map[string]cacheEntry{}}
	}
	if b.cache.SpeedCost == nil {
		b.cache.SpeedCost = map[string]speedCost{}
	}
	// Groups are named after their first file's bits per pixel, so a
	// restart, which no longer sees the files already done, would name
	// them anew and lose their CRFs: the cached groups come first.
	b.grouping = NewGrouper(plan.OriginalRoot)
	rels := make([]string, 0, len(b.cache.Entries))
	for rel := range b.cache.Entries {
		rels = append(rels, rel)
	}
	sort.Strings(rels)
	fp := plan.Options.fingerprint()
	for _, rel := range rels {
		e := b.cache.Entries[rel]
		if e.Group == "" {
			continue
		}
		b.grouping.seed(e.Group)
		if e.Settings == fp {
			b.remember(e.Group, rel, e.CRF, e.Lost)
		} else {
			rememberIn(b.hints, e.Group, rel, e.CRF, e.Lost)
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
		Lost: j.lost, TimeRatio: j.TimeRatio,
	}
	b.cache.Entries[j.Source.Rel] = e
	b.remember(group, j.Source.Rel, crf, j.lost)
	return b.save()
}

// save writes the cache file.
func (b *batchState) save() error {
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

// seed adds the group named key, as Key names groups, so files near its
// bits per pixel join it. Other keys are ignored.
func (g *Grouper) seed(key string) {
	i := strings.LastIndex(key, " · ")
	if i < 0 || !strings.HasSuffix(key, " bpp") {
		return
	}
	bpp, err := strconv.ParseFloat(strings.TrimSuffix(key[i+len(" · "):], " bpp"), 64)
	if err != nil || bpp <= 0 {
		return
	}
	class := key[:i]
	if !slices.Contains(g.anchors[class], bpp) {
		g.anchors[class] = append(g.anchors[class], bpp)
	}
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
//
// redo, if set, searches again after a CRF fell short on the whole file
// (see redoSearch), starting one below it.
func chooseQuality(ctx context.Context, o EncodeOptions, plan *EncodePlan, b *batchState, j *EncodeJob, work string, emit func(EncodeEvent), redo *redoPlan) (int, error) {
	startAt := 0
	if redo != nil {
		startAt = redo.failed - 1
	}
	fp := o.fingerprint()
	group := b.grouper(plan.OriginalRoot).Key(j.Source, j.Info)
	j.Group = group
	if e, ok := b.lookup(j, fp); ok && (!e.Lost || clearLoss(o, j.Source.Size, e.Samples, j.Info)) {
		j.FilmGrain, j.VMAF, j.PredictedPercent, j.CRFFrom = e.Grain, e.VMAF, e.Percent, FromCache
		j.LowVMAF, j.sizes, j.ExtraSamples = e.LowVMAF, e.Samples, e.Extra
		j.Speed, j.Settled, j.lost = e.Speed, e.Settled, e.Lost
		j.TimeRatio = e.TimeRatio
		b.remember(group, j.Source.Rel, e.CRF, e.Lost)
		emit(EncodeEvent{Kind: EncodeSearchNote, Stage: fmt.Sprintf("from the cache: CRF %d at speed %d, found by an earlier run with the same settings", e.CRF, e.Speed)})
		return e.CRF, nil
	}

	// The search starts from the group's CRF when an earlier file of the
	// group settled, else from a CRF suited to the size.
	start, from := SearchStartCRF(j.Info), FromSearch
	why := fmt.Sprintf("start (suits %s)", ResolutionClass(j.Info.Width, j.Info.Height))
	if g, earlier, known := b.groupStart(group, j.Source.Rel); o.Batch && known {
		start, from = g.start(), FromBatch
		why = "start (the CRF its batch group landed on)"
		if len(g.CRFs) > 1 {
			why = fmt.Sprintf("start (the median CRF of the %d files of its batch group so far)", len(g.CRFs))
		}
		if earlier {
			why = fmt.Sprintf("start (the median CRF of the %d files of its batch group under earlier settings)", len(g.CRFs))
		}
	}
	if startAt > 0 {
		start, why = startAt, "start, one below the CRF that fell short"
	}
	// Speed costs measured on earlier files can tell, without a try, that
	// this file would go well over its time budget at the speed asked for.
	// Likewise, that a slower speed fits with room to spare.
	origSpeed := o.Preset
	baseSpeed, baseRatio := o.Preset, 0.0
	if o.MaxEncodeRatio > 0 && !o.FixedSpeed {
		limit := o.EncodeRatioLimit(j.Source.Size)
		for o.Preset < maxAutoSpeed {
			r, ok := b.predictRatio(o.Preset, j.Info)
			if !ok || r <= limit*predictMargin {
				break
			}
			if o.Preset == baseSpeed {
				baseRatio = r
			}
			o.Preset = min(o.Preset+2, maxAutoSpeed)
		}
		for o.Preset == baseSpeed && o.Preset-2 >= minAutoSpeed {
			r, ok := b.predictRatio(o.Preset-2, j.Info)
			if !ok || r > limit/predictMargin {
				break
			}
			o.Preset -= 2
			baseSpeed = o.Preset
		}
	}
	if o.Preset != origSpeed {
		emit(EncodeEvent{Kind: EncodeSearchNote, Stage: speedPredictionNote(origSpeed, o.Preset, baseRatio, o.EncodeRatioLimit(j.Source.Size))})
	}
	efp := o.encoderFingerprint(j.FilmGrain, j.Info)
	s := &searcher{ctx: ctx, o: o, info: j.Info, work: work, grain: j.FilmGrain, emit: emit, tried: map[int]sampleResult{}, why: why,
		loadSamples: func() ([]sample, error) { return extractSamples(ctx, o, j.Source.Path, j.Info, work) },
		known:       func(speed, crf int) (sampleResult, bool) { return b.knownPoint(j, efp, speed, crf) },
		record:      func(speed, crf int, r sampleResult) { b.recordPoint(j, efp, speed, crf, r) },
		keep:        wholeFileSample(o, j.Info), subsample: searchSubsample, fileBytes: j.Source.Size,
		measured: func(speed int, r sampleResult) {
			b.measured(speed, r, j.Info)
			j.SampleEncodeTime += r.encodeTime
		},
		loses: func(r sampleResult) bool { return clearLoss(o, j.Source.Size, r.sizes, j.Info) },
		closeCall: func(r sampleResult) bool {
			return !o.AlwaysEncode && margin(j.Source.Size, r.sizes.predictBytes(j.Source.Size, j.Info.Duration)) <= o.ThresholdPercent+o.callPoints(j.Info)
		},
		baseSpeed: baseSpeed, baseRatio: baseRatio, stages: &j.Stages,
		speedFactor: func(from, to int) (float64, bool) {
			a, okA := b.predictRatio(from, j.Info)
			c, okC := b.predictRatio(to, j.Info)
			if !okA || !okC || a <= 0 {
				return 0, false
			}
			return c / a, true
		}}
	if redo != nil && len(redo.hard) > 0 {
		// Other samples than the usual: nothing saved applies, and
		// nothing is saved.
		s.loadSamples = func() ([]sample, error) { return extractRedoSamples(ctx, o, j.Source.Path, j.Info, work, redo.hard) }
		s.known, s.record = nil, nil
		s.blendSpots = true
		if redo.calibrate != nil {
			s.why = "the CRF that fell short, with the hardest stretches sampled too"
			r, err := s.try(ctx, redo.failed)
			if err == nil && o.RescorePick {
				r, err = s.rescore(ctx, redo.failed)
			}
			if err != nil {
				return 0, err
			}
			s.o.TargetVMAF, s.o.LowVMAFMargin = redo.calibrate(r)
			o.TargetVMAF, o.LowVMAFMargin = s.o.TargetVMAF, s.o.LowVMAFMargin
		}
	}
	crf, r, note, err := s.quality(ctx, o.MinCRF, o.MaxCRF, start)
	j.ReusedTries, j.NewTries = j.ReusedTries+s.reused, j.NewTries+s.ran
	if err != nil {
		return 0, err
	}
	if startAt == 0 { // the first search, not a redo
		j.points = maps.Clone(s.tried)
		j.StartCRF, j.StartFrom, j.StartBytes, j.StartVMAF, j.StartPassed = start, from, 0, 0, false
		if sr, ok := s.tried[start]; ok && sr.sizes.Src > 0 {
			j.StartBytes = sr.sizes.predictBytes(j.Source.Size, j.Info.Duration)
			j.StartVMAF, j.StartPassed = sr.vmaf, s.passes(sr)
		}
	}
	if s.reused > 0 {
		emit(EncodeEvent{Kind: EncodeSearchNote, Stage: fmt.Sprintf("%d of %d tries came from measurements saved by an earlier search; %d encoded now", s.reused, s.reused+s.ran, s.ran)})
	}
	j.Speed, j.Settled, j.lost = s.o.Preset, note, s.lost
	if s.lost {
		j.Settled = joinNotes(note, fmt.Sprintf("search stopped at CRF %d (VMAF %.1f, below the target): even that would lose the comparison", crf, r.vmaf))
	}
	done := s.stepEvent(EncodeSearchDone, crf, r)
	switch {
	case s.lost:
		done.Stage = fmt.Sprintf("stopped: even CRF %d, below VMAF %g, would lose the comparison", crf, o.TargetVMAF)
	case crf < 0:
		done.CRF, done.Stage = -1, fmt.Sprintf("VMAF %g not reached even at CRF %d", o.TargetVMAF, o.MinCRF)
	default:
		done.Stage = fmt.Sprintf("highest CRF reaching VMAF %g, worst 5%% ≥ %g", o.TargetVMAF, o.TargetVMAF-o.LowVMAFMargin)
		var plus []string
		if m := o.shortMargin(j.Info); m > 0 {
			plus = append(plus, fmt.Sprintf("%g for a clip judged on one sample", m))
		}
		if o.SpreadMargin > 0 && r.spread > 0 {
			plus = append(plus, fmt.Sprintf("%g × the samples' spread of %.2f", o.SpreadMargin, r.spread))
		}
		if o.StartMargin > 0 && r.startLag > 0 {
			plus = append(plus, fmt.Sprintf("%g × the %.2f the start sample trails them by", o.StartMargin, r.startLag))
		}
		if len(plus) > 0 {
			limit := ""
			if _, limited := o.raise(r); limited {
				limit = fmt.Sprintf(", limited to %g", o.MaxRaise)
			}
			done.Stage = fmt.Sprintf("highest CRF reaching VMAF %.2f (the target plus %s%s), worst 5%% ≥ %g",
				s.meanBar(r), strings.Join(plus, " and "), limit, o.TargetVMAF-o.LowVMAFMargin)
		}
		if r.predicted {
			done.Stage = "predicted from the CRFs tried, not test-encoded: " + done.Stage
		}
		if crf == o.MaxCRF {
			done.Stage = fmt.Sprintf("the CRF cap (%d); VMAF %g reached", o.MaxCRF, o.TargetVMAF)
		}
	}
	done.Stage = joinNotes(done.Stage, note)
	emit(done)
	if len(r.encodes) == 1 && !s.lost {
		j.reuse = r.encodes[0]
	}
	j.VMAF, j.LowVMAF, j.PredictedPercent, j.CRFFrom = r.vmaf, r.low, r.percent, from
	j.Landed = r.predicted
	j.TimeRatio = encodeRatio(r)
	j.sizes = r.sizes
	if err := b.store(j, fp, group, crf); err != nil {
		return 0, fmt.Errorf("saving the search cache: %w", err)
	}
	return crf, nil
}

// predictMargin is how far over the budget the measured speed costs must
// put a file before its search starts faster without trying the speed
// asked for: costs vary with the content, so a near miss is tried.
const predictMargin = 1.25

// joinNotes joins two notes with "; ", either of which may be empty.
func joinNotes(a, b string) string {
	if a == "" || b == "" {
		return a + b
	}
	return a + "; " + b
}

// clearLoss reports whether AV1 samples of these sizes predict a file
// that clearly loses the comparison (beyond the close-call margin that
// gets re-checked), so a search can stop.
func clearLoss(o EncodeOptions, size int64, sizes sampleSizes, info *MediaInfo) bool {
	if o.AlwaysEncode || sizes.Src <= 0 {
		return false
	}
	p := sizes.predictBytes(size, info.Duration)
	return p > 0 && margin(size, p) < o.ThresholdPercent-o.callPoints(info)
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

// parseOnOff reads on/off, yes/no, true/false or 1/0.
func parseOnOff(v string) (bool, error) {
	switch strings.ToLower(v) {
	case "on", "yes", "true", "1":
		return true, nil
	case "off", "no", "false", "0":
		return false, nil
	}
	return false, fmt.Errorf("must be on or off, not %q", v)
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
// marker (grain=, temporal-filter=) applied.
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
		case "temporal-filter", "temporal_filter", "tf":
			on, err := parseOnOff(v)
			if err != nil {
				return o, fmt.Errorf("%s: temporal-filter %w", BatchMarker, err)
			}
			o.TemporalFilter, o.tfSet = on, true
		default:
			return o, fmt.Errorf("%s: unknown setting %q (only grain= and temporal-filter= are supported)", BatchMarker, k)
		}
	}
	return o, nil
}

// speedCost sums sample encodes at one speed: encode seconds against the
// pixels encoded (width × height × frames), so a file of another size or
// frame rate can be predicted.
type speedCost struct {
	Seconds float64 `json:"seconds"`
	Pixels  float64 `json:"pixels"`
}

// pixelRate is pixels per second of running time.
func pixelRate(info *MediaInfo) float64 {
	return float64(info.Width*info.Height) * info.FrameRate
}

// measured adds a sample encode's time to the speed costs.
func (b *batchState) measured(speed int, r sampleResult, info *MediaInfo) {
	px := pixelRate(info) * r.sizes.Seconds
	if px <= 0 || r.encodeTime <= 0 {
		return
	}
	k := strconv.Itoa(speed)
	c := b.cache.SpeedCost[k]
	c.Seconds += r.encodeTime.Seconds()
	c.Pixels += px
	b.cache.SpeedCost[k] = c
}

// predictRatio is the encode time at speed as a multiple of the running
// time, from the speeds measured so far; ok is false when none were.
func (b *batchState) predictRatio(speed int, info *MediaInfo) (float64, bool) {
	c, ok := b.cache.SpeedCost[strconv.Itoa(speed)]
	if !ok || c.Pixels <= 0 || pixelRate(info) <= 0 {
		return 0, false
	}
	return c.Seconds / c.Pixels * pixelRate(info), true
}

// speedPredictionNote explains a search that starts at another speed
// than the one asked for, because of the speed costs measured on earlier
// files.
func speedPredictionNote(asked, start int, askedRatio, limit float64) string {
	if start > asked {
		return fmt.Sprintf("speed %d → %d before the first try: earlier files predict about %.1f× the running time at speed %d (budget %.3g×)", asked, start, askedRatio, asked, limit)
	}
	return fmt.Sprintf("speed %d → %d before the first try: earlier files predict it fits the %.3g× budget", asked, start, limit)
}
