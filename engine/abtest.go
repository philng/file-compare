package engine

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// This file is `filecompare ab-test`: it cuts a clip out of one video and
// encodes it with several settings, each searched to its own VMAF target,
// so the results can be watched side by side (e.g. with video-compare).
// VMAF looks at brightness detail, and misses some of what eyes see, such
// as smoothed skin texture: at the same score, which encode looks better
// is a question for the viewer, and the sizes say what it costs.

// ABVariant is one way of encoding the clip.
type ABVariant struct {
	// Name is short and safe as a file name; it names the output file.
	Name string
	// Describe says what it changes, for the summary.
	Describe string
	apply    func(*EncodeOptions)
}

// ABVariants are the settings ab-test can try, in the order they are
// encoded. Each starts from the same base settings (normally the ones
// used for the library: VMAF 93, film grain 8, variance boost on) and
// changes one thing.
var ABVariants = []ABVariant{
	{Name: "current", Describe: "your current settings", apply: func(*EncodeOptions) {}},
	{Name: "tf-off", Describe: "temporal filtering off: SVT-AV1 stops blending neighbouring frames, which smooths fine texture",
		apply: func(o *EncodeOptions) { addSVTParam(o, "enable-tf=0") }},
	{Name: "ac-bias", Describe: "texture bias (ac-bias=1.0): the encoder keeps high-frequency detail such as skin and fabric instead of smoothing it",
		apply: func(o *EncodeOptions) { addSVTParam(o, "ac-bias=1.0") }},
	{Name: "higher-vmaf", Describe: "target VMAF one point higher (94 instead of 93)", apply: func(o *EncodeOptions) { o.TargetVMAF++ }},
	{Name: "tf-off-ac-bias", Describe: "temporal filtering off and texture bias together",
		apply: func(o *EncodeOptions) { addSVTParam(o, "enable-tf=0"); addSVTParam(o, "ac-bias=1.0") }},
}

// DefaultABVariants are the variants tried when none are named: all of
// them.
var DefaultABVariants = []string{"current", "tf-off", "ac-bias", "higher-vmaf", "tf-off-ac-bias"}

func addSVTParam(o *EncodeOptions, p string) {
	if o.ExtraSVTParams != "" {
		o.ExtraSVTParams += ":"
	}
	o.ExtraSVTParams += p
}

// FindABVariants looks up variants by name ("all" is every one).
func FindABVariants(names []string) ([]ABVariant, error) {
	var out []ABVariant
	seen := map[string]bool{}
	for _, n := range names {
		n = strings.ToLower(strings.TrimSpace(n))
		if n == "" || seen[n] {
			continue
		}
		if n == "all" {
			return ABVariants, nil
		}
		found := false
		for _, v := range ABVariants {
			if v.Name == n {
				out, found, seen[n] = append(out, v), true, true
			}
		}
		if !found {
			return nil, fmt.Errorf("unknown variant %q (choose from %s, or all)", n, abVariantNames())
		}
	}
	if len(out) == 0 {
		return nil, errors.New("no variants chosen")
	}
	return out, nil
}

func abVariantNames() string {
	names := make([]string, len(ABVariants))
	for i, v := range ABVariants {
		names[i] = v.Name
	}
	return strings.Join(names, ", ")
}

// ParseClipTime reads a time in the video: seconds ("754.5"), MM:SS or
// HH:MM:SS ("12:34", "1:02:03.5"), or a Go duration ("12m34s").
func ParseClipTime(s string) (float64, error) {
	s = strings.TrimSpace(s)
	bad := fmt.Errorf("can't read the time %q (use seconds, MM:SS, HH:MM:SS or e.g. 12m30s)", s)
	if s == "" {
		return 0, bad
	}
	if strings.Contains(s, ":") {
		parts := strings.Split(s, ":")
		if len(parts) > 3 {
			return 0, bad
		}
		total := 0.0
		for i, p := range parts {
			v, err := strconv.ParseFloat(p, 64)
			if err != nil || v < 0 || (i > 0 && v >= 60) || (i < len(parts)-1 && v != math.Trunc(v)) {
				return 0, bad
			}
			total = total*60 + v
		}
		return total, nil
	}
	if v, err := strconv.ParseFloat(s, 64); err == nil {
		if v < 0 || math.IsInf(v, 0) || math.IsNaN(v) {
			return 0, bad
		}
		return v, nil
	}
	if d, err := time.ParseDuration(s); err == nil && d >= 0 {
		return d.Seconds(), nil
	}
	return 0, bad
}

// ABOptions control RunABTest.
type ABOptions struct {
	// Source is the video to cut the clip from.
	Source string
	// Start and Length are the clip, in seconds.
	Start, Length float64
	// OutDir receives the clip and one file per variant. It is created,
	// and must not already hold any of them.
	OutDir string
	// Variants are encoded in order.
	Variants []ABVariant
	// Base is what every variant starts from. The clip is always searched
	// whole, at Base.Preset (no speed changes), without the size and
	// worth-it skips, and checked on every frame.
	Base EncodeOptions
	// OnEvent gets each variant's encode events, with Index and Total
	// counting variants.
	OnEvent func(ABEvent)
}

