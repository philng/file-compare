package engine

import (
	"context"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// PresetResult is how one preset did on samples of one file.
type PresetResult struct {
	File   string
	Preset EncodePreset
	CRF    int
	// FilmGrain is the film-grain level used.
	FilmGrain int
	// Speed is the SVT-AV1 speed used: the preset's, or faster when the
	// encode would take too long (EncodeOptions.MaxEncodeRatio).
	Speed int
	// Settled explains a result that isn't the plain target CRF.
	Settled string
	// VMAF is the mean score of the encoded samples, LowVMAF the 5th
	// percentile of their frame scores.
	VMAF, LowVMAF float64
	// SampleSeconds and SampleBytes are the length and video size of the
	// original samples, Bytes the size of their AV1 encode.
	SampleSeconds    float64
	SampleBytes      int64
	Bytes            int64
	FileBytes        int64   // the whole source file
	Duration         float64 // of the whole source, seconds
	SearchTime       time.Duration
	SampleEncodeTime time.Duration // one encode of the samples at the chosen CRF
	// WholeFile says the file was short enough to be sampled whole: the
	// search then encodes all of its video, and encode reuses that.
	WholeFile bool
	// Note explains a missing result, e.g. a target that can't be reached.
	Note string
	// Clips are the files saved for watching (PresetCompareOptions.ClipsDir).
	Clips []string
}

// Percent is the AV1 samples' size as a percentage of the original samples.
func (r PresetResult) Percent() float64 {
	if r.SampleBytes == 0 {
		return 0
	}
	return float64(r.Bytes) / float64(r.SampleBytes) * 100
}

// EstimatedBytes predicts the size of the whole encoded file: the source
// file with its video replaced at the samples' bitrate ratio. Audio and
// subtitles are copied, so they stay the same size.
func (r PresetResult) EstimatedBytes() int64 {
	if r.SampleSeconds <= 0 || r.Duration <= 0 {
		return 0
	}
	srcRate := float64(r.SampleBytes) / r.SampleSeconds
	encRate := float64(r.Bytes) / r.SampleSeconds
	est := float64(r.FileBytes) - (srcRate-encRate)*r.Duration
	return int64(max(est, encRate*r.Duration))
}

// EstimatedTime predicts how long `encode` takes for the whole file: the
// quality search plus the samples' encode speed scaled to the full length.
func (r PresetResult) EstimatedTime() time.Duration {
	if r.SampleSeconds <= 0 || r.Duration <= 0 {
		return 0
	}
	if r.WholeFile {
		return r.SearchTime
	}
	return r.SearchTime + time.Duration(float64(r.SampleEncodeTime)*r.Duration/r.SampleSeconds)
}

// Summary describes the result in one line, e.g. "CRF 33, VMAF 95.09,
// about 40% of original (1.2 GB), about 45m to encode", or the note.
func (r PresetResult) Summary() string {
	if r.Note != "" {
		return r.Note
	}
	est := r.EstimatedBytes()
	s := fmt.Sprintf("CRF %d, VMAF %.2f, about %.0f%% of original (%s)", r.CRF, r.VMAF, float64(est)/float64(max(r.FileBytes, 1))*100, HumanSize(est))
	if t := r.EstimatedTime(); t > 0 {
		s += ", about " + RoundDuration(t) + " to encode"
	}
	if r.Settled != "" {
		s += " (" + r.Settled + ")"
	}
	return s
}

// PresetCompareOptions control ComparePresets.
type PresetCompareOptions struct {
	FFmpeg, FFprobe string
	// Presets to try; nil means DefaultComparePresets.
	Presets []EncodePreset
	// Adjust, if set, changes each preset's options before it runs.
	Adjust func(*EncodeOptions)
	// OnResult, if set, is called as each preset finishes on a file.
	OnResult func(PresetResult)
	// OnProgress, if set, reports each step as it runs.
	OnProgress func(PresetProgress)
	// ClipsDir, if set, receives short clips to watch for each file: its
	// darkest and its busiest 10-second scene, as the original and as each
	// preset encodes it. Dark scenes show banding, busy ones grain and
	// detail loss, which VMAF tends to underrate.
	ClipsDir string
	// OriginalRoot, if set, is the Original folder the files are in: the
	// .filecompare-batch settings (grain=) of their folders apply, as in
	// encode.
	OriginalRoot string
}

// PresetProgress reports what ComparePresets is doing on a file.
type PresetProgress struct {
	File   string
	Preset EncodePreset // "" while preparing the file
	// Stage says what is running, e.g. "CRF 33: encoding sample 2 of 4",
	// and Percent how far that one step is (0 to 100).
	Stage   string
	Percent float64
	// Tried is set when a CRF has been scored: CRF, VMAF, LowVMAF and
	// SizePercent (the samples' AV1 size as % of the original's video).
	Tried                      bool
	CRF                        int
	VMAF, LowVMAF, SizePercent float64
	// Done estimates how much of the file is done, 0 to 1.
	Done float64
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
	switch {
	case d < time.Minute:
		return "under a minute left"
	case d < time.Hour:
		return fmt.Sprintf("about %d min left", int(d.Round(time.Minute)/time.Minute))
	default:
		h := int(d / time.Hour)
		return fmt.Sprintf("about %dh %02dm left", h, int((d-time.Duration(h)*time.Hour).Round(time.Minute)/time.Minute))
	}
}

// searchShare is the part of a preset's work on a file that is the
// quality search; the clips to watch are the rest.
const searchShare = 0.95

// viewSeconds is the length of the clips saved for watching.
const viewSeconds = 10.0

// ComparePresets runs each preset's quality search on each file, on the
// same samples spread across the file that `encode` uses, then times an
// encode of the samples at the chosen CRF. It reports VMAF, size and time,
// with estimates for the whole file, so the presets can be judged on your
// own material before a long run.
func ComparePresets(ctx context.Context, files []string, po PresetCompareOptions) ([]PresetResult, error) {
	if po.FFmpeg == "" {
		po.FFmpeg = "ffmpeg"
	}
	if po.FFprobe == "" {
		po.FFprobe = "ffprobe"
	}
	presets := po.Presets
	if len(presets) == 0 {
		presets = DefaultComparePresets
	}
	var all []EncodeOptions
	for _, p := range presets {
		o, err := EncodeOptionsFor(p)
		if err != nil {
			return nil, err
		}
		o.FFmpeg, o.FFprobe = po.FFmpeg, po.FFprobe
		if po.Adjust != nil {
			po.Adjust(&o)
		}
		all = append(all, o)
	}
	if err := CheckTools(ctx, all[0]); err != nil {
		return nil, err
	}
	var results []PresetResult
	for _, f := range files {
		rs, err := comparePresetsOne(ctx, f, presets, all, po)
		results = append(results, rs...)
		if err != nil {
			return results, err
		}
	}
	return results, nil
}

func comparePresetsOne(ctx context.Context, file string, presets []EncodePreset, all []EncodeOptions, po PresetCompareOptions) ([]PresetResult, error) {
	report := func(r PresetResult) {
		if po.OnResult != nil {
			po.OnResult(r)
		}
	}
	info, err := Probe(ctx, po.FFprobe, file)
	if err != nil {
		r := PresetResult{File: file, Note: err.Error()}
		report(r)
		return []PresetResult{r}, nil
	}
	work, err := os.MkdirTemp("", "filecompare-presets-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(work) }()
	st, err := os.Stat(file)
	if err != nil {
		return nil, err
	}
	var scenes []scene
	if po.ClipsDir != "" {
		if po.OnProgress != nil {
			po.OnProgress(PresetProgress{File: file, Stage: "finding the darkest and the busiest scenes"})
		}
		if scenes, err = pickScenes(ctx, po.FFmpeg, file, info, work); err != nil {
			return nil, err
		}
		if err := os.MkdirAll(po.ClipsDir, 0o755); err != nil {
			return nil, err
		}
		for _, sc := range scenes {
			dest := viewClipPath(po.ClipsDir, file, sc.name, "original")
			if err := copyWhole(sc.path, dest); err != nil {
				return nil, err
			}
		}
	}
	var out []PresetResult
	startCRF := -1 // the previous preset's CRF: the next search starts there
	for i, o := range all {
		if po.OriginalRoot != "" {
			if rel := relTo(po.OriginalRoot, file); rel != "" {
				if o, err = applyBatchSettings(o, po.OriginalRoot, rel); err != nil {
					return out, err
				}
			}
		}
		preset := presets[i]
		done := func(frac float64) float64 { return (float64(i) + frac) / float64(len(all)) }
		progress := func(p PresetProgress) {
			if po.OnProgress != nil {
				p.File, p.Preset = file, preset
				po.OnProgress(p)
			}
		}
		r := PresetResult{File: file, Preset: preset, CRF: o.CRF, FilmGrain: o.FilmGrain, FileBytes: st.Size(), Duration: info.Duration}
		// The same spread-out samples the encode's search uses.
		progress(PresetProgress{Stage: "taking samples", Done: done(0)})
		samples, err := extractSamples(ctx, o, file, info, work)
		if err != nil {
			return out, err
		}
		r.SampleSeconds = sampleSeconds(o, info, len(samples))
		r.WholeFile = wholeFileSample(o, info)
		for _, smp := range samples {
			r.SampleBytes += smp.size
		}
		start := time.Now()
		s := &searcher{o: o, info: info, samples: samples, work: work, grain: r.FilmGrain, tried: map[int]sampleResult{}, keep: true, subsample: searchSubsample, fileBytes: st.Size(),
			emit: func(e EncodeEvent) {
				p := PresetProgress{CRF: e.CRF, Done: done(searchShare * e.Done)}
				switch e.Kind {
				case EncodeStage:
					p.Stage, p.Percent = fmt.Sprintf("CRF %d: %s", e.CRF, e.Stage), e.Percent
				case EncodeSearchStep:
					p.Tried, p.VMAF, p.LowVMAF, p.SizePercent = true, e.VMAF, e.LowVMAF, e.Percent
				default:
					return
				}
				progress(p)
			}}
		from := SearchStartCRF(info)
		if startCRF >= 0 {
			from = startCRF
		}
		crf, res, note, err := s.quality(ctx, o.MinCRF, o.MaxCRF, from)
		if err != nil {
			s.drop(-1)
			return out, err
		}
		r.SearchTime = time.Since(start)
		if crf < 0 {
			s.drop(-1)
			r.Note = fmt.Sprintf("VMAF %g not reached (%.1f at CRF %d)", o.TargetVMAF, res.vmaf, o.MinCRF)
			report(r)
			out = append(out, r)
			continue
		}
		s.drop(crf)
		startCRF = s.targetCRF
		r.CRF, r.VMAF, r.LowVMAF, r.Speed, r.Settled = crf, res.vmaf, res.low, s.o.Preset, note
		o.Preset = s.o.Preset // the clips use the speed chosen
		// The search already encoded the samples at this CRF: its size and
		// encode time are those of a clean encode.
		r.Bytes, r.SampleEncodeTime = res.sizes.Enc, res.encodeTime
		for _, smp := range samples {
			_ = os.Remove(smp.path)
		}
		clipsErr := saveClips(ctx, o, info, file, scenes, &r, res, po, func(k int, name string, pct float64) {
			progress(PresetProgress{Stage: "encoding the " + name + " clip to watch", Percent: pct,
				Done: done(searchShare + (1-searchShare)*(float64(k)+pct/100)/float64(len(scenes)))})
		})
		for _, p := range res.encodes {
			_ = os.Remove(p)
		}
		if clipsErr != nil {
			return out, clipsErr
		}
		report(r)
		out = append(out, r)
	}
	return out, nil
}

// saveClips saves each scene to watch as preset r encodes it. It encodes
// each distinct scene once: a scene that is the whole file of a file
// sampled whole is the search's own encode, and the same window chosen as
// both dark and busy is copied.
func saveClips(ctx context.Context, o EncodeOptions, info *MediaInfo, file string, scenes []scene, r *PresetResult, res sampleResult,
	po PresetCompareOptions, progress func(k int, name string, pct float64)) error {
	saved := map[string]string{} // scene path -> clip saved from it
	for k, sc := range scenes {
		dest := viewClipPath(po.ClipsDir, file, sc.name, string(r.Preset))
		switch {
		case saved[sc.path] != "":
			if err := copyWhole(saved[sc.path], dest); err != nil {
				return err
			}
		case sc.whole && r.WholeFile && len(res.encodes) == 1:
			if err := copyWhole(res.encodes[0], dest); err != nil {
				return err
			}
		default:
			args := []string{"-hide_banner", "-nostdin", "-y", "-i", sc.path, "-map", "0:v:0"}
			args = append(args, videoArgs(o, info, r.CRF, r.FilmGrain)...)
			args = append(args, "-an", "-progress", "pipe:1", "-nostats", "-f", "matroska", dest)
			progress(k, sc.name, 0)
			if err := runFFmpeg(ctx, o.FFmpeg, args, progressPercent(sc.seconds, func(pct float64) { progress(k, sc.name, pct) })); err != nil {
				return fmt.Errorf("%s: encoding the %s clip: %w", file, sc.name, err)
			}
		}
		saved[sc.path] = dest
		r.Clips = append(r.Clips, dest)
	}
	return nil
}

type scene struct {
	name    string // "dark", "busy", or "dark+busy" when one scene is both
	path    string
	seconds float64
	whole   bool // the whole video stream, not a window of it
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

// viewClipPath names a saved clip, e.g. "film-dark-small.mkv".
// sampleSeconds is the total length of the samples extractSamples took.
func sampleSeconds(o EncodeOptions, info *MediaInfo, n int) float64 {
	if n == 1 && (info.Duration <= 0 || info.Duration < float64(o.Samples)*o.SampleSeconds*2) {
		return info.Duration // the whole file
	}
	return float64(n) * o.SampleSeconds
}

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
