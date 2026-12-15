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
}

// viewSeconds is the length of the clips saved for watching.
const viewSeconds = 10.0

// EstimateEncode tests one typical file (the median size) of each batch
// group with the quality search, as the encode would, and scales the
// results to the whole folder. The searches are saved in the cache, so
// the encode doesn't repeat them. Nothing is encoded into New.
func EstimateEncode(ctx context.Context, plan *EncodePlan, opts EstimateOptions) (*EncodeEstimate, error) {
	emit := func(e EncodeEvent) {
		opts.SearchLog.Event(e)
		if opts.OnEvent != nil {
			opts.OnEvent(e)
		}
	}
	est := &EncodeEstimate{}
	todo := plan.Queued()
	if len(todo) == 0 {
		return est, nil
	}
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
		if pick.Status != EncodeQueued {
			for _, j := range g {
				est.SkipFiles++
				est.SkipBytes += j.Source.Size
			}
		} else {
			ratio := float64(pick.PredictedBytes) / float64(pick.Source.Size)
			for _, j := range g {
				est.Files++
				est.SourceBytes += j.Source.Size
				est.Bytes += int64(float64(j.Source.Size) * ratio)
				if r, ok := batch.predictRatio(pick.Speed, j.Info); ok {
					est.Time += time.Duration(r * j.Info.Duration * float64(time.Second))
				}
			}
		}
		ev.Kind = EncodeJobFinished
		emit(ev)
	}
	if err := batch.save(); err != nil {
		return nil, fmt.Errorf("saving the search cache: %w", err)
	}
	return est, nil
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
	if len(est.Clips) > 0 {
		fmt.Fprintf(w, "\nClips to watch (%d): %s\n", len(est.Clips), filepath.Dir(est.Clips[0]))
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