// ABEvent is progress from RunABTest.
type ABEvent struct {
	Variant ABVariant
	// Encode is the encode's own event (its Index and Total count
	// variants); nil for the events below.
	Encode *EncodeEvent
	// Started and Finished bracket each variant; Result is set on
	// Finished.
	Started, Finished bool
	Index, Total      int
	Result            *ABResult
}

// ABResult is one variant's encode.
type ABResult struct {
	Variant ABVariant
	Path    string // the encoded clip (empty if it failed)
	Size    int64
	CRF     int
	// VMAF and LowVMAF (worst 5% of frames) score the whole clip, every
	// frame.
	VMAF, LowVMAF float64
	EncodeTime    time.Duration
	Err           error
}

// ABReport is the whole test.
type ABReport struct {
	Clip     string // the original clip, the reference
	ClipSize int64
	// ClipLength is the clip's running time. A stream copy starts at a
	// keyframe, so the clip can begin a little before the asked start.
	ClipLength float64
	Results    []ABResult
	CSV        string
}

// ABClipName is the original clip's file name in OutDir.
const ABClipName = "0-original.mkv"

// ABDefaultLength is the default clip length in seconds.
const ABDefaultLength = 30.0

// RunABTest cuts the clip and encodes it with each variant. A variant that
// fails is reported in its result and the rest still run; the error is
// for a test that couldn't run at all, or ctx being cancelled.
func RunABTest(ctx context.Context, opts ABOptions) (*ABReport, error) {
	if len(opts.Variants) == 0 {
		return nil, errors.New("no variants chosen")
	}
	if opts.Length <= 0 {
		return nil, errors.New("the clip length must be positive")
	}
	base := opts.Base
	if base.TargetVMAF <= 0 {
		return nil, errors.New("the A/B test needs a VMAF target (the search), not a fixed CRF")
	}
	if err := base.validate(); err != nil {
		return nil, err
	}
	info, err := Probe(ctx, base.FFprobe, opts.Source)
	if err != nil {
		return nil, err
	}
	if info.Duration > 0 && opts.Start >= info.Duration {
		return nil, fmt.Errorf("the clip starts at %s, but the video is only %s long", ClockText(opts.Start), ClockText(info.Duration))
	}
	length := opts.Length
	if info.Duration > 0 {
		length = math.Min(length, info.Duration-opts.Start)
	}
	if err := os.MkdirAll(opts.OutDir, 0o755); err != nil {
		return nil, err
	}
	targets := []string{ABClipName, "ab-test.csv"}
	for _, v := range opts.Variants {
		targets = append(targets, v.Name+".mkv")
	}
	for _, t := range targets {
		if _, err := os.Stat(filepath.Join(opts.OutDir, t)); err == nil {
			return nil, fmt.Errorf("%s already has %s: choose another output folder or remove it", opts.OutDir, t)
		}
	}
	work, err := os.MkdirTemp(opts.OutDir, ".ab-test-")
	if err != nil {
		return nil, err
	}
	defer func() { _ = os.RemoveAll(work) }()

	// The clip is copied, not re-encoded, so it is the original's own
	// picture; a stream copy starts at a keyframe.
	clipDir := filepath.Join(work, "original")
	if err := os.MkdirAll(clipDir, 0o755); err != nil {
		return nil, err
	}
	clip := filepath.Join(clipDir, "clip.mkv")
	args := []string{"-hide_banner", "-nostdin", "-y", "-ss", strconv.FormatFloat(opts.Start, 'f', 3, 64), "-i", opts.Source,
		"-t", strconv.FormatFloat(length, 'f', 3, 64), "-map", fmt.Sprintf("0:v:%d", info.VideoIndex),
		"-c:v", "copy", "-an", "-sn", "-dn", "-f", "matroska", clip}
	if err := runFFmpeg(ctx, base.FFmpeg, args, nil); err != nil {
		return nil, fmt.Errorf("cutting the clip: %w", err)
	}
	st, err := os.Stat(clip)
	if err != nil || st.Size() == 0 {
		return nil, errors.New("cutting the clip: ffmpeg produced no output")
	}
	clipInfo, err := Probe(ctx, base.FFprobe, clip)
	if err != nil {
		return nil, fmt.Errorf("reading the clip: %w", err)
	}
	report := &ABReport{ClipSize: st.Size(), ClipLength: clipInfo.Duration}

	// Same speed for every variant, no skips, the whole clip searched and
	// checked on every frame.
	base.FixedSpeed, base.MaxEncodeRatio = true, 0
	base.AlwaysEncode, base.MinSizeBytes, base.LeanBitsPerPixel = true, 0, 0
	base.Batch, base.CheckEvery = false, 1
	base.Samples, base.MaxSampleShare = 1, 0
	base.SampleSeconds = math.Max(clipInfo.Duration, length)
	if base.SampleSeconds <= 0 {
		base.SampleSeconds = length
	}
	base.Extensions, base.AllFiles = nil, true

	for i, v := range opts.Variants {
		if ctx.Err() != nil {
			return report, ctx.Err()
		}
		emit := func(e ABEvent) {
			e.Variant, e.Index, e.Total = v, i+1, len(opts.Variants)
			if opts.OnEvent != nil {
				opts.OnEvent(e)
			}
		}
		emit(ABEvent{Started: true})
		res := encodeVariant(ctx, base, v, clipDir, filepath.Join(work, v.Name), opts.OutDir, func(e EncodeEvent) {
			e.Index, e.Total = i+1, len(opts.Variants)
			emit(ABEvent{Encode: &e})
		})
		report.Results = append(report.Results, res)
		emit(ABEvent{Finished: true, Result: &res})
		if ctx.Err() != nil {
			return report, ctx.Err()
		}
	}

	report.Clip = filepath.Join(opts.OutDir, ABClipName)
	if err := os.Rename(clip, report.Clip); err != nil {
		return report, err
	}
	report.CSV = filepath.Join(opts.OutDir, "ab-test.csv")
	if err := writeABCSV(report); err != nil {
		return report, err
	}
	return report, nil
}

