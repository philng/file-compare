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
	return r.SearchTime + time.Duration(float64(r.SampleEncodeTime)*r.Duration/r.SampleSeconds)
}

// PresetCompareOptions control ComparePresets.
type PresetCompareOptions struct {
	FFmpeg, FFprobe string
	// Presets to try; nil means all of EncodePresets.
	Presets []EncodePreset
	// OnResult, if set, is called as each preset finishes on a file.
	OnResult func(PresetResult)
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
		presets = EncodePresets
	}
	var all []EncodeOptions
	for _, p := range presets {
		o, err := EncodeOptionsFor(p)
		if err != nil {
			return nil, err
		}
		o.FFmpeg, o.FFprobe = po.FFmpeg, po.FFprobe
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
	for i, o := range all {
		if po.OriginalRoot != "" {
			if rel := relTo(po.OriginalRoot, file); rel != "" {
				if o, err = applyBatchSettings(o, po.OriginalRoot, rel); err != nil {
					return out, err
				}
			}
		}
		r := PresetResult{File: file, Preset: presets[i], CRF: o.CRF, FilmGrain: o.FilmGrain, FileBytes: st.Size(), Duration: info.Duration}
		// The same spread-out samples the encode's search uses.
		samples, err := extractSamples(ctx, o, file, info, work)
		if err != nil {
			return out, err
		}
		r.SampleSeconds = sampleSeconds(o, info, len(samples))
		for _, smp := range samples {
			r.SampleBytes += smp.size
		}
		start := time.Now()
		s := &searcher{o: o, info: info, samples: samples, work: work, grain: r.FilmGrain, emit: func(EncodeEvent) {}, tried: map[int]sampleResult{}}
		crf, res, err := s.search(ctx, o.MinCRF, o.MaxCRF, o.CRF)
		if err != nil {
			return out, err
		}
		r.SearchTime = time.Since(start)
		if crf < 0 {
			r.Note = fmt.Sprintf("VMAF %g not reached (%.1f at CRF %d)", o.TargetVMAF, res.vmaf, o.MinCRF)
			report(r)
			out = append(out, r)
			continue
		}
		r.CRF, r.VMAF, r.LowVMAF = crf, res.vmaf, res.low

		// Time a clean encode of the samples at the chosen CRF.
		start = time.Now()
		for k, smp := range samples {
			enc := filepath.Join(work, fmt.Sprintf("final-%s-%d.mkv", presets[i], k))
			args := []string{"-hide_banner", "-nostdin", "-y", "-i", smp.path, "-map", "0:v:0"}
			args = append(args, videoArgs(o, info, r.CRF, r.FilmGrain)...)
			args = append(args, "-an", "-f", "matroska", enc)
			if err := runFFmpeg(ctx, o.FFmpeg, args, nil); err != nil {
				return out, fmt.Errorf("%s: encoding a sample: %w", file, err)
			}
			est, err := os.Stat(enc)
			if err != nil {
				return out, err
			}
			r.Bytes += est.Size()
			_ = os.Remove(enc)
		}
		r.SampleEncodeTime = time.Since(start)
		for _, smp := range samples {
			_ = os.Remove(smp.path)
		}
		for _, sc := range scenes {
			dest := viewClipPath(po.ClipsDir, file, sc.name, string(presets[i]))
			args := []string{"-hide_banner", "-nostdin", "-y", "-i", sc.path, "-map", "0:v:0"}
			args = append(args, videoArgs(o, info, r.CRF, r.FilmGrain)...)
			args = append(args, "-an", "-f", "matroska", dest)
			if err := runFFmpeg(ctx, o.FFmpeg, args, nil); err != nil {
				return out, fmt.Errorf("%s: encoding the %s clip: %w", file, sc.name, err)
			}
			r.Clips = append(r.Clips, dest)
		}
		report(r)
		out = append(out, r)
	}
	return out, nil
}

type scene struct {
	name string // "dark" or "busy"
	path string
}

// pickScenes copies ten 10-second windows spread over the file and keeps
// the darkest (lowest average luma) and the busiest (most bytes, i.e. the
// hardest to compress). A short file gives a single window for both.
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
	var all []win
	for i := 0; i < n; i++ {
		p := filepath.Join(work, fmt.Sprintf("scene%d.mkv", i))
		args := []string{"-hide_banner", "-nostdin", "-y"}
		if info.Duration > viewSeconds {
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
	return []scene{{"dark", dark.path}, {"busy", busy.path}}, nil
}

var yavgRe = regexp.MustCompile(`lavfi\.signalstats\.YAVG=([0-9.]+)`)

// viewClipPath names a saved clip, e.g. "film-dark-compact.mkv".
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
