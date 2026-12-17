package engine

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
)

// ClipsFolder is where an estimate saves its clips to watch, inside New.
// Scans skip it, so the clips are never compared or encoded.
const ClipsFolder = "filecompare-clips"

// EstimateOptions control EstimateEncode.
type EstimateOptions struct {
	// Clips saves the darkest and the busiest 10 seconds of each tested
	// file into New/ClipsFolder, as the original and as the AV1 encode,
	// to watch on a TV: VMAF is least reliable there.
	Clips   bool
	OnEvent func(EncodeEvent)
	// SearchLog, if set, gets every tested file's search table and result.
	SearchLog *SearchLog
	// Version goes on the run's telemetry record (see TelemetryFile).
	Version string
}

// EncodeEstimate predicts a whole run from one tested file per batch
// group.
type EncodeEstimate struct {
	Groups int
	// Tested are the files searched, one per group.
	Tested []*EncodeJob
	// Encode: the files predicted to be encoded, their size, the AV1 size
	// and the encoding time (not counting the searches).
	Files       int
	SourceBytes int64
	Bytes       int64
	Time        time.Duration
	// Skip: the files predicted to be skipped (too small or lean, out of
	// reach of the target, or losing the comparison).
	SkipFiles int
	SkipBytes int64
	Clips     []string
	// Mode is the settings the estimate ran with (EncodeOptions.Mode).
	Mode string
	// Reused and Ran count the CRFs the searches took from saved
	// measurements and the ones they encoded.
	Reused, Ran int
	// Previous is the estimate before this one in the same New folder,
	// if any, for a before/after comparison.
	Previous *EstimateRecord
	// WhatIf predicts the folder at other VMAF targets from the
	// measurements saved so far, without encoding anything.
	WhatIf []WhatIfRow
	// Predictions are the files predicted to be encoded, in the plan's
	// order, each with its AV1 size and encoding time (Seconds 0: no
	// speed measured yet to predict it from).
	Predictions []FilePrediction
	// groupBytes and groupFiles are each tested file's group's size and
	// file count, in Tested's order.
	groupBytes []int64
	groupFiles []int
}

// EstimateRecord is what an estimate keeps for the next one to compare
// with.
type EstimateRecord struct {
	When        time.Time        `json:"when"`
	Mode        string           `json:"mode"`
	Files       int              `json:"files"`
	SourceBytes int64            `json:"source_bytes"`
	Bytes       int64            `json:"bytes"`
	TimeSec     float64          `json:"time_seconds"`
	SkipFiles   int              `json:"skip_files"`
	Tested      []TestedEstimate `json:"tested"`
}

// TestedEstimate is one tested file's pick in an EstimateRecord.
type TestedEstimate struct {
	Rel   string  `json:"rel"`
	CRF   int     `json:"crf"`
	Speed int     `json:"speed"`
	VMAF  float64 `json:"vmaf"`
	Bytes int64   `json:"bytes"`
	Skip  bool    `json:"skip,omitempty"`
}

// WhatIfRow is the folder predicted at another VMAF target (with the same
// worst-5% margin), from the saved measurements at each tested file's
// speed: the highest measured CRF that passes. Missing counts the groups
// with no measured CRF passing that target (a new estimate would test
// them); Bytes leaves them out, and Groups is how many were counted.
// Open counts the groups whose passing CRF has no failing CRF measured
// above it: a search could go higher there, so Bytes may be high.
type WhatIfRow struct {
	Target, Floor float64
	Groups        int
	Missing       int
	Open          int
	SourceBytes   int64
	Bytes         int64
	Current       bool
}

// viewSeconds is the length of the clips saved for watching.
const viewSeconds = 10.0