func encodeVariant(ctx context.Context, base EncodeOptions, v ABVariant, clipDir, newDir, outDir string, onEvent func(EncodeEvent)) ABResult {
	res := ABResult{Variant: v}
	o := base
	v.apply(&o)
	plan, err := BuildEncodePlan(clipDir, newDir, "", o)
	if err != nil {
		res.Err = err
		return res
	}
	if len(plan.Jobs) != 1 {
		res.Err = errors.New("the clip was not found to encode")
		return res
	}
	err = RunEncode(ctx, plan, EncodeRunOptions{OnEvent: onEvent})
	j := plan.Jobs[0]
	res.CRF, res.VMAF, res.LowVMAF, res.EncodeTime = j.CRF, j.CheckVMAF, j.CheckLowVMAF, j.EncodeTime
	if res.VMAF == 0 {
		res.VMAF, res.LowVMAF = j.VMAF, j.LowVMAF
	}
	switch {
	case err != nil:
		res.Err = err
		return res
	case j.Status != EncodeDone:
		res.Err = fmt.Errorf("%s: %s", j.Status, j.Note)
		return res
	}
	res.Path = filepath.Join(outDir, v.Name+".mkv")
	if err := os.Rename(j.Dest, res.Path); err != nil {
		res.Path, res.Err = "", err
		return res
	}
	if st, err := os.Stat(res.Path); err == nil {
		res.Size = st.Size()
	}
	return res
}

// ABBaseline is the result the others are compared with: "current" if it
// ran, else the first that worked.
func (r *ABReport) ABBaseline() *ABResult {
	var first *ABResult
	for i := range r.Results {
		res := &r.Results[i]
		if res.Err != nil {
			continue
		}
		if res.Variant.Name == "current" {
			return res
		}
		if first == nil {
			first = res
		}
	}
	return first
}

// SizeChange is res's size against the baseline's, in percent (0 for the
// baseline itself, or without one).
func (r *ABReport) SizeChange(res *ABResult) float64 {
	b := r.ABBaseline()
	if b == nil || b.Size <= 0 || res.Err != nil {
		return 0
	}
	return (float64(res.Size)/float64(b.Size) - 1) * 100
}

func writeABCSV(r *ABReport) error {
	f, err := os.Create(r.CSV)
	if err != nil {
		return err
	}
	w := csv.NewWriter(f)
	_ = w.Write([]string{"variant", "file", "crf", "size_bytes", "size_vs_baseline_percent", "vmaf", "vmaf_worst5", "encode_seconds", "error", "description"})
	for i := range r.Results {
		res := &r.Results[i]
		errText := ""
		if res.Err != nil {
			errText = res.Err.Error()
		}
		_ = w.Write([]string{res.Variant.Name, filepath.Base(res.Path), strconv.Itoa(res.CRF), strconv.FormatInt(res.Size, 10),
			strconv.FormatFloat(r.SizeChange(res), 'f', 1, 64), strconv.FormatFloat(res.VMAF, 'f', 2, 64),
			strconv.FormatFloat(res.LowVMAF, 'f', 2, 64), strconv.FormatFloat(res.EncodeTime.Seconds(), 'f', 0, 64), errText, res.Variant.Describe})
	}
	w.Flush()
	if err := w.Error(); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

// ClockText shows seconds as H:MM:SS or M:SS.
func ClockText(sec float64) string {
	s := int(math.Round(sec))
	if s >= 3600 {
		return fmt.Sprintf("%d:%02d:%02d", s/3600, s/60%60, s%60)
	}
	return fmt.Sprintf("%d:%02d", s/60, s%60)
}
