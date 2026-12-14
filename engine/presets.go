package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

// PresetResult is how one preset did on a clip of one file.
type PresetResult struct {
	File   string
	Preset EncodePreset
	CRF    int
	// FilmGrain is the level used (after auto detection).
	FilmGrain int
	// VMAF is the score of the encoded clip against the original clip.
	VMAF float64
	// LowVMAF is the 5th percentile of frame scores.
	LowVMAF float64
	// ClipBytes is the size of the original clip's video, Bytes the AV1 one.
	ClipBytes, Bytes int64
	// SearchTime is spent choosing the CRF, EncodeTime on the final encode.
	SearchTime, EncodeTime time.Duration
	// Note explains a missing result, e.g. a target that can't be reached.
	Note string
	// Clips are the files saved for watching (PresetCompareOptions.ClipsDir).
	Clips []string
}

// Percent is the AV1 clip's size as a percentage of the original clip.
func (r PresetResult) Percent() float64 {
	if r.ClipBytes == 0 {
		return 0
	}
	return float64(r.Bytes) / float64(r.ClipBytes) * 100
}

// PresetCompareOptions control ComparePresets.
type PresetCompareOptions struct {
	FFmpeg, FFprobe string
	// ClipSeconds is the length of the clip taken from the middle of each
	// file (the whole file if it is shorter).
	ClipSeconds float64
	// Presets to try; nil means all of EncodePresets.
	Presets []EncodePreset
	// OnResult, if set, is called as each preset finishes on a file.
	OnResult func(PresetResult)
	// ClipsDir, if set, receives short clips to watch for each file: its
	// darkest and its busiest 10-second scene, as the original and as each
	// preset encodes it. Dark scenes show banding, busy ones grain and
	// detail loss, which VMAF tends to underrate.
	ClipsDir string
}

// viewSeconds is the length of the clips saved for watching.
const viewSeconds = 10.0

// ComparePresets encodes a clip of each file with every preset, the same
// way `encode` would choose its quality, and reports size, VMAF and time,
// so the presets can be judged on your own material before a long run.
func ComparePresets(ctx context.Context, files []string, po PresetCompareOptions) ([]PresetResult, error) {
	if po.FFmpeg == "" {
		po.FFmpeg = "ffmpeg"
	}
	if po.FFprobe == "" {
		po.FFprobe = "ffprobe"
	}
	if po.ClipSeconds <= 0 {
		po.ClipSeconds = 60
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
	clip, err := extractClip(ctx, po.FFmpeg, file, info, po.ClipSeconds, filepath.Join(work, "clip.mkv"))
	if err != nil {
		return nil, err
	}
	clips := []sample{clip}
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
		r := PresetResult{File: file, Preset: presets[i], ClipBytes: clip.size, CRF: o.CRF, FilmGrain: o.FilmGrain}
		start := time.Now()
		if o.FilmGrain == FilmGrainAuto {
			psnr, err := grainPSNR(ctx, o.FFmpeg, clips)
			if err != nil {
				return out, err
			}
			r.FilmGrain = grainLevel(psnr)
		}
		// The clip stands in for the file: search on the clip itself.
		s := &searcher{o: o, info: info, samples: clips, work: work, grain: r.FilmGrain, emit: func(EncodeEvent) {}, tried: map[int]sampleResult{}}
		if o.TargetVMAF > 0 {
			crf, res, err := s.search(ctx, o.MinCRF, o.MaxCRF, o.CRF)
			if err != nil {
				return out, err
			}
			if crf < 0 {
				r.Note = fmt.Sprintf("VMAF %g not reached (%.1f at CRF %d)", o.TargetVMAF, res.vmaf, o.MinCRF)
				r.SearchTime = time.Since(start)
				report(r)
				out = append(out, r)
				continue
			}
			r.CRF = crf
		}
		r.SearchTime = time.Since(start)

		// Time one clean encode at the chosen settings, then score it.
		enc := filepath.Join(work, fmt.Sprintf("final-%s.mkv", presets[i]))
		args := []string{"-hide_banner", "-nostdin", "-y", "-i", clip.path, "-map", "0:v:0"}
		args = append(args, videoArgs(o, info, r.CRF, r.FilmGrain)...)
		args = append(args, "-an", "-f", "matroska", enc)
		start = time.Now()
		if err := runFFmpeg(ctx, o.FFmpeg, args, nil); err != nil {
			return out, fmt.Errorf("%s: encoding the clip: %w", file, err)
		}
		r.EncodeTime = time.Since(start)
		st, err := os.Stat(enc)
		if err != nil {
			return out, err
		}
		r.Bytes = st.Size()
		frames, err := s.vmaf(ctx, enc, clip.path)
		if err != nil {
			return out, err
		}
		r.VMAF, r.LowVMAF = mean(frames), percentile(frames, 5)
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

// extractClip copies secs seconds from the middle of src's video (all of it
// if shorter) without re-encoding.
func extractClip(ctx context.Context, ffmpeg, src string, info *MediaInfo, secs float64, out string) (sample, error) {
	args := []string{"-hide_banner", "-nostdin", "-y"}
	if info.Duration > secs {
		args = append(args, "-ss", strconv.FormatFloat((info.Duration-secs)/2, 'f', 3, 64), "-t", strconv.FormatFloat(secs, 'f', 3, 64))
	}
	args = append(args, "-i", src, "-map", fmt.Sprintf("0:v:%d", info.VideoIndex), "-c:v", "copy", "-an", "-sn", "-dn", "-f", "matroska", out)
	if err := runFFmpeg(ctx, ffmpeg, args, nil); err != nil {
		return sample{}, fmt.Errorf("taking a clip: %w", err)
	}
	st, err := os.Stat(out)
	if err != nil || st.Size() == 0 {
		return sample{}, errors.New("taking a clip: ffmpeg produced no output")
	}
	return sample{path: out, size: st.Size()}, nil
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