// EstimateEncode tests one typical file (the median size) of each batch
// group with the quality search, as the encode would, and scales the
// results to the whole folder. The searches are saved in the cache, so
// the encode doesn't repeat them. Nothing is encoded into New.
func EstimateEncode(ctx context.Context, plan *EncodePlan, opts EstimateOptions) (_ *EncodeEstimate, runErr error) {
	var tel *telemetryLog
	emit := func(e EncodeEvent) {
		opts.SearchLog.Event(e)
		tel.event(e)
		if opts.OnEvent != nil {
			opts.OnEvent(e)
		}
	}
	est := &EncodeEstimate{}
	todo := plan.Queued()
	if len(todo) == 0 {
		return est, nil
	}
	tel = openTelemetry(ctx, plan.NewRoot, "estimate", opts.Version, plan.Options.FFmpeg, time.Now())
	defer func() { tel.run(plan.Options, opts.Version, est.Tested, est.Tested, ctx, runErr) }()
	pred := &EstimateTelemetry{}
	if err := CheckTools(ctx, plan.Options); err != nil {
		return nil, err
	}
	batch := loadBatchState(plan)
	grouper := NewGrouper(plan.OriginalRoot)
	var keys []string
	groups := map[string][]*EncodeJob{}
	for _, j := range todo {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if _, err := prepareJob(ctx, plan, j); err != nil {
			j.Status, j.Note = EncodeFailed, err.Error()
			continue
		}
		if j.Status == EncodeSkipped {
			est.SkipFiles++
			est.SkipBytes += j.Source.Size
			continue
		}
		k := grouper.Key(j.Source, j.Info)
		if groups[k] == nil {
			keys = append(keys, k)
		}
		groups[k] = append(groups[k], j)
	}
	est.Groups = len(keys)
	for i, k := range keys {
		g := groups[k]
		bySize := append([]*EncodeJob(nil), g...)
		sort.SliceStable(bySize, func(a, b int) bool { return bySize[a].Source.Size < bySize[b].Source.Size })
		pick := bySize[(len(bySize)-1)/2]
		ev := EncodeEvent{Index: i + 1, Total: len(keys), Job: pick}
		ev.Kind = EncodeJobStarted
		started := ev
		started.Tested = TestedFileLine(pick)
		emit(started)
		var gBytes int64
		for _, j := range g {
			gBytes += j.Source.Size
		}
		est.groupBytes, est.groupFiles = append(est.groupBytes, gBytes), append(est.groupFiles, len(g))
		err := encodeOne(ctx, plan, batch, pick, nil, func(e EncodeEvent) {
			e.Index, e.Total, e.Job = ev.Index, ev.Total, pick
			emit(e)
		}, func(j *EncodeJob) error {
			if !opts.Clips {
				return nil
			}
			clips, err := saveClips(ctx, plan, j, func(stage string, pct float64) {
				emit(EncodeEvent{Kind: EncodeStage, Index: ev.Index, Total: ev.Total, Job: j, CRF: j.CRF, Stage: stage, Percent: pct})
			})
			est.Clips = append(est.Clips, clips...)
			return err
		})
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		if err != nil {
			pick.Status, pick.Note = EncodeFailed, err.Error()
		}
		est.Tested = append(est.Tested, pick)
		est.Reused, est.Ran = est.Reused+pick.ReusedTries, est.Ran+pick.NewTries
		if pick.Status != EncodeQueued {
			for _, j := range g {
				est.SkipFiles++
				est.SkipBytes += j.Source.Size
			}
		} else {
			ratio := float64(pick.PredictedBytes) / float64(pick.Source.Size)
			for _, j := range g {
				p := FilePrediction{Rel: j.Source.Rel, Group: k, SourceBytes: j.Source.Size,
					Bytes: int64(float64(j.Source.Size) * ratio), Tested: j == pick}
				est.Files++
				est.SourceBytes += j.Source.Size
				est.Bytes += p.Bytes
				if r, ok := batch.predictRatio(pick.Speed, j.Info); ok {
					p.Seconds = r * j.Info.Duration
					est.Time += time.Duration(p.Seconds * float64(time.Second))
				}
				pred.Predictions = append(pred.Predictions, p)
			}
		}
		ev.Kind = EncodeJobFinished
		emit(ev)
	}
	// The plan's order (by group above), so a per-file list reads like
	// the plan's.
	order := map[string]int{}
	for i, j := range todo {
		order[j.Source.Rel] = i
	}
	sort.SliceStable(pred.Predictions, func(a, b int) bool {
		return order[pred.Predictions[a].Rel] < order[pred.Predictions[b].Rel]
	})
	est.Predictions = pred.Predictions
	est.Mode = plan.Options.Mode()
	pred.Mode, pred.Groups, pred.Files, pred.SourceBytes, pred.Bytes = est.Mode, est.Groups, est.Files, est.SourceBytes, est.Bytes
	pred.TimeSec, pred.SkipFiles, pred.SkipBytes = est.Time.Seconds(), est.SkipFiles, est.SkipBytes
	tel.write(TelemetryRecord{Kind: "estimate", Estimate: pred})
	est.WhatIf = whatIf(plan.Options, batch, est)
	est.Previous = batch.cache.LastEstimate
	batch.cache.LastEstimate = est.record(time.Now())
	if err := batch.save(); err != nil {
		return nil, fmt.Errorf("saving the search cache: %w", err)
	}
	return est, nil
}

// record is what the next estimate compares with.
func (est *EncodeEstimate) record(when time.Time) *EstimateRecord {
	r := &EstimateRecord{When: when, Mode: est.Mode, Files: est.Files, SourceBytes: est.SourceBytes, Bytes: est.Bytes,
		TimeSec: est.Time.Seconds(), SkipFiles: est.SkipFiles}
	for _, j := range est.Tested {
		r.Tested = append(r.Tested, TestedEstimate{Rel: j.Source.Rel, CRF: j.CRF, Speed: j.Speed, VMAF: j.VMAF, Bytes: j.PredictedBytes, Skip: j.Status != EncodeQueued})
	}
	return r
}

// whatIfSteps are the targets the what-if table shows, around the one
// asked for.
var whatIfSteps = []float64{-1, -0.5, 0, 0.5, 1}

// whatIf predicts the folder at targets around o.TargetVMAF from the
// measurements saved for the tested files, at the speed each settled on.
func whatIf(o EncodeOptions, b *batchState, est *EncodeEstimate) []WhatIfRow {
	if o.TargetVMAF <= 0 {
		return nil
	}
	var rows []WhatIfRow
	for _, d := range whatIfSteps {
		row := WhatIfRow{Target: o.TargetVMAF + d, Floor: o.TargetVMAF + d - o.LowVMAFMargin, Current: d == 0}
		if row.Target > 100 {
			continue
		}
		for i, j := range est.Tested {
			if j.Info == nil || j.Status == EncodeFailed || j.Status == EncodeCancelled {
				continue
			}
			row.Groups++
			best, failAbove := -1, -1
			var sizes sampleSizes
			oj := o
			oj.TemporalFilter = j.TemporalFilter
			points := b.pointsFor(j, oj.encoderFingerprint(j.FilmGrain, j.Info))
			for _, p := range points {
				if p.Speed != j.Speed || p.CRF < o.MinCRF || p.CRF > o.MaxCRF || p.VMAF < row.Target || p.LowVMAF < row.Floor {
					continue
				}
				if p.CRF > best || p.CRF == best && p.AllFrames {
					best, sizes = p.CRF, p.Sizes
				}
			}
			if best < 0 {
				row.Missing++
				continue
			}
			for _, p := range points {
				if p.Speed == j.Speed && p.CRF > best && (p.VMAF < row.Target || p.LowVMAF < row.Floor) && (failAbove < 0 || p.CRF < failAbove) {
					failAbove = p.CRF
				}
			}
			// The current target's pick is the search's own (close enough
			// may have stopped it short of the highest passing CRF).
			if !row.Current && best < o.MaxCRF && (failAbove < 0 || failAbove > best+1) {
				row.Open++
			}
			ratio := float64(sizes.predictBytes(j.Source.Size, j.Info.Duration)) / float64(max(j.Source.Size, 1))
			row.SourceBytes += est.groupBytes[i]
			row.Bytes += int64(float64(est.groupBytes[i]) * ratio)
		}
		rows = append(rows, row)
	}
	return rows
}

// WriteEstimate prints an estimate, e.g. for the dry run: the totals,
// then a table of the tested files. st colours it (nil: plain).
func WriteEstimate(w io.Writer, est *EncodeEstimate, st Styler) {
	fmt.Fprintf(w, "%s\n", st.apply(ColHeader, fmt.Sprintf("Estimate for the whole folder, from %d tested file(s), one per batch group", len(est.Tested)), false, false))
	if est.Files > 0 {
		fmt.Fprintf(w, "  %-7s %s  %s -> about %s  %s  %s of encoding\n", "Encode", st.apply(ColFile, fmt.Sprintf("%d files", est.Files), false, false),
			HumanSize(est.SourceBytes), st.apply(ColSize, HumanSize(est.Bytes), false, false),
			st.apply(ColPct, fmt.Sprintf("(%.0f%% smaller)", 100-float64(est.Bytes)/float64(max(est.SourceBytes, 1))*100), false, false),
			st.apply(ColTime, AboutDuration(est.Time), false, false))
	} else {
		fmt.Fprintf(w, "  %-7s %s\n", "Encode", st.apply(ColNote, "nothing predicted to be worth encoding", false, true))
	}
	if est.SkipFiles > 0 {
		fmt.Fprintf(w, "  %-7s %s  %s  %s\n", "Skip", st.apply(ColFile, fmt.Sprintf("%d files", est.SkipFiles), false, true), HumanSize(est.SkipBytes),
			st.apply(ColNote, "too small or lean, out of reach of the target, or not worth encoding", false, true))
	}
	if len(est.Tested) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, EstimateTableHeader(st))
		for _, j := range est.Tested {
			fmt.Fprintln(w, EstimateRow(j, st))
		}
	}
	if est.Reused > 0 {
		fmt.Fprintf(w, "\n%s\n", st.apply(ColNote, fmt.Sprintf("%d of %d CRF tries came from measurements saved by earlier searches; %d encoded now", est.Reused, est.Reused+est.Ran, est.Ran), false, false))
	}
	writePerFile(w, est, st)
	writeWhatIf(w, est, st)
	writeComparison(w, est, st)
	if len(est.Clips) > 0 {
		fmt.Fprintf(w, "\nClips to watch (%d): %s\n", len(est.Clips), filepath.Dir(est.Clips[0]))
	}
}

// FileTime is the estimated encoding time of the file at rel (relative
// to Original), from the estimate's per-file predictions. ok is false for
// a file the estimate has no time for: skipped, not in the plan, or no
// speed measured yet to predict it from.
func (est *EncodeEstimate) FileTime(rel string) (d time.Duration, ok bool) {
	if est == nil {
		return 0, false
	}
	for _, p := range est.Predictions {
		if p.Rel == rel {
			return p.Duration()
		}
	}
	return 0, false
}

// Duration is the predicted encoding time; ok is false when there is
// none.
func (p FilePrediction) Duration() (time.Duration, bool) {
	if p.Seconds <= 0 {
		return 0, false
	}
	return time.Duration(p.Seconds * float64(time.Second)), true
}

// EstimatedTimeText is a per-file estimated time for a column, e.g.
// "~3h 20m", "~12 min", "<1 min", or "–" when there is none.
func EstimatedTimeText(d time.Duration, ok bool) string {
	switch {
	case !ok:
		return "–"
	case d < time.Minute:
		return "<1 min"
	default:
		return "~" + DurationText(d)
	}
}

// writePerFile prints each file the estimate would encode with its
// estimated encoding time and AV1 size.
func writePerFile(w io.Writer, est *EncodeEstimate, st Styler) {
	if len(est.Predictions) == 0 {
		return
	}
	fmt.Fprintf(w, "\n%s\n", st.apply(ColHeader, "Per file: estimated encoding time and AV1 size (not counting the searches)", false, false))
	fmt.Fprintln(w, st.apply(ColHeader, fmt.Sprintf("  %8s%s%10s%s%10s%s%s", "time", gap, "size", gap, "AV1 size", gap, "file"), false, false))
	missing := 0
	for _, p := range est.Predictions {
		d, ok := p.Duration()
		if !ok {
			missing++
		}
		fmt.Fprintf(w, "  %s%s%10s%s%s%s%s\n", st.apply(ColTime, fmt.Sprintf("%8s", EstimatedTimeText(d, ok)), false, !ok), gap,
			HumanSize(p.SourceBytes), gap, st.apply(ColSize, fmt.Sprintf("%10s", HumanSize(p.Bytes)), false, false), gap,
			st.apply(ColFile, filepath.ToSlash(p.Rel), p.Tested, false))
	}
	if missing > 0 {
		fmt.Fprintf(w, "%s\n", st.apply(ColNote, fmt.Sprintf("  – no time yet for %d file(s): no encode measured at their speed", missing), false, true))
	}
}

// writeWhatIf prints the what-if table: the folder at other targets.
func writeWhatIf(w io.Writer, est *EncodeEstimate, st Styler) {
	if len(est.WhatIf) == 0 {
		return
	}
	fmt.Fprintf(w, "\n%s\n", st.apply(ColHeader, "Other targets, from the measurements so far (nothing encoded)", false, false))
	fmt.Fprintln(w, st.apply(ColHeader, fmt.Sprintf("  %6s%s%8s%s%10s%s%6s%s%s", "target", gap, "worst 5%", gap, "size", gap, "size %", gap, "note"), false, false))
	for _, r := range est.WhatIf {
		size, pct := "–", "–"
		if r.SourceBytes > 0 {
			size, pct = HumanSize(r.Bytes), fmt.Sprintf("%.0f%%", float64(r.Bytes)/float64(r.SourceBytes)*100)
		}
		var notes []string
		if r.Current {
			notes = append(notes, "this estimate's target")
		}
		if r.Missing > 0 {
			notes = append(notes, fmt.Sprintf("%d of %d group(s) not measured that high: run an estimate at this target", r.Missing, r.Groups))
		}
		if r.Open > 0 {
			notes = append(notes, fmt.Sprintf("could be smaller: %d group(s) not measured at higher CRFs", r.Open))
		}
		line := fmt.Sprintf("  %6s%s%8s%s%s%s%s", strconv.FormatFloat(r.Target, 'f', -1, 64), gap, "≥ "+strconv.FormatFloat(r.Floor, 'f', -1, 64), gap,
			st.apply(ColSize, fmt.Sprintf("%10s", size), r.Current, false), gap, st.apply(ColPct, fmt.Sprintf("%6s", pct), r.Current, false))
		if len(notes) > 0 {
			line += gap + st.apply(ColNote, strings.Join(notes, "; "), r.Current, r.Missing > 0)
		}
		fmt.Fprintln(w, line)
	}
}

// writeComparison prints how this estimate differs from the one before.
func writeComparison(w io.Writer, est *EncodeEstimate, st Styler) {
	p := est.Previous
	if p == nil {
		return
	}
	fmt.Fprintf(w, "\n%s\n", st.apply(ColHeader, "Compared with the estimate of "+p.When.Local().Format("2006-01-02 15:04"), false, false))
	if p.Mode != est.Mode {
		fmt.Fprintf(w, "  %-7s%s\n  %-7s%s\n", "before", st.apply(ColNote, p.Mode, false, false), "now", est.Mode)
	} else {
		fmt.Fprintf(w, "  %s\n", st.apply(ColNote, "same settings", false, false))
	}
	change := func(a, b int64) string {
		if a <= 0 {
			return ""
		}
		return fmt.Sprintf("  (%+.0f%%)", (float64(b)/float64(a)-1)*100)
	}
	fmt.Fprintf(w, "  %-7s%s -> %s%s\n", "size", HumanSize(p.Bytes), st.apply(ColSize, HumanSize(est.Bytes), false, false), change(p.Bytes, est.Bytes))
	fmt.Fprintf(w, "  %-7s%s -> %s%s\n", "time", AboutDuration(time.Duration(p.TimeSec*float64(time.Second))), st.apply(ColTime, AboutDuration(est.Time), false, false),
		change(int64(p.TimeSec), int64(est.Time.Seconds())))
	fmt.Fprintf(w, "  %-7s%d -> %d to encode, %d -> %d skipped\n", "files", p.Files, est.Files, p.SkipFiles, est.SkipFiles)
	before := map[string]TestedEstimate{}
	for _, t := range p.Tested {
		before[t.Rel] = t
	}
	for _, j := range est.Tested {
		b, ok := before[j.Source.Rel]
		if !ok {
			continue
		}
		now := "skip"
		if j.Status == EncodeQueued {
			now = fmt.Sprintf("CRF %d at speed %d, %s", j.CRF, j.Speed, HumanSize(j.PredictedBytes))
		}
		was := "skip"
		if !b.Skip {
			was = fmt.Sprintf("CRF %d at speed %d, %s", b.CRF, b.Speed, HumanSize(b.Bytes))
		}
		if was != now {
			fmt.Fprintf(w, "  %s: %s -> %s\n", st.apply(ColFile, j.Source.Rel, false, false), was, now)
		}
	}
}

// AboutDuration is a rough duration, e.g. "about 3h 20m", "about 12 min"
// or "under a minute".
func AboutDuration(d time.Duration) string {
	if d < time.Minute {
		return "under a minute"
	}
	return "about " + DurationText(d)
}

// DurationText is a rough duration, e.g. "3h 20m" or "12 min".
func DurationText(d time.Duration) string {
	switch {
	case d < time.Minute:
		return "under a minute"
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Round(time.Minute)/time.Minute))
	default:
		h := int(d / time.Hour)
		return fmt.Sprintf("%dh %02dm", h, int((d-time.Duration(h)*time.Hour).Round(time.Minute)/time.Minute))
	}
}

// saveClips saves the darkest and the busiest scene of a tested file into
// New/ClipsFolder, as the original and as encoded at its chosen CRF and
// speed, e.g. "film-dark-original.mkv" and "film-dark-av1.mkv". A file
// short enough to be watched whole and sampled whole takes the search's
// encode (j.reuse) instead of encoding it again.
func saveClips(ctx context.Context, plan *EncodePlan, j *EncodeJob, progress func(stage string, pct float64)) ([]string, error) {
	o, err := applyBatchSettings(plan.Options, plan.OriginalRoot, j.Source.Rel)
	if err != nil {
		return nil, err
	}
	o = o.for4K(j.Info)
	o.Preset = j.Speed
	work, err := os.MkdirTemp("", "filecompare-clips-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(work) }()
	progress("finding the darkest and the busiest scenes", 0)
	scenes, err := pickScenes(ctx, o.FFmpeg, j.Source.Path, j.Info, work)
	if err != nil {
		return nil, err
	}
	dir := filepath.Join(plan.NewRoot, ClipsFolder)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	var out []string
	for _, sc := range scenes {
		orig := viewClipPath(dir, j.Source.Path, sc.name, "original")
		if err := copyWhole(sc.path, orig); err != nil {
			return nil, err
		}
		enc := viewClipPath(dir, j.Source.Path, sc.name, "av1")
		if sc.whole && j.reuse != "" {
			if err := copyWhole(j.reuse, enc); err != nil {
				return nil, err
			}
			out = append(out, orig, enc)
			continue
		}
		args := []string{"-hide_banner", "-nostdin", "-y", "-i", sc.path, "-map", "0:v:0"}
		args = append(args, videoArgs(o, j.Info, j.CRF, j.FilmGrain)...)
		args = append(args, "-an", "-progress", "pipe:1", "-nostats", "-f", "matroska", enc)
		stage := "encoding the " + sc.name + " clip to watch"
		progress(stage, 0)
		if err := runFFmpeg(ctx, o.FFmpeg, args, progressPercent(sc.seconds, func(pct float64) { progress(stage, pct) })); err != nil {
			return nil, fmt.Errorf("%s: encoding the %s clip: %w", j.Name(), sc.name, err)
		}
		out = append(out, orig, enc)
	}
	return out, nil
}

type scene struct {
	name    string // "dark", "busy", or "dark+busy" when one scene is both
	path    string
	seconds float64
	whole   bool // the whole file
}

// pickScenes copies ten 10-second windows spread over the file and keeps
// the darkest (lowest average luma) and the busiest (most bytes, i.e. the
// hardest to compress). When one window is both, or a short file gives a
// single window, it is returned once as "dark+busy".
func pickScenes(ctx context.Context, ffmpeg, src string, info *MediaInfo, work string) ([]scene, error) {
	const windows = 10
	n := windows
	if info.Duration < 2*viewSeconds*windows {
		n = max(1, int(info.Duration/(2*viewSeconds)))
	}
	type win struct {
		path   string
		size   int64
		bright float64
	}
	// A file not much longer than a clip is watched whole.
	whole := info.Duration < 1.5*viewSeconds
	secs := viewSeconds
	if whole {
		secs = info.Duration
	}
	var all []win
	for i := 0; i < n; i++ {
		p := filepath.Join(work, fmt.Sprintf("scene%d.mkv", i))
		args := []string{"-hide_banner", "-nostdin", "-y"}
		if !whole {
			start := info.Duration*(float64(i)+0.5)/float64(n) - viewSeconds/2
			args = append(args, "-ss", strconv.FormatFloat(max(0, start), 'f', 3, 64), "-t", strconv.FormatFloat(viewSeconds, 'f', 3, 64))
		}
		args = append(args, "-i", src, "-map", fmt.Sprintf("0:v:%d", info.VideoIndex), "-c:v", "copy", "-an", "-sn", "-dn", "-f", "matroska", p)
		if err := runFFmpeg(ctx, ffmpeg, args, nil); err != nil {
			return nil, fmt.Errorf("taking a scene: %w", err)
		}
		st, err := os.Stat(p)
		if err != nil {
			return nil, err
		}
		var stderr strings.Builder
		if err := runFFmpegCapture(ctx, ffmpeg, []string{"-hide_banner", "-nostdin", "-i", p,
			"-vf", "signalstats,metadata=print:key=lavfi.signalstats.YAVG", "-f", "null", "-"}, nil, &stderr); err != nil {
			return nil, fmt.Errorf("measuring brightness: %w", err)
		}
		var vals []float64
		for _, m := range yavgRe.FindAllStringSubmatch(stderr.String(), -1) {
			if v, err := strconv.ParseFloat(m[1], 64); err == nil {
				vals = append(vals, v)
			}
		}
		all = append(all, win{path: p, size: st.Size(), bright: mean(vals)})
	}
	dark, busy := all[0], all[0]
	for _, w := range all[1:] {
		if w.bright < dark.bright {
			dark = w
		}
		if w.size > busy.size {
			busy = w
		}
	}
	if dark.path == busy.path {
		// One scene is both: it's the hardest case anyway, so it is saved
		// (and encoded) once, named for both.
		return []scene{{"dark+busy", dark.path, secs, whole}}, nil
	}
	return []scene{{"dark", dark.path, secs, whole}, {"busy", busy.path, secs, whole}}, nil
}

var yavgRe = regexp.MustCompile(`lavfi\.signalstats\.YAVG=([0-9.]+)`)

// viewClipPath names a saved clip, e.g. "film-dark-av1.mkv".
func viewClipPath(dir, file, sceneName, variant string) string {
	base := strings.TrimSuffix(filepath.Base(file), filepath.Ext(file))
	return filepath.Join(dir, fmt.Sprintf("%s-%s-%s.mkv", base, sceneName, variant))
}

func copyWhole(src, dest string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	out, err := os.Create(dest)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		_ = out.Close()
		return err
	}
	return out.Close()
}

// Remaining estimates the time left of work that is done (0 to 1) after
// elapsed, assuming the rest goes at the same pace. ok is false until
// there is enough to go on.
func Remaining(elapsed time.Duration, done float64) (left time.Duration, ok bool) {
	if done < 0.02 || done > 1 || elapsed < 5*time.Second {
		return 0, false
	}
	return time.Duration(float64(elapsed) * (1 - done) / done), true
}

// LeftText describes a Remaining estimate, e.g. "about 12 min left".
func LeftText(d time.Duration) string {
	if d < time.Minute {
		return "under a minute left"
	}
	return "about " + DurationText(d) + " left"
}
