package engine

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"math/bits"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/philng/file-compare/internal/safety"
)

// This file re-encodes the files in the Original folder to AV1 (SVT-AV1 via
// ffmpeg) and writes them into the New folder, so the comparison can then
// pick the smaller good copy. ffmpeg and ffprobe are separate programs that
// are run, not linked in.

// EncodePreset names a set of encoder defaults.
type EncodePreset string

const (
	// PresetSmall is the default: the smallest file that reaches VMAF 93,
	// at the slowest speed of 4, 6 and 8 that fits the file's time budget.
	PresetSmall EncodePreset = "small"
	// PresetStrict is small with a higher minimum, VMAF 94, and more
	// patient with long encodes (up to 6× the running time).
	PresetStrict EncodePreset = "strict"
	// removedPresetFast was the speed 6 preset, until speed was chosen
	// per file (0.4.1).
	removedPresetFast EncodePreset = "fast"
)

// EncodePresets lists the presets in the order they are offered.
var EncodePresets = []EncodePreset{PresetSmall, PresetStrict}

// Describe is a one-line explanation of the preset.
func (p EncodePreset) Describe() string {
	switch p {
	case PresetStrict:
		return "small with a higher bar: VMAF 94 minimum, time budget up to 6× the running time"
	default:
		return "smallest file at VMAF 93 or better, film grain 8, at the slowest speed of 4, 6 or 8 that fits the file's time budget (2.5× the running time up to 1.25 GB, up to 4× from 2 GB)"
	}
}

// FilmGrainKeep turns film-grain synthesis off and keeps the source's real
// grain, at the cost of a bigger file (temporal filtering, which would
// smooth it away, is off in every encode).
const FilmGrainKeep = -2

// EncodeOptions control encoding.
type EncodeOptions struct {
	// FFmpeg and FFprobe are the programs to run (default "ffmpeg", "ffprobe").
	FFmpeg, FFprobe string
	// Preset is the SVT-AV1 speed, 0 (slowest, smallest) to 13 (fastest).
	Preset int
	// TargetVMAF turns target-quality search on when above 0: the CRF of
	// each file is chosen so that samples of it reach this VMAF score.
	// When 0, every file is encoded at CRF.
	TargetVMAF float64
	// CRF is the fixed quality used when TargetVMAF is 0. The search
	// starts from SearchStartCRF instead. Lower is better quality, bigger
	// file.
	CRF int
	// LowVMAFMargin also requires the worst 5% of frames to score at least
	// TargetVMAF - LowVMAFMargin, so a bad scene can't hide in the average.
	LowVMAFMargin float64
	// MinCRF and MaxCRF bound the search.
	MinCRF, MaxCRF int
	// CloseEnoughVMAF ends the search at the first CRF that passes the
	// target by at most this (on the tighter of the mean and the worst 5%),
	// target by less than this, instead of testing its neighbours.
	CloseEnoughVMAF float64
	// WholeCloseEnough replaces CloseEnoughVMAF, when that is on, for a
	// clip sampled whole (see wholeFileSample): each try there encodes the
	// whole clip, and the try that passes becomes the file, so another is
	// worth less than the bit of size it would save. Not used for a pass
	// whose size is near losing the comparison. Replayed on 0.4.28's
	// telemetry (23 clips of 10-20 s) it saves about a third of their time
	// for about 9% more size. 2 by default; 0 leaves CloseEnoughVMAF.
	WholeCloseEnough float64
	// CloseEnoughLow also ends the search at a passing CRF whose worst 5%
	// is within this of its floor (89.5 or below for a floor of 88, by
	// default), however far its mean is above the target: pushing the
	// CRF higher would cost the worst frames more. 0 turns it off.
	CloseEnoughLow float64
	// SearchAim is how far above the target the search's guesses aim
	// (93.3 by default, the upper part of the close-enough stop's 93–93.5), so
	// its picks tend to land in the upper part of the tolerance, leaving
	// room for the samples rating the file slightly higher than the whole
	// of it scores. Any try reaching the target still passes.
	SearchAim float64
	// LandWithin ends the search without encoding the samples at the CRF
	// it picks, when the scores so far place that CRF within this many of
	// one already measured (see land): the last try mostly confirmed what
	// they said. Replayed on 0.4.27's telemetry (255 files) it saves about
	// a quarter of the tries; the quality check still scores the whole
	// file. A redo's search measures its pick, and so does a pick whose
	// predicted size is near losing the comparison. 2 by default; 0 turns
	// it off.
	LandWithin int
	// SpreadMargin raises the bar for the samples' mean by this many times
	// the spread of their own means (best minus worst sample, scaled to two
	// samples' worth for files with more; see meanSpread) at that CRF:
	// samples that disagree pin the whole file's mean down less well, so
	// they must beat the target by more. 0.3 by default; in 0.4.13's
	// telemetry it halved the files whose whole-file mean fell short (11
	// of 62 to about 6) for about 2.4% more size, a third of what a flat
	// margin catching as many costs. 0 turns it off.
	SpreadMargin float64
	// StartMargin raises the bar for the samples' mean by this many times
	// how far the start sample's mean falls below the regular samples'
	// (StartSampleSeconds; nothing when it scores as well or better). In
	// 0.4.16's telemetry the start sample scored below the others on all
	// 3 of 15 files that needed a redo and on none of the rest (one by
	// 0.08), and a margin of 1× would have held both files that fell short
	// on the mean the first time. Over 772 later files, though, the whole
	// file came out only about 0.4 lower than the regular samples per
	// point the start trailed them, so 1× overshot: files with a start more
	// than a point behind landed at a median of 95.2 for a target of 93.
	// 0.5 by default; 0 turns it off.
	StartMargin float64
	// MaxRaise limits how far SpreadMargin and StartMargin together raise
	// the bar above the target. Without a limit they overshot most where
	// both are large: in 0.4.33's first files the two came to as much as
	// 2.7 points, for a file that finished at 96.2. Replayed on 945 files,
	// a limit of 1 leaves 43 files above 95 instead of 73, for about 2%
	// less size and an estimated 29 redos instead of 23. 1 by default; 0
	// means no limit.
	MaxRaise float64
	// NearMissVMAF and NearMissLow accept a file that falls short in the
	// quality check by at most this much on the mean and on the worst 5%
	// instead of redoing it, when its full encode took NearMissMinutes or
	// more: a redo costs at least that encode again for a difference
	// nobody sees. In 0.4.18's telemetry one 45-minute file missed by 0.11
	// and its redo took 88 minutes. Until 0.4.28 only encodes of 30
	// minutes or more qualified; in 0.4.27's telemetry 6 of 32 short phone
	// clips (2–7 minutes) were redone, 62 of 318 minutes, and 4 of them
	// had missed by at most 0.16. 0.25, 1 and 0 by default; 0 for either
	// margin turns it off.
	NearMissVMAF, NearMissLow, NearMissMinutes float64
	// RedoStep has a first redo step down to the CRF the samples' scores
	// point to (see redoStep) instead of searching again; a second redo
	// searches. In 0.4.27's telemetry the redo searches took 25 of the 62
	// minutes the redos cost, and the step picks the CRF they found for
	// all 6 files. On by default.
	RedoStep bool
	// MaxEncodeRatio is the encode-time budget, as a multiple of the
	// video's running time, judged from the first sample encode: a file
	// that would take longer is searched and encoded 2 speed steps
	// faster, up to speed maxAutoSpeed, and flagged if it is still over.
	// 0 turns this off.
	MaxEncodeRatio float64
	// EncodeRatioPerGB scales that cap with the original's size, since a
	// small file has little to save: EncodeRatioPerGB × its size in GiB,
	// at least minEncodeRatio and at most MaxEncodeRatio. 0 uses MaxEncodeRatio for
	// every file.
	EncodeRatioPerGB float64
	// FilmGrain is SVT-AV1's film-grain synthesis level (0 off, up to 50),
	// or FilmGrainKeep. The source is not denoised first (SVT-AV1's
	// film-grain-denoise is off by default): the real grain is encoded as
	// well as the encoder keeps it, and a grain model estimated from the
	// source is added back on playback. Higher levels give stronger grain. A .filecompare-batch file can override it for a
	// folder with grain=N|keep.
	FilmGrain int
	// TemporalFilter keeps SVT-AV1's temporal filtering on (the default).
	// It blends neighbouring frames into the reference frames, which
	// cleans up noise and grain for smaller files but smooths fine texture
	// such as skin, and VMAF barely sees the loss: worth turning off for
	// high-quality sources. A .filecompare-batch file can set it for a
	// folder with temporal-filter=on|off. FilmGrainKeep always turns it
	// off.
	TemporalFilter bool
	// Target4KPlus raises the target for 4K sources (longer side over 2560, the
	// ones scored with VMAF's 4K model) by this much, and TemporalFilter4K
	// keeps temporal filtering on for them. The 4K model assumes a big TV
	// seen from a distance, so it forgives more than the 1080p one; in
	// 0.4.18 a sharp 4K file passed at CRF 51 (91% smaller) with its worst
	// stretches at 84-87, and the loss showed up close. 2 and off by
	// default; a folder's temporal-filter= setting still wins.
	Target4KPlus     float64
	TemporalFilter4K bool
	// tfSet says a .filecompare-batch file set TemporalFilter.
	tfSet bool
	// KeyframeSeconds sets the keyframe interval, scaled to each file's
	// frame rate (scene cuts still get their own keyframes).
	KeyframeSeconds float64
	// Samples and SampleSeconds set how much of each file is test-encoded
	// for the search and for grain detection.
	Samples       int
	SampleSeconds float64
	// ShortClipSeconds searches clips shorter than this on one sample from
	// the middle, with no start sample, and those too short even for that
	// (under 20 s with the 10 s default) whole. The usual three samples
	// are 30 s: in 0.4.28's telemetry (162 clips, median 45 s) searching
	// took 61% of the time, since a try encoded most of a clip or all of
	// it. The middle 10 s missed the whole clip's VMAF by ±0.3 at 20-40 s
	// and ±0.5 at 40-90 s, so ShortClipMargin raises the bar for that
	// one sample. Replayed there, the clips under 90 s take about 30% less
	// time in all for about the same size, with about 5 redos in 141. 90
	// and 0.3 by default; 0 seconds turns it off.
	ShortClipSeconds, ShortClipMargin float64
	// SampleEveryMinutes gives long files more samples: one per this many
	// minutes of running time, at least Samples and at most
	// maxScaledSamples. Two 10 s samples are about 1% of a 40-minute file;
	// in 0.4.18's telemetry 2 of 4 such files fell short in the quality
	// check (one by 2.7 points), each redo costing 75–90 minutes, while a
	// sample costs about 20 s to encode. 8 by default; 0 turns it off.
	SampleEveryMinutes float64
	// RescorePick scores the search's pick again on every frame (the
	// search scores every 3rd, see searchSubsample) and steps down while
	// it falls short there. Off by default: in 0.4.13's telemetry it moved
	// the pick's VMAF by ±0.04 on average and changed the verdict in 3 of
	// 80 picks, for 0.2 h of 17.6 h; the quality check judges the whole
	// file anyway.
	RescorePick bool
	// StartSampleSeconds adds a sample this long at the very start of
	// each sampled file (0: none). The usual samples sit at ⅓ and ⅔ of the
	// file, but in 0.4.13's telemetry the whole file's worst stretch was
	// in its first or last 15 s for 8 of 17 redone files (3.5 by chance).
	// Its frames count for its own share of the file (see poolScores), so
	// it pulls the mean little but shows in the worst 5%, and its size is
	// left out of the prediction.
	StartSampleSeconds float64
	// StartSampleMinMinutes leaves the start sample out for files shorter
	// than this (0, the default: every sampled file gets one). It is a
	// third of each try's encoding with the usual 2 × 10 s samples. 0.4.25
	// left it out under 5 minutes: in 0.4.26's telemetry that cut the
	// search of short clips from 3.3 to 2.4 minutes, but redos rose from 1
	// in 42 clips to 6 in 36, costing twice the time saved, and 5 of the 6
	// had their weakest 10 s in the first 30 s.
	StartSampleMinMinutes float64
	// MaxSampleShare caps a file's samples at this share of its running
	// time (0: no cap), so a short file isn't searched on a large part
	// of itself: each sample is shortened, down to MinSampleSeconds, and
	// then fewer are taken, at least 2 (see samplePlan). A file too short
	// to sample (see wholeFileSample) is still searched whole.
	MaxSampleShare float64
	// ThresholdPercent is the comparison rule (see Decide): the original is
	// kept unless it is more than this much larger than the AV1 file. In
	// target mode, a file whose predicted AV1 size would lose that
	// comparison is not encoded, as the hours of encoding would be thrown
	// away. Close calls are re-checked with extra samples first.
	ThresholdPercent float64
	// AlwaysEncode turns that check off, and the two below.
	AlwaysEncode bool
	// MinSizeBytes skips files smaller than this: the space they could
	// save isn't worth the encode. 0 (the default) turns this off: small
	// files are judged like any other, by bitrate and by the search.
	MinSizeBytes int64
	// LeanBitsPerPixel skips files whose bitrate is already low for their
	// codec, before any samples are encoded: bits per pixel per frame,
	// for H.264 at 1080p. Other codecs are scaled by how efficient they
	// are (see codecBitsFactor), and sources above 1080p by their pixel
	// count (see resolutionBitsFactor). 0 turns this off.
	LeanBitsPerPixel float64
	// Batch starts the search of later files of a group (see GroupKey) at
	// the CRF the group's first file found.
	Batch bool
	// FixedSpeed keeps every file at Preset: no slower speed when a file
	// has time to spare in its budget, no faster one past it.
	FixedSpeed bool
	// CheckEvery, in target mode, scores each finished encode against its
	// original on every CheckEvery-th frame (1: every frame, 0: off), and
	// flags a file whose mean VMAF or worst 5% of frames falls short of
	// the target. The search only scores samples, so this confirms the
	// whole file.
	CheckEvery int
	// CheckV1 makes that check score the same frames with VMAF v1 too, for
	// comparison only (see vmafV1Model). Off by default: it adds an
	// estimated 12-20% to the check's time.
	CheckV1 bool
	// Extensions and AllFiles choose which files in Original are encoded,
	// as in Options.
	Extensions []string
	AllFiles   bool
	// Only limits the encode to these files, folders or patterns in
	// Original (see onlyMatches); empty encodes them all.
	Only []string `json:",omitempty"`
}

// DefaultEncodeOptions returns the small preset.
func DefaultEncodeOptions() EncodeOptions {
	o, _ := EncodeOptionsFor(PresetSmall)
	return o
}

// EncodeOptionsFor returns the defaults of a preset.
func EncodeOptionsFor(p EncodePreset) (EncodeOptions, error) {
	o := EncodeOptions{
		FFmpeg: "ffmpeg", FFprobe: "ffprobe",
		Preset: 4, TargetVMAF: 93, LowVMAFMargin: 5, CRF: 30, MinCRF: 10, MaxCRF: 55,
		CloseEnoughVMAF: 0.5, CloseEnoughLow: 1.5, SearchAim: 0.3, LandWithin: DefaultLandWithin, WholeCloseEnough: 2, ShortClipSeconds: DefaultShortClipSeconds, ShortClipMargin: 0.3, SpreadMargin: DefaultSpreadMargin, StartMargin: DefaultStartMargin, MaxRaise: DefaultMaxRaise, MaxEncodeRatio: 4, EncodeRatioPerGB: 2,
		LeanBitsPerPixel: 0.05,
		FilmGrain:        8, TemporalFilter: true, Target4KPlus: 2, KeyframeSeconds: 10,
		Samples: 2, SampleSeconds: DefaultSampleSeconds, SampleEveryMinutes: DefaultSampleEveryMinutes, NearMissVMAF: 0.25, NearMissLow: 1, NearMissMinutes: 0, RedoStep: true, StartSampleSeconds: DefaultStartSampleSeconds, StartSampleMinMinutes: DefaultStartSampleMinMinutes, MaxSampleShare: DefaultMaxSampleShare, ThresholdPercent: DefaultThresholdPercent, Batch: true,
		CheckEvery: DefaultCheckEvery,
	}
	switch p {
	case PresetSmall, "":
	case PresetStrict:
		o.TargetVMAF, o.MaxEncodeRatio = 94, 6
	case removedPresetFast:
		return o, errors.New("the fast preset was removed in 0.4.1: small starts at speed 4 and goes faster when a file needs it")
	default:
		return o, fmt.Errorf("unknown preset %q (choose small or strict)", p)
	}
	return o, nil
}

func (o EncodeOptions) validate() error {
	if err := validateOnly(o.Only); err != nil {
		return err
	}
	switch {
	case o.Preset < 0 || o.Preset > 13:
		return errors.New("preset (speed) must be between 0 and 13")
	case o.TargetVMAF < 0 || o.TargetVMAF > 100:
		return errors.New("target VMAF must be between 0 (off) and 100")
	case o.CRF < 1 || o.CRF > 63:
		return errors.New("CRF must be between 1 and 63")
	case o.TargetVMAF > 0 && (o.MinCRF < 1 || o.MaxCRF > 63 || o.MinCRF > o.MaxCRF):
		return errors.New("the CRF search range must be within 1–63, minimum first")
	case o.FilmGrain != FilmGrainKeep && (o.FilmGrain < 0 || o.FilmGrain > 50):
		return errors.New("film grain must be keep or between 0 and 50")
	case o.KeyframeSeconds <= 0:
		return errors.New("keyframe interval must be positive")
	case o.needsSamples() && (o.Samples < 1 || o.SampleSeconds <= 0):
		return errors.New("at least one sample of positive length is needed")
	case o.MaxSampleShare < 0 || o.MaxSampleShare > 1:
		return errors.New("the samples' share of the running time must be between 0 (no cap) and 1")
	case o.LowVMAFMargin < 0:
		return errors.New("the low-VMAF margin must be zero or positive")
	case o.ThresholdPercent < 0:
		return errors.New("the threshold must be zero or positive")
	case o.CloseEnoughLow < 0:
		return errors.New("the worst-5% close-enough margin must be zero or positive")
	case o.CloseEnoughVMAF < 0:
		return errors.New("the close-enough margin must be zero or positive")
	case o.WholeCloseEnough < 0:
		return errors.New("the close-enough margin for clips tested whole must be zero or positive")
	case o.ShortClipSeconds < 0 || o.ShortClipMargin < 0:
		return errors.New("the short-clip length and margin must be zero or positive")
	case o.StartSampleSeconds < 0:
		return errors.New("the start sample's length must be zero (off) or positive")
	case o.StartSampleMinMinutes < 0:
		return errors.New("the start sample's minimum running time must be zero or positive")
	case o.SpreadMargin < 0:
		return errors.New("the spread margin must be zero or positive")
	case o.NearMissVMAF < 0 || o.NearMissLow < 0 || o.NearMissMinutes < 0:
		return errors.New("the near-miss margins and minutes must be zero or positive")
	case o.Target4KPlus < 0:
		return errors.New("the 4K target raise must be zero or positive")
	case o.SampleEveryMinutes < 0:
		return errors.New("the minutes per sample must be zero (off) or positive")
	case o.StartMargin < 0:
		return errors.New("the start margin must be zero or positive")
	case o.MaxRaise < 0:
		return errors.New("the raise limit must be zero (no limit) or positive")
	case o.LandWithin < 0:
		return errors.New("the CRFs to land within must be zero (off) or positive")
	case o.SearchAim < 0:
		return errors.New("the search aim must be zero or positive")
	case o.MinSizeBytes < 0 || o.LeanBitsPerPixel < 0:
		return errors.New("the minimum size and lean bits per pixel must be zero (off) or positive")
	case o.MaxEncodeRatio < 0 || o.EncodeRatioPerGB < 0:
		return errors.New("the encode-time ratio must be zero (off) or positive")
	case o.CheckEvery < 0:
		return errors.New("the quality check's frame step must be zero (off) or positive")
	}
	return nil
}

// DefaultSampleSeconds is the default SampleSeconds. 10 s samples are
// no noisier than 20 s ones: in 0.4.13's telemetry two samples of a file
// differed by ±1.07 VMAF at 10–12 s and ±0.96 at 18–20 s (the scenes
// differ, not the lengths), and 10 s instead of up to 20 s would have
// saved about an hour of its 3.5 h of sample encodes.
const DefaultSampleSeconds = 10.0

// DefaultMaxSampleShare is the default MaxSampleShare: with the default
// 2 × 10 s it only decides which files are sampled whole (MinSampleSeconds
// keeps the samples at 10 s).
const DefaultMaxSampleShare = 0.12

// DefaultStartSampleSeconds is the default StartSampleSeconds.
const DefaultStartSampleSeconds = 10.0

// DefaultStartSampleMinMinutes is the default StartSampleMinMinutes.
const DefaultStartSampleMinMinutes = 0.0

// startSampleSpan is where the start sample sits in a file, [start, end)
// in seconds; ok is false when there is none (off, or a file sampled
// whole).
func (o EncodeOptions) startSampleSpan(info *MediaInfo) (span [2]float64, ok bool) {
	if o.StartSampleSeconds <= 0 || info == nil || info.Duration <= 0 || wholeFileSample(o, info) || o.shortClip(info) ||
		info.Duration < o.StartSampleMinMinutes*60 {
		return span, false
	}
	return [2]float64{0, math.Min(o.StartSampleSeconds, info.Duration)}, true
}

// DefaultSpreadMargin is the default SpreadMargin.
const DefaultSpreadMargin = 0.3

// DefaultMaxRaise is the default MaxRaise.
const DefaultMaxRaise = 1.0

// DefaultStartMargin is the default StartMargin.
const DefaultStartMargin = 0.5

// DefaultSampleEveryMinutes is the default SampleEveryMinutes: 2 samples
// up to 16 minutes, 3 up to 24, and so on, 6 from 40 minutes.
const DefaultSampleEveryMinutes = 8.0

// maxScaledSamples caps the samples SampleEveryMinutes adds.
const maxScaledSamples = 6

// DefaultShortClipSeconds is the default ShortClipSeconds.
const DefaultShortClipSeconds = 90.0

// shortClip reports whether a file is searched on one sample, or whole if
// it is too short for that (see ShortClipSeconds).
func (o EncodeOptions) shortClip(info *MediaInfo) bool {
	return info != nil && info.Duration > 0 && info.Duration < o.ShortClipSeconds
}

// oneSample reports whether a file is searched on a single sample that is
// only part of it.
func (o EncodeOptions) oneSample(info *MediaInfo) bool {
	return o.shortClip(info) && !wholeFileSample(o, info)
}

// samplesFor is how many samples a file of this running time gets before
// the MaxSampleShare cap: Samples, or more for a long file (see
// SampleEveryMinutes).
func (o EncodeOptions) samplesFor(info *MediaInfo) int {
	n := o.Samples
	if o.SampleEveryMinutes > 0 && info != nil && info.Duration > 0 {
		k := int(math.Ceil(info.Duration / (o.SampleEveryMinutes * 60)))
		n = max(n, min(k, maxScaledSamples))
	}
	return n
}

// MinSampleSeconds is the shortest sample MaxSampleShare shortens to.
const MinSampleSeconds = 10.0

// samplePlan is how many samples of what length a file of this running
// time is searched on: Samples × SampleSeconds, capped at MaxSampleShare
// of it. A file sampled whole keeps the settings.
func (o EncodeOptions) samplePlan(info *MediaInfo) (n int, secs float64) {
	if info == nil || wholeFileSample(o, info) {
		return o.Samples, o.SampleSeconds
	}
	return o.cappedPlan(info)
}

// cappedPlan is samplesFor × SampleSeconds capped at MaxSampleShare of
// the file: shorter samples first, down to MinSampleSeconds, then fewer of
// them, down to 2. A short clip gets one (see ShortClipSeconds).
func (o EncodeOptions) cappedPlan(info *MediaInfo) (n int, secs float64) {
	if o.shortClip(info) {
		return 1, o.SampleSeconds
	}
	n, secs = o.samplesFor(info), o.SampleSeconds
	if o.MaxSampleShare <= 0 {
		return n, secs
	}
	budget := o.MaxSampleShare * info.Duration
	if budget >= float64(n)*secs {
		return n, secs
	}
	if s := budget / float64(n); s >= MinSampleSeconds {
		return n, s
	}
	n = min(n, max(2, int(budget/MinSampleSeconds)))
	return n, max(MinSampleSeconds, budget/float64(n))
}

// DefaultCheckEvery is the default CheckEvery: every 11th frame scores
// the whole file at about a tenth of the cost of every frame, closely
// enough for a mean and a worst 5% (the samples score within about 0.1
// whether every 3rd frame or every frame is counted). It is odd so that it
// doesn't line up with SVT-AV1's frame hierarchy: an even step skips the
// odd frames, the least important ones, and with temporal filtering off
// scored about 2 points high.
const DefaultCheckEvery = 11

func (o EncodeOptions) needsSamples() bool {
	return o.TargetVMAF > 0
}

// GrainLabel names a film-grain setting.
func GrainLabel(g int) string {
	switch g {
	case FilmGrainKeep:
		return "keep real grain"
	}
	return strconv.Itoa(g)
}

// Mode describes how quality is chosen, e.g. for a summary line.
func (o EncodeOptions) Mode() string {
	grain := GrainLabel(o.FilmGrain)
	if !o.TemporalFilter && o.FilmGrain != FilmGrainKeep {
		grain += ", temporal filtering off"
	}
	if o.TargetVMAF > 0 {
		m := fmt.Sprintf("target VMAF %g, worst 5%% of frames ≥ %g (CRF %d–%d), speed %d, film grain %s", o.TargetVMAF, o.TargetVMAF-o.LowVMAFMargin, o.MinCRF, o.MaxCRF, o.Preset, grain)
		if o.SpreadMargin > 0 {
			m += fmt.Sprintf(", samples beating it by %g× their spread", o.SpreadMargin)
		}
		if o.StartMargin > 0 && o.StartSampleSeconds > 0 {
			m += fmt.Sprintf(" and %g× how far the start sample trails them", o.StartMargin)
			if o.StartSampleMinMinutes > 0 {
				m += fmt.Sprintf(" (files from %g minutes)", o.StartSampleMinMinutes)
			}
		}
		if o.MaxRaise > 0 && (o.SpreadMargin > 0 || o.StartMargin > 0 && o.StartSampleSeconds > 0) {
			m += fmt.Sprintf(" (at most %g in all)", o.MaxRaise)
		}
		if o.SearchAim > 0 {
			m += fmt.Sprintf(", search aiming for VMAF %g", o.TargetVMAF+o.SearchAim)
		}
		if o.MaxEncodeRatio > 0 {
			if o.EncodeRatioPerGB > 0 {
				m += fmt.Sprintf(", time budget %g× the running time per GiB of original (%g×–%g×), faster speeds past it", o.EncodeRatioPerGB, min(minEncodeRatio, o.MaxEncodeRatio), o.MaxEncodeRatio)
			} else {
				m += fmt.Sprintf(", time budget %g× the running time, faster speeds past it", o.MaxEncodeRatio)
			}
		}
		if o.CheckEvery > 0 {
			m += ", each encode checked on " + CheckStage(o.CheckEvery)
		}
		if k := o.FourKMode(); k != "" {
			m += "; " + k
		}
		return m
	}
	return fmt.Sprintf("fixed CRF %d, speed %d, film grain %s", o.CRF, o.Preset, grain)
}

// EncodeStatus is what happened to one file.
type EncodeStatus string

const (
	EncodeQueued    EncodeStatus = "queued" // will be encoded (also the dry-run result)
	EncodeDone      EncodeStatus = "encoded"
	EncodeSkipped   EncodeStatus = "skipped"
	EncodeFailed    EncodeStatus = "failed"
	EncodeCancelled EncodeStatus = "cancelled"
)

// EncodeJob is one file in Original.
type EncodeJob struct {
	Key    string
	Source *FileEntry
	Dest   string // final path in New (always .mkv)
	Status EncodeStatus
	Note   string
	Info   *MediaInfo
	// Chosen settings, filled in as the job runs.
	CRF       int
	FilmGrain int
	// TemporalFilter is the temporal-filtering setting used, after the
	// folder's batch file.
	TemporalFilter bool
	// Speed is the SVT-AV1 preset used.
	Speed int
	// TimeRatio is the encode time predicted from the samples, as a
	// multiple of the running time.
	TimeRatio float64
	// lost: the search stopped early because even a CRF below the
	// target would lose the comparison (see searcher.loses).
	lost bool
	// Settled notes what the search found beyond the CRF: an encode over
	// its time budget, or a search stopped because the file would lose.
	Settled string
	// CRFFrom says how the CRF was chosen: FromFixed, FromSearch,
	// FromBatch or FromCache.
	CRFFrom string
	// VMAF and LowVMAF (worst 5% of frames) come from the sample encodes,
	// and PredictedPercent is the AV1 video size they showed as a
	// percentage of the original's video (0 if none).
	VMAF, LowVMAF    float64
	PredictedPercent float64
	// PredictedBytes is the whole AV1 file (audio and subtitles included)
	// the samples predict; 0 if not predicted.
	PredictedBytes int64
	// ExtraSamples is how many extra samples re-checked a close call.
	ExtraSamples int
	// Traits describe the original's picture, measured on the search's
	// samples (nil when no samples were taken, e.g. a search answered from
	// the cache). Spread is how the finished file's frame scores spread in
	// the quality check (nil without one).
	Traits *ContentTraits
	Spread *VMAFSpread
	// TargetVMAF is the file's own target, when it differs from the run's
	// (a 4K source, see Target4KPlus); 0 otherwise.
	TargetVMAF float64
	// NearMiss marks a file kept although it fell short in the quality
	// check, by too little to be worth a redo (see NearMissVMAF).
	NearMiss bool
	// NotWorth marks a file skipped because its predicted AV1 size would
	// lose the comparison.
	NotWorth bool
	// Group is the batch the file belongs to (see GroupKey), in target mode.
	Group      string
	OutputSize int64
	// CheckVMAF and CheckLowVMAF are the finished file's scores from the
	// quality check (see CheckEvery), on every CheckedEvery-th frame (0:
	// not checked). CheckShort says they fall short of the target.
	CheckVMAF, CheckLowVMAF float64
	CheckedEvery            int
	CheckShort              bool
	// CheckV1VMAF and CheckV1LowVMAF are the same frames scored with the
	// VMAF v1 model CheckV1Model, for comparison only: nothing is decided
	// on them. CheckV1Model is empty when they weren't scored (see
	// vmafV1Model).
	CheckV1VMAF, CheckV1LowVMAF float64
	CheckV1Model                string
	// ReusedTries and NewTries count the CRFs its searches took from
	// saved measurements and the ones they encoded.
	ReusedTries, NewTries int
	// Redos counts the times the file was searched and encoded again
	// after falling short in the quality check (at most maxRedos).
	Redos int
	// EncodeTime is the time spent on the file: search and full encode.
	EncodeTime time.Duration
	// Where EncodeTime went, for the telemetry: SearchTime is the quality
	// search (samples, their encodes and scores, close-call re-checks and
	// redo searches), SampleEncodeTime the part of it spent encoding
	// samples, FullEncodeTime the ffmpeg runs of the whole file and
	// CheckTime the quality checks of the finished file.
	SearchTime, SampleEncodeTime, FullEncodeTime, CheckTime time.Duration
	// The part of those that redos cost: their searches, and the full
	// encodes, checks and verifying of the attempts they threw away. The
	// file's time less these is what it takes when its first pick holds.
	// RedoSampleEncodeTime is the part of RedoSearchTime spent encoding
	// samples (inside SampleEncodeTime too).
	RedoSearchTime, RedoEncodeTime, RedoCheckTime, RedoVerifyTime time.Duration
	RedoSampleEncodeTime                                          time.Duration
	// Stages times the steps that SearchTime and the rest are made of.
	Stages StageTimes
	// Remuxed says the full encode only copied in the search's encode of
	// the whole video (a file short enough to be sampled whole).
	Remuxed bool
	// StartCRF is the CRF the file's first search started from (its batch
	// group's CRF when StartFrom is FromBatch), with the whole file its
	// samples predicted there (StartBytes, 0 if not measured) and whether
	// it reached the target (StartPassed). Comparing them with the pick
	// shows what searching each file saves over reusing the group's CRF.
	StartCRF    int
	StartFrom   string
	StartBytes  int64
	StartVMAF   float64
	StartPassed bool

	sizes sampleSizes
	// Landed says the search picked CRF without encoding the samples
	// there: VMAF, LowVMAF and the predictions follow from neighbouring
	// CRFs (see LandWithin).
	Landed bool
	// points are the CRFs the first search measured (and the one it landed
	// on, see Landed), at the speed it settled on, for a redo to step from
	// (see redoStep).
	points map[int]sampleResult
	// firstGap and firstLowGap are how much the samples overrated the
	// first encode in the quality check, on the mean and the worst 5%.
	firstGap, firstLowGap float64
	// reuse is the search's encode of the whole video at the chosen CRF,
	// for a file short enough to be sampled whole: the full encode only
	// adds the audio and subtitles to it.
	reuse string
}

// sampleSizes adds up the sample encodes behind a prediction.
type sampleSizes struct {
	Src     int64   `json:"src_bytes"`
	Enc     int64   `json:"enc_bytes"`
	Seconds float64 `json:"seconds"`
}

func (s sampleSizes) add(o sampleSizes) sampleSizes {
	return sampleSizes{s.Src + o.Src, s.Enc + o.Enc, s.Seconds + o.Seconds}
}

func (s sampleSizes) percent() float64 {
	if s.Src <= 0 {
		return 0
	}
	return float64(s.Enc) / float64(s.Src) * 100
}

// predictBytes estimates the whole AV1 file: the original with its video
// (at the samples' bitrate) shrunk to the samples' ratio. Audio and
// subtitles are copied, so they stay the same size.
func (s sampleSizes) predictBytes(fileSize int64, duration float64) int64 {
	if s.Src <= 0 || s.Seconds <= 0 || duration <= 0 {
		return 0
	}
	video := math.Min(float64(fileSize), float64(s.Src)/s.Seconds*duration)
	return int64(float64(fileSize) - video*(1-float64(s.Enc)/float64(s.Src)))
}

// Name is the path shown in reports.
func (j *EncodeJob) Name() string { return j.Source.Rel }

func (j *EncodeJob) addNote(s string) {
	if j.Note != "" {
		j.Note += "; "
	}
	j.Note += s
}

// EncodePlan lists what an encode run will do.
type EncodePlan struct {
	OriginalRoot, NewRoot, OutputRoot string
	Options                           EncodeOptions
	Jobs                              []*EncodeJob
	Warnings                          []Warning
}

// Queued returns the jobs still to encode.
func (p *EncodePlan) Queued() []*EncodeJob {
	var out []*EncodeJob
	for _, j := range p.Jobs {
		if j.Status == EncodeQueued {
			out = append(out, j)
		}
	}
	return out
}

// BuildEncodePlan scans Original and decides which files to encode into
// New. A file is skipped when New already has a file with the same name
// (any extension), or when output (optional) already has one, i.e. an
// earlier comparison already moved it there. That makes a run resumable:
// run it again and only the files not yet encoded are done. opts.Only
// leaves every other file out of the plan.
func BuildEncodePlan(original, newDir, output string, opts EncodeOptions) (*EncodePlan, error) {
	if err := opts.validate(); err != nil {
		return nil, err
	}
	if info, err := os.Stat(original); err != nil || !info.IsDir() {
		return nil, fmt.Errorf("Original folder does not exist or is not a folder: %s", original)
	}
	o, n := absResolved(original), absResolved(newDir)
	if within(n, o) || within(o, n) {
		return nil, errors.New("New folder must not be inside, contain, or equal the Original folder")
	}
	exts := extSet(Options{Extensions: opts.Extensions, AllFiles: opts.AllFiles})
	origScan, err := ScanFolder(original, "Original", exts)
	if err != nil {
		return nil, fmt.Errorf("scanning Original folder: %w", err)
	}
	if err := keepOnly(origScan, original, opts.Only); err != nil {
		return nil, err
	}
	plan := &EncodePlan{OriginalRoot: original, NewRoot: newDir, OutputRoot: output, Options: opts, Warnings: origScan.Warnings}
	existing := map[string]string{} // key -> where it already is
	for _, side := range []struct{ label, dir string }{{"New", newDir}, {"Output", output}} {
		if side.dir == "" {
			continue
		}
		if info, err := os.Stat(side.dir); err != nil || !info.IsDir() {
			continue
		}
		// Every file counts here, whatever its extension.
		scan, err := ScanFolder(side.dir, side.label, nil)
		if err != nil {
			return nil, fmt.Errorf("scanning %s folder: %w", side.label, err)
		}
		for k, f := range scan.Files {
			if _, ok := existing[k]; !ok {
				existing[k] = side.label + " (" + f.Rel + ")"
			}
		}
		for k, fs := range scan.Dupes {
			if _, ok := existing[k]; !ok {
				existing[k] = side.label + " (" + fs[0].Rel + ")"
			}
		}
	}
	keys := make([]string, 0, len(origScan.Files)+len(origScan.Dupes))
	for k := range origScan.Files {
		keys = append(keys, k)
	}
	for k := range origScan.Dupes {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		src := origScan.Files[k]
		j := &EncodeJob{Key: k, Status: EncodeQueued}
		if dupes := origScan.Dupes[k]; dupes != nil {
			j.Source = dupes[0]
			var names []string
			for _, d := range dupes {
				names = append(names, d.Rel)
			}
			j.Status = EncodeSkipped
			j.Note = "Ambiguous: several files share this name with different extensions: " + strings.Join(names, ", ")
		} else {
			j.Source = src
		}
		rel := strings.TrimSuffix(j.Source.Rel, filepath.Ext(j.Source.Rel)) + ".mkv"
		j.Dest = filepath.Join(newDir, filepath.FromSlash(rel))
		if where, ok := existing[k]; ok && j.Status == EncodeQueued {
			j.Status = EncodeSkipped
			j.Note = "Already done: found in " + where
		}
		plan.Jobs = append(plan.Jobs, j)
	}
	return plan, nil
}

// absResolved is an absolute path with symlinks resolved as far as the
// path exists.
func absResolved(p string) string {
	a, err := filepath.Abs(p)
	if err != nil {
		return filepath.Clean(p)
	}
	rest := ""
	for cur := a; ; {
		if r, err := filepath.EvalSymlinks(cur); err == nil {
			return filepath.Join(r, rest)
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return a
		}
		rest = filepath.Join(filepath.Base(cur), rest)
		cur = parent
	}
}

// EncodeEventKind says what an EncodeEvent reports.
type EncodeEventKind int

const (
	// EncodeJobStarted is sent before a file is handled.
	EncodeJobStarted EncodeEventKind = iota
	// EncodeSearchStep reports one CRF tried by the search (CRF, VMAF,
	// Percent = predicted size as % of the original's video).
	EncodeSearchStep
	// EncodeRecheck says a close call is being re-checked with extra
	// samples (Percent = how many) before the file is skipped.
	EncodeRecheck
	// EncodeProgress reports progress of the full encode (Percent, Speed).
	EncodeProgress
	// EncodeJobFinished is sent once a file is handled; Job.Status is final.
	EncodeJobFinished
	// EncodeStage reports what the quality search is running right now
	// (Stage, CRF) and how far that one ffmpeg run is (Percent).
	EncodeStage
	// EncodeSearchDone reports the search's pick (CRF -1: none) and why
	// (Stage), with the same figures as EncodeSearchStep.
	EncodeSearchDone
	// EncodeCheck reports progress of the quality check of the finished
	// file (Percent; Stage says which frames).
	EncodeCheck
	// EncodeSearchNote explains a turn the search took between CRF tries
	// (Stage): a change of speed and why, a result from the cache, a stop.
	EncodeSearchNote
	// EncodePauseRequest says a pause after the file in progress was
	// asked for (Paused, by Note: "app", "dashboard", "command line") or
	// called off (!Paused). See RequestPause.
	EncodePauseRequest
	// EncodePaused says the run paused between files, after the file
	// named in Stage ("" if none was done yet), asked for by Note.
	EncodePaused
	// EncodeResumed says the run carries on after a pause of Time.
	EncodeResumed
)

// EncodeEvent reports progress during RunEncode. Like Event it carries no
// UI types.
type EncodeEvent struct {
	Kind         EncodeEventKind
	Index, Total int // 1-based position among queued jobs
	Job          *EncodeJob
	CRF          int
	VMAF         float64
	LowVMAF      float64 // 5th percentile of frame scores
	Percent      float64
	Speed        string
	// Stage describes an EncodeStage, e.g. "encoding sample 2 of 4", or
	// why an EncodeSearchDone picked its CRF.
	Stage string
	// Tested, on an estimate's EncodeJobStarted, describes the file
	// tested for its batch group (see TestedFileLine). It is set where
	// the job is worked on, so a UI on another goroutine can show it.
	Tested string
	// Why says, for an EncodeSearchStep, why the search tried this CRF,
	// e.g. "start (start CRF 30)" or "between CRF 30 ✓ and 42 ✗".
	Why string
	// For EncodeSearchStep and EncodeSearchDone: the SVT-AV1 speed, the
	// whole AV1 file predicted from the samples, and its encode time, also
	// as a multiple of the running time. AllFrames says the scores are
	// from every frame (the pick's re-score), not every 3rd. MeanPass and
	// LowPass say whether the mean VMAF and the worst 5% of frames reach
	// the target (both: the CRF passes).
	SVTSpeed  int
	MeanPass  bool
	LowPass   bool
	Bytes     int64
	Time      time.Duration
	Ratio     float64
	AllFrames bool
	// Samples, for an EncodeSearchStep, are each sample's own scores and
	// sizes (nil for a saved measurement).
	Samples []SampleScore
	// Done estimates how much of the current file is done, 0 to 1, for
	// EncodeStage and EncodeProgress: the search and the full encode
	// together.
	Done float64
	// Paused is set on EncodePaused, and on an EncodePauseRequest that
	// asks for a pause; Note says who asked.
	Paused bool
	Note   string
}

// EncodeRunOptions control RunEncode.
type EncodeRunOptions struct {
	DryRun  bool
	OnEvent func(EncodeEvent)
	// SearchLog, if set, gets every file's search table and result.
	SearchLog *SearchLog
	// Log, if set, records scores, decisions, errors and each encode (see
	// OpenEncodeLog).
	Log *safety.RunLog
	// Version goes on the run's telemetry record (see TelemetryFile).
	Version string
}

// ErrTools marks a CheckTools failure: ffmpeg or ffprobe is missing, can't
// run, or lacks SVT-AV1 or VMAF. Front ends use it to offer a fix.
var ErrTools = errors.New("no suitable ffmpeg")

// toolsError is a CheckTools failure; it matches ErrTools.
type toolsError struct{ msg string }

func (e *toolsError) Error() string        { return e.msg }
func (e *toolsError) Is(target error) bool { return target == ErrTools }

// where names a program with the full path it resolves to, when that
// differs, e.g. "ffmpeg (/usr/bin/ffmpeg)".
func where(program string) string {
	if p, err := exec.LookPath(program); err == nil && p != program {
		return fmt.Sprintf("%s (%s)", program, p)
	}
	return program
}

// ffmpegVersion is the first line of "ffmpeg -version", for the log.
func ffmpegVersion(ctx context.Context, ffmpeg string) string {
	out, err := exec.CommandContext(ctx, ffmpeg, "-version").Output()
	if err != nil {
		return "version unknown"
	}
	line, _, _ := strings.Cut(strings.TrimSpace(string(out)), "\n")
	return strings.TrimSpace(line)
}

// CheckTools verifies that ffmpeg and ffprobe run and that ffmpeg has the
// SVT-AV1 encoder, and the VMAF filter when the search needs it. Its errors
// match ErrTools.
func CheckTools(ctx context.Context, opts EncodeOptions) error {
	if _, err := exec.LookPath(opts.FFprobe); err != nil {
		return &toolsError{fmt.Sprintf("ffprobe not found (%s)", opts.FFprobe)}
	}
	out, err := exec.CommandContext(ctx, opts.FFmpeg, "-hide_banner", "-encoders").Output()
	if err != nil {
		if _, lerr := exec.LookPath(opts.FFmpeg); lerr != nil {
			return &toolsError{fmt.Sprintf("ffmpeg not found (%s)", opts.FFmpeg)}
		}
		return &toolsError{fmt.Sprintf("%s could not be run: %v", where(opts.FFmpeg), err)}
	}
	if !strings.Contains(string(out), "libsvtav1") {
		return &toolsError{fmt.Sprintf("%s has no SVT-AV1 encoder (libsvtav1)", where(opts.FFmpeg))}
	}
	if opts.TargetVMAF > 0 {
		out, err := exec.CommandContext(ctx, opts.FFmpeg, "-hide_banner", "-filters").Output()
		if err != nil {
			return &toolsError{fmt.Sprintf("%s could not list its filters: %v", where(opts.FFmpeg), err)}
		}
		if !strings.Contains(string(out), "libvmaf") {
			return &toolsError{fmt.Sprintf("%s has no VMAF filter (libvmaf), which the quality search needs; a fixed CRF (--crf) works without it", where(opts.FFmpeg))}
		}
	}
	return nil
}

// CheckVMAF scores a tiny generated clip against itself with each VMAF
// model encode uses, so an ffmpeg without them built in is caught at
// install time instead of partway through a batch.
func CheckVMAF(ctx context.Context, ffmpeg string) error {
	for _, model := range []string{"vmaf_v0.6.1", "vmaf_4k_v0.6.1"} {
		src := "testsrc2=s=64x64:d=0.2"
		cmd := exec.CommandContext(ctx, ffmpeg, "-hide_banner", "-loglevel", "error", "-nostdin",
			"-f", "lavfi", "-i", src, "-f", "lavfi", "-i", src,
			"-lavfi", "[0:v][1:v]libvmaf=model=version="+model, "-f", "null", "-")
		if out, err := cmd.CombinedOutput(); err != nil {
			return &toolsError{fmt.Sprintf("%s could not run VMAF with the %s model: %v %s", where(ffmpeg), model, err, strings.TrimSpace(string(out)))}
		}
	}
	return nil
}

// RunEncode encodes every queued job. Each file is written to a hidden
// temporary name in New and renamed into place only when ffmpeg finishes,
// so New never holds a half-encoded file under its real name. When ctx is
// cancelled, ffmpeg is stopped, its partial file removed, the remaining
// jobs are marked cancelled, and ctx.Err() is returned. Re-running the same
// plan later picks up where it stopped.
func RunEncode(ctx context.Context, plan *EncodePlan, opts EncodeRunOptions) (runErr error) {
	log := opts.Log
	var tel *telemetryLog
	var pause *pauseGate
	var emitMu sync.Mutex // a frozen ffmpeg's watcher emits too
	emit := func(e EncodeEvent) {
		if e.Kind != EncodePauseRequest && e.Kind != EncodePaused && e.Kind != EncodeResumed {
			pause.poll() // notices a pause asked for while a file runs
		}
		emitMu.Lock()
		defer emitMu.Unlock()
		logEncodeEvent(log, e)
		opts.SearchLog.Event(e)
		tel.event(e)
		if opts.OnEvent != nil {
			opts.OnEvent(e)
		}
	}
	todo := plan.Queued()
	if opts.DryRun || len(todo) == 0 {
		return nil
	}
	tel = openTelemetry(ctx, plan.NewRoot, "encode", opts.Version, plan.Options.FFmpeg, time.Now())
	defer func() { tel.run(plan.Options, opts.Version, todo, plan.Jobs, ctx, runErr) }()
	stop := func(reason string, err error) error {
		for _, j := range todo {
			if j.Status == EncodeQueued {
				j.Status = EncodeCancelled
				j.addNote("Run stopped before this file: " + reason)
			}
		}
		log.Event("error", "", "Run stopped: "+reason, nil)
		return err
	}
	if err := CheckTools(ctx, plan.Options); err != nil {
		if ctx.Err() != nil {
			cancelRest(todo)
			return ctx.Err()
		}
		return stop(err.Error(), err)
	}
	log.Event("tools", "", "Using "+where(plan.Options.FFmpeg)+": "+ffmpegVersion(ctx, plan.Options.FFmpeg),
		map[string]any{"ffmpeg": plan.Options.FFmpeg, "ffprobe": plan.Options.FFprobe})
	// A compare run moving files out of these folders, or a second encode,
	// must not run at the same time.
	unlock, skipped, err := safety.Lock("filecompare encode", plan.OriginalRoot, plan.NewRoot)
	if err != nil {
		return stop(err.Error(), err)
	}
	defer unlock()
	for _, s := range skipped {
		log.Event("warning", "", "Could not lock "+s+" (read-only?); continuing without its lock", nil)
	}
	logSkippedBefore(log, plan)
	batch := loadBatchState(plan)
	pause = startPause(plan.NewRoot, emit)
	defer pause.close()
	ctx = withPause(ctx, pause)
	if tel != nil {
		tel.pause = pause
	}
	for i, j := range todo {
		ev := EncodeEvent{Index: i + 1, Total: len(todo), Job: j}
		if i > 0 {
			// Between files: pause here if asked to (see RequestPause).
			_ = pause.wait(ctx, "between files", todo[i-1].Name()) // a stop while paused is handled below
		}
		if ctx.Err() != nil {
			cancelRest(todo[i:])
			return ctx.Err()
		}
		ev.Kind = EncodeJobStarted
		emit(ev)
		err := encodeOne(ctx, plan, batch, j, log, func(e EncodeEvent) {
			e.Index, e.Total, e.Job = ev.Index, ev.Total, j
			emit(e)
		}, nil)
		switch {
		case err == nil:
		case ctx.Err() != nil:
			j.Status = EncodeCancelled
			j.addNote("Encode cancelled" + causeText(ctx) + "; partial file removed")
		default:
			j.Status = EncodeFailed
			j.addNote(err.Error())
		}
		ev.Kind = EncodeJobFinished
		emit(ev)
		if j.Status == EncodeCancelled {
			log.Event("cancelled", j.Source.Rel, "Run cancelled"+causeText(ctx), nil)
			cancelRest(todo[i+1:])
			return ctx.Err()
		}
		if errors.Is(err, ErrNotEnoughSpace) {
			return stop(err.Error(), err)
		}
	}
	return nil
}

// Skip reasons, as SkipReason gives them.
const (
	SkipAlreadyDone = "already done"
	SkipNotWorth    = "not worth encoding"
	SkipAV1         = "already AV1"
	SkipDolbyVision = "Dolby Vision 5"
	SkipAmbiguous   = "ambiguous name"
	SkipOutOfReach  = "target out of reach"
	SkipDestExists  = "already in New"
	SkipOther       = "other"
)

// SkipReason is why a skipped job was skipped, in a few words ("" for a
// job that wasn't).
func SkipReason(j *EncodeJob) string {
	if j.Status != EncodeSkipped {
		return ""
	}
	for _, r := range []struct{ prefix, reason string }{
		{"Already done", SkipAlreadyDone}, {"Already AV1", SkipAV1}, {"Dolby Vision", SkipDolbyVision},
		{"Ambiguous", SkipAmbiguous}, {"VMAF ", SkipOutOfReach}, {"Destination already exists", SkipDestExists},
	} {
		if strings.HasPrefix(j.Note, r.prefix) {
			return r.reason
		}
	}
	if j.NotWorth {
		return SkipNotWorth
	}
	return SkipOther
}

// SkipCounts counts the skipped jobs by SkipReason.
func SkipCounts(jobs []*EncodeJob) map[string]int {
	c := map[string]int{}
	for _, j := range jobs {
		if r := SkipReason(j); r != "" {
			c[r]++
		}
	}
	return c
}

// SkipText lists skip counts, most first: "120 already done, 2 ambiguous
// name".
func SkipText(c map[string]int) string {
	keys := make([]string, 0, len(c))
	for k := range c {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(a, b int) bool {
		if c[keys[a]] != c[keys[b]] {
			return c[keys[a]] > c[keys[b]]
		}
		return keys[a] < keys[b]
	})
	parts := make([]string, len(keys))
	for i, k := range keys {
		parts[i] = fmt.Sprintf("%d %s", c[k], k)
	}
	return strings.Join(parts, ", ")
}

// logSkippedBefore logs the files the plan skipped before the run: a
// count by reason, and each one other than those already done.
func logSkippedBefore(log *safety.RunLog, plan *EncodePlan) {
	var before []*EncodeJob
	for _, j := range plan.Jobs {
		if j.Status == EncodeSkipped {
			before = append(before, j)
		}
	}
	if len(before) == 0 {
		return
	}
	c := SkipCounts(before)
	log.Event("skip", "", fmt.Sprintf("Skipping %d files before starting: %s", len(before), SkipText(c)), map[string]any{"skipped_before": c})
	for _, j := range before {
		if SkipReason(j) != SkipAlreadyDone {
			log.Event("skip", j.Name(), j.Note, map[string]any{"reason": SkipReason(j), "original_bytes": j.Source.Size})
		}
	}
}

func cancelRest(jobs []*EncodeJob) {
	for _, j := range jobs {
		j.Status = EncodeCancelled
		j.addNote("Run cancelled before this file")
	}
}

// causeText says why ctx was cancelled, e.g. " (stopped in the app:
// esc, then y)", when the canceller gave a reason (context.WithCancelCause);
// else "".
func causeText(ctx context.Context) string {
	if c := context.Cause(ctx); c != nil && !errors.Is(c, context.Canceled) && !errors.Is(c, context.DeadlineExceeded) {
		return " (" + c.Error() + ")"
	}
	return ""
}

// uses4KModel reports whether info is scored with VMAF's 4K model: its
// longer side is over 2560, so portrait 4K counts like landscape. (Until
// 0.4.32 only the width counted, and portrait 4K was treated as 1080p.)
func uses4KModel(info *MediaInfo) bool { return info != nil && max(info.Width, info.Height) > 2560 }

// highFrameRate is the frame rate from which VMAF v1's high-frame-rate
// models are used: Netflix calibrated them for about 50 and 60 fps.
const highFrameRate = 48

// vmafV1Model is the VMAF v1 model that scores a file of info beside the
// current one in the quality check: the 1080p model, or the 4K one that is
// closest to vmaf_4k_v0.6.1 where that is used. It is empty for HDR, whose
// v1 models need a conversion this check doesn't set up; the SDR models'
// scores mean nothing there.
func vmafV1Model(info *MediaInfo) string {
	if info == nil || info.HDR() {
		return ""
	}
	name := "vmaf_v1.0.16_"
	if info.FrameRate >= highFrameRate {
		name += "hfr_"
	}
	if uses4KModel(info) {
		return name + "1d5h_2160"
	}
	return name + "3d0h"
}

// for4K is o for a file of info: for a 4K source, the target raised by
// Target4KPlus and temporal filtering off unless TemporalFilter4K or the
// folder's settings keep it.
func (o EncodeOptions) for4K(info *MediaInfo) EncodeOptions {
	if !uses4KModel(info) {
		return o
	}
	if o.TargetVMAF > 0 {
		o.TargetVMAF += o.Target4KPlus
	}
	if !o.tfSet && !o.TemporalFilter4K {
		o.TemporalFilter = false
	}
	return o
}

// fourKNote says how a 4K source's settings o differ from the run's
// (see for4K), e.g. "4K source: target VMAF 95 (93 + 2), temporal
// filtering off"; "" when they don't.
func fourKNote(run, o EncodeOptions, info *MediaInfo) string {
	if !uses4KModel(info) {
		return ""
	}
	var parts []string
	if o.TargetVMAF != run.TargetVMAF {
		parts = append(parts, fmt.Sprintf("target VMAF %g (%g + %g)", o.TargetVMAF, run.TargetVMAF, o.TargetVMAF-run.TargetVMAF))
	}
	if run.TemporalFilter && !o.TemporalFilter {
		parts = append(parts, "temporal filtering off")
	}
	if len(parts) == 0 {
		return ""
	}
	return "4K source: " + strings.Join(parts, ", ")
}

// FourKMode is the 4K part of a settings summary, e.g. "4K sources: VMAF
// 95, temporal filtering off"; "" when 4K sources get the same settings.
func (o EncodeOptions) FourKMode() string {
	var parts []string
	if o.TargetVMAF > 0 && o.Target4KPlus > 0 {
		parts = append(parts, fmt.Sprintf("VMAF %g", o.TargetVMAF+o.Target4KPlus))
	}
	if o.TemporalFilter && !o.TemporalFilter4K && o.FilmGrain != FilmGrainKeep {
		parts = append(parts, "temporal filtering off")
	}
	if len(parts) == 0 {
		return ""
	}
	return "4K sources: " + strings.Join(parts, ", ")
}

// prepareJob reads the file's settings and video, and skips it (setting
// its status) when it can't or needn't be encoded, before any samples.
func prepareJob(ctx context.Context, plan *EncodePlan, j *EncodeJob) (EncodeOptions, error) {
	o, err := applyBatchSettings(plan.Options, plan.OriginalRoot, j.Source.Rel)
	if err != nil {
		return o, err
	}
	probeStart := time.Now()
	info, err := Probe(ctx, o.FFprobe, j.Source.Path)
	defer func() { j.Stages.Probe += since(ctx, probeStart) }() // with the HDR10 probe
	if err != nil {
		return o, err
	}
	j.Info = info
	if o4 := o.for4K(info); o4.TargetVMAF != o.TargetVMAF {
		j.TargetVMAF, o = o4.TargetVMAF, o4
	} else {
		o = o4
	}
	if info.Codec == "av1" {
		j.Status = EncodeSkipped
		j.Note = "Already AV1; not re-encoded"
		return o, nil
	}
	if info.DolbyVision == 5 {
		j.Status = EncodeSkipped
		j.Note = "Dolby Vision profile 5 has no HDR10 fallback, so the AV1 colours would be wrong; not encoded"
		return o, nil
	}
	// Read HDR10 metadata whenever the video could carry it: some files
	// have it without tagging the transfer function on the stream.
	if info.HDR() || strings.Contains(info.PixFmt, "10") || strings.Contains(info.PixFmt, "12") {
		if err := ProbeHDR10(ctx, o.FFprobe, j.Source.Path, info); err != nil {
			return o, err
		}
	}
	j.CRF, j.FilmGrain, j.CRFFrom, j.Speed = o.CRF, o.FilmGrain, FromFixed, o.Preset
	j.TemporalFilter = o.TemporalFilter
	if note := tooLeanToEncode(o, j.Source.Size, info); note != "" {
		j.Status, j.NotWorth, j.Note = EncodeSkipped, true, note
	}
	return o, nil
}

// encodeOne prepares, searches and encodes one file. With afterSearch set it
// stops once the CRF is chosen and the file is judged worth encoding (or
// skipped), and calls afterSearch for a file worth encoding while the
// search's work folder (and j.reuse) still exists.
func encodeOne(ctx context.Context, plan *EncodePlan, batch *batchState, j *EncodeJob, log *safety.RunLog, emit func(EncodeEvent), afterSearch func(*EncodeJob) error) error {
	start := time.Now()
	defer func() { j.EncodeTime = since(ctx, start) }()
	o, err := prepareJob(ctx, plan, j)
	if err != nil || j.Status == EncodeSkipped {
		return err
	}
	info := j.Info
	if note := fourKNote(plan.Options, o, info); note != "" {
		emit(EncodeEvent{Kind: EncodeSearchNote, Stage: note})
	}

	// Progress over the whole file: the search's share is its expected
	// video encoded (about four tries of the samples, plus scoring)
	// against the full encode's.
	searchShare, searched := 0.0, false
	if o.TargetVMAF > 0 {
		n, each := o.samplePlan(info)
		secs, full := float64(n)*each, info.Duration
		if wholeFileSample(o, info) {
			secs, full = info.Duration, 0
		}
		search := 4 * secs / (1 - vmafShare)
		searchShare = search / math.Max(search+full, 1e-9)
	}
	// The quality check decodes both files again but encodes nothing.
	checkShare := 0.0
	if o.TargetVMAF > 0 && o.CheckEvery > 0 {
		checkShare = 0.15
	}
	jobEmit := emit
	emit = func(e EncodeEvent) {
		switch e.Kind {
		case EncodeStage, EncodeSearchStep:
			searched = true
			e.Done *= searchShare
		case EncodeProgress, EncodeCheck:
			w := searchShare
			if !searched {
				w = 0
			}
			part := e.Percent / 100
			if e.Kind == EncodeProgress {
				part *= 1 - checkShare
			} else {
				part = 1 - checkShare + part*checkShare
			}
			e.Done = w + (1-w)*part
		}
		jobEmit(e)
	}

	if o.TargetVMAF > 0 {
		searchStart, searching := time.Now(), true
		defer func() {
			if searching { // the search ended early: an error or a skip
				j.SearchTime += since(ctx, searchStart)
			}
		}()
		work, err := os.MkdirTemp("", "filecompare-encode-")
		if err != nil {
			return err
		}
		defer func() { _ = os.RemoveAll(work) }()
		fp := o.fingerprint()
		// The search may have to beat the target by a margin; the
		// quality check and the rest still judge the target itself.
		so, plain := o, false
		if gap, lowGap, why := batch.safeMargin(j, plan.OriginalRoot); gap > 0 {
			so.TargetVMAF = o.TargetVMAF + gap
			// The floor rises by lowGap; past the target (a negative margin)
			// when the worst 5% is overrated by more than the mean.
			so.LowVMAFMargin = o.LowVMAFMargin + gap - lowGap
			emit(EncodeEvent{Kind: EncodeSearchNote, Stage: why})
		}
		crf, err := chooseQuality(ctx, so, plan, batch, j, work, emit, nil)
		if err == nil && crf < 0 && so.TargetVMAF != o.TargetVMAF {
			// Out of reach with the margin: settle for the target.
			emit(EncodeEvent{Kind: EncodeSearchNote, Stage: "the margin is out of reach: searching for the target itself"})
			crf, err = chooseQuality(ctx, o, plan, batch, j, work, emit, nil)
		}
		if err == nil && crf < 0 && o.raisesBar() && j.VMAF >= o.TargetVMAF && j.LowVMAF >= o.TargetVMAF-o.LowVMAFMargin {
			// The samples reach the target and miss only the bar raised above
			// it: no reason to give the file up. The quality check judges the
			// whole file.
			note := fmt.Sprintf("the samples reach VMAF %.1f, but not the bar set above the target %g because they disagree: searched for the target itself", j.VMAF, o.TargetVMAF)
			emit(EncodeEvent{Kind: EncodeSearchNote, Stage: note})
			o, plain, j.reuse = o.plainBar(), true, ""
			fp = o.fingerprint()
			crf, err = chooseQuality(ctx, o, plan, batch, j, work, emit, nil)
			j.addNote(note)
		}
		if err != nil {
			return err
		}
		if crf < 0 {
			j.Status = EncodeSkipped
			j.Note = fmt.Sprintf("VMAF %g not reached even at CRF %d (got %.1f); not encoded", o.TargetVMAF, o.MinCRF, j.VMAF)
			return nil
		}
		// judge takes the search's pick: it reports whether the encode is
		// worth it.
		asked := o.Preset
		judge := func(crf int) (bool, error) {
			j.CRF = crf
			o.Preset = asked
			if j.Speed > 0 { // sped up for the time budget
				o.Preset = j.Speed
			}
			rechecked := j.ExtraSamples
			worth, err := worthEncoding(ctx, o, j, emit)
			if err != nil {
				return false, err
			}
			if j.ExtraSamples != rechecked { // keep the re-check for later runs
				if err := batch.store(j, fp, j.Group, j.CRF); err != nil {
					return false, fmt.Errorf("saving the search cache: %w", err)
				}
			}
			return worth, nil
		}
		worth, err := judge(crf)
		if err != nil {
			return err
		}
		if !worth && !plain && o.plainMayWin(j) {
			// Only the bar raised above the target makes the file this big:
			// before giving it up, see whether the target itself makes it
			// small enough. The quality check judges the whole file.
			note := fmt.Sprintf("not worth encoding at the bar set above the target %g (CRF %d, %.0f%% of the original): searched for the target itself",
				o.TargetVMAF, crf, float64(j.PredictedBytes)/float64(j.Source.Size)*100)
			emit(EncodeEvent{Kind: EncodeSearchNote, Stage: note})
			o = o.plainBar()
			o.Preset, j.ExtraSamples, j.reuse = asked, 0, ""
			fp = o.fingerprint()
			if crf, err = chooseQuality(ctx, o, plan, batch, j, work, emit, nil); err != nil {
				return err
			}
			if crf >= 0 {
				if worth, err = judge(crf); err != nil {
					return err
				}
			}
			if worth {
				j.addNote(note)
			}
		}
		if !worth {
			j.Status, j.NotWorth = EncodeSkipped, true
			j.Note = fmt.Sprintf("Not worth encoding: AV1 predicted at about %s (%.0f%% of the original), which would lose the comparison at the %g%% threshold",
				HumanSize(j.PredictedBytes), float64(j.PredictedBytes)/float64(j.Source.Size)*100, o.ThresholdPercent)
			if j.ExtraSamples > 0 {
				j.Note += fmt.Sprintf(" (re-checked with %d more samples)", j.ExtraSamples)
			}
			return nil
		}
		j.SearchTime += since(ctx, searchStart)
		searching = false
	}
	if afterSearch != nil {
		err := afterSearch(j)
		j.reuse = "" // in the work folder, removed on return
		return err
	}

	if _, err := os.Lstat(j.Dest); err == nil {
		j.Status = EncodeSkipped
		j.Note = "Destination already exists; not overwritten"
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(j.Dest), 0o755); err != nil {
		return err
	}
	if err := checkEncodeSpace(j); err != nil {
		return err
	}
	tmp := partialPath(j.Dest)
	step := safety.Record{Op: "encode", Src: j.Source.Path, Dest: j.Dest, Size: j.Source.Size, State: safety.Started}
	if err := log.Step(step); err != nil {
		return fmt.Errorf("writing the run log: %w", err)
	}
	defer func() {
		step.State = safety.Done
		if j.Status != EncodeDone {
			step.State = safety.Abandoned
		}
		_ = log.Step(step)
	}()
	_ = os.Remove(tmp) // a partial left by an interrupted earlier run
	note := j.Note
	var out os.FileInfo
	lost := false // a redo's CRF would lose the comparison
	// What the attempt that is kept took; the rest is redo time.
	var lastEnc, lastCheck, lastVerify time.Duration
	defer func() {
		j.RedoEncodeTime = j.FullEncodeTime - lastEnc
		j.RedoCheckTime = j.CheckTime - lastCheck
		j.RedoVerifyTime = j.Stages.Verify - lastVerify
	}()
	for {
		e0, c0, v0 := j.FullEncodeTime, j.CheckTime, j.Stages.Verify
		out, err = encodeAndCheck(ctx, o, j, tmp, emit)
		lastEnc, lastCheck, lastVerify = j.FullEncodeTime-e0, j.CheckTime-c0, j.Stages.Verify-v0
		if err != nil {
			return err
		}
		if j.Redos == 0 && j.CheckedEvery > 0 { // how far the samples were off, for the group
			j.firstGap, j.firstLowGap = max(0, j.VMAF-j.CheckVMAF), max(0, j.LowVMAF-j.CheckLowVMAF)
		}
		if j.CheckShort && nearMiss(o, j, lastEnc) {
			j.CheckShort, j.NearMiss = false, true
			j.addNote(fmt.Sprintf("accepted as a near miss (within %g, worst 5%% within %g): a redo would take another full encode of about %s",
				o.NearMissVMAF, o.NearMissLow, lastEnc.Round(time.Minute)))
		}
		if !j.CheckShort || j.Redos == maxRedos || j.CRF <= o.MinCRF {
			break
		}
		redoStart, sampleEnc0 := time.Now(), j.SampleEncodeTime
		how := "searched again needing more from the samples"
		crf, step, stepped := 0, "", false
		if o.RedoStep && j.Redos == 0 {
			crf, step, stepped = redoStep(o, j)
		}
		if stepped {
			how = step
			emit(EncodeEvent{Kind: EncodeSearchNote, Stage: fmt.Sprintf("CRF %d fell short on the whole file (VMAF %.2f, worst 5%% %.2f; the samples said %.2f and %.2f): %s, no new search",
				j.CRF, j.CheckVMAF, j.CheckLowVMAF, j.points[j.CRF].vmaf, j.points[j.CRF].low, step)})
			j.applyStep(crf)
		} else {
			crf, err = redoSearch(ctx, o, plan, batch, j, emit)
		}
		took := since(ctx, redoStart)
		j.SearchTime += took
		j.RedoSearchTime += took
		j.RedoSampleEncodeTime += j.SampleEncodeTime - sampleEnc0
		if err != nil {
			_ = os.Remove(tmp)
			return err
		}
		if crf < 0 {
			break
		}
		_ = os.Remove(tmp)
		j.Redos++
		redo := fmt.Sprintf("Redo %d: CRF %d scored VMAF %.2f, worst 5%% %.2f on the whole file; %s: CRF %d",
			j.Redos, j.CRF, j.CheckVMAF, j.CheckLowVMAF, how, crf)
		note = joinNotes(note, redo)
		j.Note, j.CRF, j.CheckShort = note, crf, false
		emit(EncodeEvent{Kind: EncodeSearchNote, Stage: redo})
		// The lower CRF makes a bigger file: predict it again, and stop
		// if it would now lose the comparison.
		// Its close-call re-check is part of the redo's search.
		recheckStart := time.Now()
		lost, err = redoLoses(ctx, o, j, emit)
		took = since(ctx, recheckStart)
		j.SearchTime += took
		j.RedoSearchTime += took
		if err != nil {
			return err
		}
		if lost {
			break
		}
	}
	if o.TargetVMAF > 0 && j.CheckedEvery > 0 {
		batch.recordCheck(j)
	}
	if j.Redos > 0 { // later files of the group start from the CRF that held
		if err := batch.store(j, o.fingerprint(), j.Group, j.CRF); err != nil {
			_ = os.Remove(tmp)
			return fmt.Errorf("saving the search cache: %w", err)
		}
	}
	if lost {
		return nil
	}
	if _, err := os.Lstat(j.Dest); err == nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("%s appeared during the encode; not overwritten", j.Dest)
	}
	if err := os.Rename(tmp, j.Dest); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	j.OutputSize = out.Size()
	j.Status = EncodeDone
	if info.DolbyVision > 0 {
		j.addNote(fmt.Sprintf("Dolby Vision (profile %d) layer dropped; the HDR base layer is kept", info.DolbyVision))
	}
	return nil
}

// redoLoses predicts the whole file again at the CRF a redo chose (the
// samples it scored there are in j.sizes) and reports whether it would now
// lose the comparison. If so, j is skipped as not worth encoding: the
// encode that fell short is already gone, and the original stays.
func redoLoses(ctx context.Context, o EncodeOptions, j *EncodeJob, emit func(EncodeEvent)) (bool, error) {
	if j.Speed > 0 {
		o.Preset = j.Speed
	}
	worth, err := worthEncoding(ctx, o, j, emit)
	if err != nil || worth {
		return false, err
	}
	j.Status, j.NotWorth = EncodeSkipped, true
	j.addNote(fmt.Sprintf("Not worth encoding at CRF %d: AV1 predicted at about %s (%.0f%% of the original), which would lose the comparison at the %g%% threshold",
		j.CRF, HumanSize(j.PredictedBytes), float64(j.PredictedBytes)/float64(j.Source.Size)*100, o.ThresholdPercent))
	return true, nil
}

// encodeAndCheck encodes j at j.CRF into tmp, verifies it and, in target
// mode, checks its quality. On an error tmp is removed.
func encodeAndCheck(ctx context.Context, o EncodeOptions, j *EncodeJob, tmp string, emit func(EncodeEvent)) (os.FileInfo, error) {
	info := j.Info
	var checkTime time.Duration
	args := []string{"-hide_banner", "-nostdin", "-y", "-i", j.Source.Path,
		"-map", fmt.Sprintf("0:v:%d", info.VideoIndex), "-map", "0:a?", "-map", "0:s?", "-map", "0:t?",
		"-map_metadata", "0", "-map_chapters", "0"}
	args = append(args, videoArgs(o, info, j.CRF, j.FilmGrain)...)
	if j.reuse != "" {
		// The search already encoded all of the video at this CRF with
		// the same settings: take it, and the rest from the original.
		args = []string{"-hide_banner", "-nostdin", "-y", "-i", j.reuse, "-i", j.Source.Path,
			"-map", "0:v:0", "-map", "1:a?", "-map", "1:s?", "-map", "1:t?",
			"-map_metadata", "1", "-map_chapters", "1", "-c:v", "copy"}
		j.Remuxed = true
	}
	args = append(args, "-c:a", "copy", "-c:s", "copy", "-c:t", "copy")
	for i, c := range info.Subtitles {
		if c == "mov_text" { // MP4 text subtitles can't go into MKV as-is
			args = append(args, fmt.Sprintf("-c:s:%d", i), "srt")
		}
	}
	args = append(args, "-progress", "pipe:1", "-nostats", "-f", "matroska", tmp)
	var percent float64
	var speed string
	encodeStart := time.Now()
	defer func() { j.FullEncodeTime += since(ctx, encodeStart) - checkTime }()
	err := runFFmpeg(freezable(ctx, "encode"), o.FFmpeg, args, func(line string) {
		key, val, _ := strings.Cut(line, "=")
		switch key {
		case "out_time_us":
			if us, err := strconv.ParseFloat(val, 64); err == nil && info.Duration > 0 {
				percent = math.Min(100, math.Max(0, us/1e6/info.Duration*100))
			}
		case "speed":
			speed = strings.TrimSpace(val)
		case "progress": // ends each block of progress values
			emit(EncodeEvent{Kind: EncodeProgress, Percent: percent, Speed: speed, CRF: j.CRF})
		}
	})
	if err != nil {
		_ = os.Remove(tmp)
		return nil, err
	}
	out, err := os.Stat(tmp)
	if err != nil || out.Size() == 0 {
		_ = os.Remove(tmp)
		return nil, errors.New("ffmpeg produced no output")
	}
	verifyStart := time.Now()
	err = verifyEncode(ctx, o.FFprobe, info, tmp)
	j.Stages.Verify += since(ctx, verifyStart)
	checkTime += since(ctx, verifyStart) // not part of the ffmpeg run
	if err != nil {
		_ = os.Remove(tmp)
		return nil, err
	}
	if o.TargetVMAF > 0 && o.CheckEvery > 0 {
		checkStart := time.Now()
		err := checkQuality(freezable(ctx, "quality check"), o, j, tmp, emit)
		checkTime = since(ctx, checkStart)
		j.CheckTime += checkTime
		if err != nil {
			_ = os.Remove(tmp)
			return nil, err
		}
	}
	return out, nil
}

// maxRedos is how many times a file that falls short in the quality
// check is searched and encoded again.
const maxRedos = 2

// redoGapMargin is added to the gap between the samples' and the whole
// file's scores when a redo raises what the samples must reach.
const redoGapMargin = 0.1

// maxHardSamples is how many of the stretches the quality check found
// hardest a redo adds to the samples.
const maxHardSamples = 2

// redoPlan is how a redo searches: below failed, the CRF that fell short
// on the whole file, on the usual samples plus one at each of hard (where
// in the file, 0 to 1; see hardSpots). With hard samples, the samples are
// first scored at failed, and calibrate turns that into the target and
// LowVMAFMargin the search must reach.
type redoPlan struct {
	failed    int
	hard      []float64
	calibrate func(r sampleResult) (target, lowMargin float64)
}

// hardSpots are where a redo adds samples: the middle of each of the worst
// stretches the quality check found (sp.Worst, worst first) that no sample
// covered, at most maxHardSamples, a sample's length apart. The samples
// usually sit away from the start and the end, where the hardest parts of
// a clip often are; a miss there is what makes the whole file's worst 5%
// fall well short of the samples'. None for a file sampled whole.
func hardSpots(o EncodeOptions, info *MediaInfo, sp *VMAFSpread) []float64 {
	if sp == nil || info == nil || info.Duration <= 0 || wholeFileSample(o, info) {
		return nil
	}
	_, secs := o.samplePlan(info)
	var mids []float64
	for _, w := range sp.Worst {
		if len(mids) == maxHardSamples {
			break
		}
		if w.InSample {
			continue
		}
		mid := w.Start + WorstSpotSeconds/2
		near := false
		for _, m := range mids {
			if math.Abs(m-mid) < secs {
				near = true
			}
		}
		if !near {
			mids = append(mids, mid)
		}
	}
	var at []float64
	for _, m := range mids {
		at = append(at, math.Min(1, m/info.Duration))
	}
	return at
}

// clockTime writes seconds as m:ss.
func clockTime(sec float64) string {
	t := int(math.Round(sec))
	return fmt.Sprintf("%d:%02d", t/60, t%60)
}

// maxRedoStep is the most CRFs a redo steps down without searching: a
// bigger miss says the samples are far off, so it searches with the
// hardest stretches sampled too.
const maxRedoStep = 4

// minRedoSlope is the least VMAF per CRF the samples must gain below the
// CRF that fell short for a redo to step by it: flatter, and the step
// would be a guess.
const minRedoSlope = 0.05

// redoStep picks the CRF for a redo without searching again, from what
// the first search measured (j.points): the samples' scores at the CRF
// that fell short and at the nearest other CRF they were measured at
// (below it if any) give how much VMAF a CRF lower gains, on the mean and
// the worst 5%. It steps down far enough to make up what the whole file
// missed by, plus redoGapMargin, on each, by at least 1. It reports false
// when it can't: no other point, too flat, or a step over maxRedoStep. In
// 0.4.27's telemetry the 6 redos missed by 0.02–0.53, and this step picks
// the CRF their searches found for all 6 (1 lower for the four that missed
// by up to 0.16, 2 lower for the two that missed by about 0.5).
func redoStep(o EncodeOptions, j *EncodeJob) (int, string, bool) {
	at, ok := j.points[j.CRF]
	if !ok || at.sizes.Src <= 0 || at.sizes.Enc <= 0 {
		return 0, "", false
	}
	other := 0
	for c, r := range j.points {
		if c == j.CRF || r.sizes.Src != at.sizes.Src || r.sizes.Enc <= 0 {
			continue
		}
		below, otherBelow := c < j.CRF, other > 0 && other < j.CRF
		switch {
		case other == 0,
			below && !otherBelow,
			below && c > other,
			!below && !otherBelow && c < other:
			other = c
		}
	}
	if other == 0 {
		return 0, "", false
	}
	d := float64(j.CRF - other)
	slope := (j.points[other].vmaf - at.vmaf) / d
	lowSlope := (j.points[other].low - at.low) / d
	steps := 1
	need := func(missed, slope float64) bool {
		if missed <= 0 {
			return true
		}
		if slope < minRedoSlope {
			return false
		}
		steps = max(steps, int(math.Ceil((missed+redoGapMargin)/slope-1e-9)))
		return true
	}
	if !need(o.TargetVMAF-j.CheckVMAF, slope) || !need(o.TargetVMAF-o.LowVMAFMargin-j.CheckLowVMAF, lowSlope) {
		return 0, "", false
	}
	crf := j.CRF - steps
	if steps > maxRedoStep || crf < o.MinCRF {
		return 0, "", false
	}
	return crf, fmt.Sprintf("stepped %d lower, by the samples' scores at CRF %d and %d (%.2f VMAF per CRF, %.2f on the worst 5%%)",
		steps, other, j.CRF, slope, lowSlope), true
}

// applyStep sets what the samples predict at crf, a redo's step down from
// j.CRF (see redoStep): measured if the first search tried crf, else
// followed along the line through j.CRF and the other point, the size on
// a log scale. j.CRF itself is left for the caller.
func (j *EncodeJob) applyStep(crf int) {
	if r, ok := j.points[crf]; ok {
		j.VMAF, j.LowVMAF, j.sizes = r.vmaf, r.low, r.sizes
	} else {
		at := j.points[j.CRF]
		other := 0
		for c, r := range j.points {
			if c != j.CRF && r.sizes.Src == at.sizes.Src && r.sizes.Enc > 0 && (other == 0 || abs(c-crf) < abs(other-crf)) {
				other = c
			}
		}
		o := j.points[other]
		f := float64(j.CRF-crf) / float64(j.CRF-other)
		j.VMAF = at.vmaf + (o.vmaf-at.vmaf)*f
		j.LowVMAF = at.low + (o.low-at.low)*f
		enc := float64(at.sizes.Enc) * math.Pow(float64(o.sizes.Enc)/float64(at.sizes.Enc), f)
		j.sizes = sampleSizes{Src: at.sizes.Src, Enc: int64(math.Round(enc)), Seconds: at.sizes.Seconds}
	}
	j.PredictedPercent = j.sizes.percent()
	j.reuse = "" // the full encode runs again
	j.CRFFrom = FromRedo
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// redoSearch searches j again after its encode at j.CRF fell short in the
// quality check, at a CRF below j.CRF. It returns the new CRF, or -1 when
// none below j.CRF reaches the target.
//
// The samples overrated the whole file, most often because they missed
// its hardest stretch: the search then adds samples at the stretches the
// check found hardest (hardSpots), scores them all at j.CRF, and the
// samples must beat the target by what is left of the gap to the whole
// file's scores. Without such stretches, they must beat it by the whole
// gap. Either way the search finds the highest CRF that reaches that,
// without stopping early at a close-enough pass: a redo is rare, and a
// jump down that stops there can cost a third more size.
func redoSearch(ctx context.Context, o EncodeOptions, plan *EncodePlan, batch *batchState, j *EncodeJob, emit func(EncodeEvent)) (int, error) {
	work, err := os.MkdirTemp("", "filecompare-redo-")
	if err != nil {
		return 0, err
	}
	defer func() { _ = os.RemoveAll(work) }()
	r := o
	r.MaxCRF = j.CRF - 1
	r.MinCRF = min(o.MinCRF, r.MaxCRF)
	r.FixedSpeed, r.Batch, r.AlwaysEncode = true, false, true
	r.CloseEnoughVMAF, r.CloseEnoughLow, r.LandWithin = 0, 0, 0
	r = r.plainBar() // the bar comes from the whole file's scores
	redo := &redoPlan{failed: j.CRF, hard: hardSpots(o, j.Info, j.Spread)}
	failedAt := fmt.Sprintf("CRF %d fell short on the whole file (VMAF %.2f, worst 5%% %.2f; the samples said %.2f and %.2f)",
		j.CRF, j.CheckVMAF, j.CheckLowVMAF, j.VMAF, j.LowVMAF)
	// barFor is the target and LowVMAFMargin for samples that score
	// vmaf and low where the whole file scored j.CheckVMAF and
	// j.CheckLowVMAF: the target plus the gap, the floor plus its own.
	checkVMAF, checkLow := j.CheckVMAF, j.CheckLowVMAF
	barFor := func(vmaf, low float64) (float64, float64) {
		gap := max(0, vmaf-checkVMAF) + redoGapMargin
		lowGap := max(0, low-checkLow) + redoGapMargin
		// The floor rises by lowGap, past the target (a negative margin)
		// when the worst 5% is overrated by more than the mean.
		return o.TargetVMAF + gap, o.LowVMAFMargin + gap - lowGap
	}
	if len(redo.hard) == 0 {
		r.TargetVMAF, r.LowVMAFMargin = barFor(j.VMAF, j.LowVMAF)
		emit(EncodeEvent{Kind: EncodeSearchNote, Stage: fmt.Sprintf("%s: searching below it, with the samples needing VMAF %.2f and worst 5%% %.2f",
			failedAt, r.TargetVMAF, r.TargetVMAF-r.LowVMAFMargin)})
	} else {
		var at []string
		for _, f := range redo.hard {
			at = append(at, clockTime(f*j.Info.Duration))
		}
		more := "1 more sample at the hardest stretch"
		if len(redo.hard) > 1 {
			more = fmt.Sprintf("%d more samples at the hardest stretches", len(redo.hard))
		}
		emit(EncodeEvent{Kind: EncodeSearchNote, Stage: fmt.Sprintf("%s: searching below it, with %s the check found (%s)",
			failedAt, more, strings.Join(at, ", "))})
		redo.calibrate = func(s sampleResult) (float64, float64) {
			target, margin := barFor(s.vmaf, s.low)
			emit(EncodeEvent{Kind: EncodeSearchNote, Stage: fmt.Sprintf(
				"with them, CRF %d scores VMAF %.2f, worst 5%% %.2f on the samples (%.2f and %.2f on the whole file): the samples need VMAF %.2f and worst 5%% %.2f",
				j.CRF, s.vmaf, s.low, checkVMAF, checkLow, target, target-margin)})
			return target, margin
		}
	}
	failed := *j
	crf, err := chooseQuality(ctx, r, plan, batch, j, work, emit, redo)
	if err != nil || crf < 0 {
		// Keep what the failed encode had: its scores and prediction.
		j.VMAF, j.LowVMAF, j.PredictedPercent, j.CRFFrom = failed.VMAF, failed.LowVMAF, failed.PredictedPercent, failed.CRFFrom
		return crf, err
	}
	j.reuse = "" // in the redo's work folder: the full encode runs again
	j.CRFFrom = FromRedo
	return crf, nil
}

// checkQuality scores the finished encode against its original on every
// o.CheckEvery-th frame and flags it in j if it falls short of the target.
// Only a cancel is an error: a check that can't run is noted on the file,
// which is kept.
func checkQuality(ctx context.Context, o EncodeOptions, j *EncodeJob, encoded string, emit func(EncodeEvent)) error {
	work, err := os.MkdirTemp("", "filecompare-check-")
	if err != nil {
		j.addNote("Quality check not run: " + err.Error())
		return nil
	}
	defer func() { _ = os.RemoveAll(work) }()
	stage := CheckStage(o.CheckEvery)
	emit(EncodeEvent{Kind: EncodeCheck, CRF: j.CRF, Stage: stage})
	var frames []int
	var v1 []float64
	v1Model := ""
	if o.CheckV1 {
		v1Model = vmafV1Model(j.Info)
	}
	run := vmafRun{o: o, info: j.Info, work: work, grain: j.FilmGrain, log: "check.json", traits: &j.Traits,
		encoded: encoded, ref: j.Source.Path, refStream: j.Info.VideoIndex, subsample: o.CheckEvery,
		report: func(pct float64) { emit(EncodeEvent{Kind: EncodeCheck, CRF: j.CRF, Stage: stage, Percent: pct}) }, frames: &frames,
		v1Model: v1Model, v1: &v1}
	scores, err := scoreVMAF(ctx, run)
	if err != nil && ctx.Err() == nil && run.v1Model != "" {
		// Most likely an ffmpeg from before VMAF v1 (libvmaf 3.2). The v1
		// score is an extra, so check without it.
		run.v1Model, v1, frames = "", nil, nil
		scores, err = scoreVMAF(ctx, run)
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if err != nil {
		j.addNote("Quality check not run: " + err.Error())
		return nil
	}
	emit(EncodeEvent{Kind: EncodeCheck, CRF: j.CRF, Stage: stage, Percent: 100})
	j.CheckVMAF, j.CheckLowVMAF, j.CheckedEvery = mean(scores), percentile(scores, 5), o.CheckEvery
	j.CheckV1VMAF, j.CheckV1LowVMAF, j.CheckV1Model = 0, 0, ""
	if len(v1) > 0 {
		j.CheckV1VMAF, j.CheckV1LowVMAF, j.CheckV1Model = mean(v1), percentile(v1, 5), run.v1Model
	}
	j.Spread = vmafSpread(scores, frames, j.Info.FrameRate, sampleSpans(o, j.Info))
	lowTarget := o.TargetVMAF - o.LowVMAFMargin
	j.CheckShort = j.CheckVMAF < o.TargetVMAF || j.CheckLowVMAF < lowTarget
	if j.CheckShort {
		j.addNote(fmt.Sprintf("Quality check (%s) fell short: VMAF %.2f (target %g), worst 5%% %.2f (needs %g)",
			stage, j.CheckVMAF, o.TargetVMAF, j.CheckLowVMAF, lowTarget))
	}
	return nil
}

// nearMiss reports whether j, short in the quality check, is close enough
// to keep (see NearMissVMAF) after a full encode that took took.
func nearMiss(o EncodeOptions, j *EncodeJob, took time.Duration) bool {
	if o.NearMissVMAF <= 0 || o.NearMissLow <= 0 || took.Minutes() < o.NearMissMinutes {
		return false
	}
	return j.CheckVMAF >= o.TargetVMAF-o.NearMissVMAF && j.CheckLowVMAF >= o.TargetVMAF-o.LowVMAFMargin-o.NearMissLow
}

// CheckStage names the frames the quality check scores.
func CheckStage(every int) string {
	if every <= 1 {
		return "every frame"
	}
	return fmt.Sprintf("every %s frame", ordinal(every))
}

// ordinal writes n as 2nd, 3rd, 5th, 11th, 21st.
func ordinal(n int) string {
	suffix := "th"
	if n%100 < 11 || n%100 > 13 {
		switch n % 10 {
		case 1:
			suffix = "st"
		case 2:
			suffix = "nd"
		case 3:
			suffix = "rd"
		}
	}
	return fmt.Sprintf("%d%s", n, suffix)
}

// encodeSpaceMargin is kept free on New's drive on top of each encode.
const encodeSpaceMargin = 256 << 20

// checkEncodeSpace makes sure New's drive can hold the file about to be
// encoded: its predicted size with 20% to spare, or the original's size
// when there is no prediction. An unknown free space doesn't stop it.
func checkEncodeSpace(j *EncodeJob) error {
	need := j.Source.Size
	if j.PredictedBytes > 0 {
		need = j.PredictedBytes + j.PredictedBytes/5
	}
	need += encodeSpaceMargin
	free, err := freeSpace(filepath.Dir(j.Dest))
	if err != nil || free >= need {
		return nil
	}
	return fmt.Errorf("%w on New's drive: encoding %s needs about %s but %s is free",
		ErrNotEnoughSpace, j.Name(), HumanSize(need), HumanSize(free))
}

// closeCallPoints is how near the threshold (in percentage points of the
// comparison margin) a prediction must land to be re-checked with extra
// samples before a file is skipped. Sample predictions are typically
// within about 10% of the real size.
const closeCallPoints = 5

// oneSampleCallPoints is closeCallPoints for a file searched on a single
// sample: two samples of a file differ in size by about 20% (one standard
// deviation, in the telemetry up to 0.4.28), so one says less.
const oneSampleCallPoints = 15

// callPoints is how near the threshold a file's prediction is a close
// call.
func (o EncodeOptions) callPoints(info *MediaInfo) float64 {
	if o.oneSample(info) {
		return oneSampleCallPoints
	}
	return closeCallPoints
}

// margin is how much larger the original is than the AV1 file, in percent,
// the number the comparison checks against its threshold.
func margin(original, encoded int64) float64 {
	if encoded <= 0 {
		return math.Inf(1)
	}
	return (float64(original)/float64(encoded) - 1) * 100
}

// worthEncoding predicts the whole AV1 file from the samples and reports
// whether it would win the comparison. A close loss is re-checked with
// extra samples from other parts of the file first, so a skip that would
// waste a winner needs more evidence; a clear loss is skipped at once.
func worthEncoding(ctx context.Context, o EncodeOptions, j *EncodeJob, emit func(EncodeEvent)) (bool, error) {
	j.PredictedBytes = j.sizes.predictBytes(j.Source.Size, j.Info.Duration)
	if o.AlwaysEncode || j.PredictedBytes <= 0 {
		return true, nil
	}
	m := margin(j.Source.Size, j.PredictedBytes)
	if m > o.ThresholdPercent {
		return true, nil
	}
	if m < o.ThresholdPercent-o.callPoints(j.Info) || wholeFileSample(o, j.Info) || j.ExtraSamples > 0 {
		return false, nil
	}
	defer func(start time.Time) { j.Stages.Recheck += since(ctx, start) }(time.Now())
	work, err := os.MkdirTemp("", "filecompare-recheck-")
	if err != nil {
		return false, err
	}
	defer func() { _ = os.RemoveAll(work) }()
	planned, _ := o.samplePlan(j.Info)
	spots := extraSampleSpots(max(planned, 1))
	emit(EncodeEvent{Kind: EncodeRecheck, CRF: j.CRF, Percent: float64(len(spots))})
	extra, err := extractSamplesAt(ctx, o, j.Source.Path, j.Info, work, "extra", spots)
	if err != nil {
		return false, err
	}
	sizes := j.sizes
	for i, smp := range extra {
		enc := filepath.Join(work, fmt.Sprintf("extra-enc%d.mkv", i))
		args := []string{"-hide_banner", "-nostdin", "-y", "-i", smp.path, "-map", "0:v:0"}
		args = append(args, videoArgs(o, j.Info, j.CRF, j.FilmGrain)...)
		args = append(args, "-an", "-f", "matroska", enc)
		if err := runFFmpeg(ctx, o.FFmpeg, args, nil); err != nil {
			return false, fmt.Errorf("encoding an extra sample: %w", err)
		}
		st, err := os.Stat(enc)
		if err != nil {
			return false, err
		}
		sizes = sizes.add(sampleSizes{Src: smp.size, Enc: st.Size(), Seconds: smp.seconds})
	}
	j.ExtraSamples = len(extra)
	j.sizes = sizes
	j.PredictedPercent = sizes.percent()
	j.PredictedBytes = sizes.predictBytes(j.Source.Size, j.Info.Duration)
	return margin(j.Source.Size, j.PredictedBytes) > o.ThresholdPercent, nil
}

// verifyEncode checks a finished encode against its source, so a truncated
// or broken file never reaches New, where it would look like a big saving.
func verifyEncode(ctx context.Context, ffprobe string, src *MediaInfo, path string) error {
	out, err := Probe(ctx, ffprobe, path)
	if err != nil {
		return fmt.Errorf("encode check failed: %w", err)
	}
	var problems []string
	if out.Codec != "av1" {
		problems = append(problems, "video is "+out.Codec+", not AV1")
	}
	if src.Duration > 0 {
		if tol := math.Max(2, src.Duration*0.01); math.Abs(out.Duration-src.Duration) > tol {
			problems = append(problems, fmt.Sprintf("length is %.1fs but the original is %.1fs", out.Duration, src.Duration))
		}
	}
	if out.Audio != src.Audio {
		problems = append(problems, fmt.Sprintf("%d audio tracks, original has %d", out.Audio, src.Audio))
	}
	if len(out.Subtitles) != len(src.Subtitles) {
		problems = append(problems, fmt.Sprintf("%d subtitle tracks, original has %d", len(out.Subtitles), len(src.Subtitles)))
	}
	if len(problems) > 0 {
		return errors.New("encode check failed, output discarded: " + strings.Join(problems, "; "))
	}
	return nil
}

func partialPath(dest string) string {
	return filepath.Join(filepath.Dir(dest), "."+filepath.Base(dest)+".filecompare-partial")
}

// videoArgs are the SVT-AV1 options for a file.
func videoArgs(o EncodeOptions, info *MediaInfo, crf, grain int) []string {
	gop := 240
	if info.FrameRate > 0 {
		gop = int(math.Round(info.FrameRate * o.KeyframeSeconds))
	}
	// Variance boost spends more bits on flat and dark areas, which keeps
	// gradients from banding; VMAF barely sees banding, so the search
	// alone wouldn't protect them.
	// Temporal filtering, unless turned off (see TemporalFilter).
	params := "tune=0:enable-variance-boost=1"
	if !o.TemporalFilter || grain == FilmGrainKeep {
		params += ":enable-tf=0"
	}
	if grain > 0 {
		params += fmt.Sprintf(":film-grain=%d", grain)
	}
	// HDR10 static metadata, which ffmpeg does not always pass on itself.
	if info.MasteringDisplay != "" {
		params += ":mastering-display=" + info.MasteringDisplay
	}
	if info.ContentLight != "" {
		params += ":content-light=" + info.ContentLight
	}
	// Every decoded frame goes to the encoder with its own timestamp:
	// ffmpeg's default (vfr into MKV) may drop frames of a variable-frame-
	// rate source, such as a phone or screen recording, and the encode
	// then can't be lined up with the original to score it (in 0.4.27's
	// telemetry 19 of 82 phone clips failed so, at 1 to 43 frames short
	// of a 10 s sample).
	args := []string{"-fps_mode", "passthrough", "-c:v", "libsvtav1", "-preset", strconv.Itoa(o.Preset), "-crf", strconv.Itoa(crf),
		"-pix_fmt", "yuv420p10le", "-g", strconv.Itoa(gop), "-svtav1-params", params}
	// Keep the colour description, which HDR depends on.
	if info.ColorPrimaries != "" {
		args = append(args, "-color_primaries", info.ColorPrimaries)
	}
	if info.ColorTransfer != "" {
		args = append(args, "-color_trc", info.ColorTransfer)
	}
	if info.ColorSpace != "" {
		args = append(args, "-colorspace", info.ColorSpace)
	}
	return args
}

type sample struct {
	path    string
	size    int64
	seconds float64
	// start is where it begins in the original, in seconds.
	start float64
	// hard marks a sample that stands only for its own stretch: the start
	// sample (StartSampleSeconds), or one a redo added at a stretch the
	// quality check found hardest (see hardSpots). Its frames count for
	// that stretch's share of the file (see poolScores), and its size is
	// left out of the prediction and its mean out of the spread.
	hard bool
	// isStart marks the start sample (also hard).
	isStart bool
	// spot marks a sample a redo added at a stretch the quality check
	// found hardest (also hard).
	spot bool
}

// extractSamples copies short stretches of the video stream, spread across
// the file, without re-encoding them. A short file is used whole.
func extractSamples(ctx context.Context, o EncodeOptions, src string, info *MediaInfo, work string) ([]sample, error) {
	if wholeFileSample(o, info) {
		return extractSamplesAt(ctx, o, src, info, work, "sample", nil)
	}
	n, _ := o.samplePlan(info)
	at := make([]float64, n)
	for i := range at {
		at[i] = float64(i+1) / float64(n+1)
	}
	smp, err := extractSamplesAt(ctx, o, src, info, work, "sample", at)
	if err != nil {
		return nil, err
	}
	if span, ok := o.startSampleSpan(info); ok {
		st, err := extractSpan(ctx, o, src, info, filepath.Join(work, "start.mkv"), span[0], span[1]-span[0])
		if err != nil {
			return nil, err
		}
		st.hard, st.isStart = true, true
		smp = append(smp, st)
	}
	return smp, nil
}

// extractRedoSamples takes the usual samples plus a hard one centred at
// each of hard (see hardSpots).
func extractRedoSamples(ctx context.Context, o EncodeOptions, src string, info *MediaInfo, work string, hard []float64) ([]sample, error) {
	smp, err := extractSamples(ctx, o, src, info, work)
	if err != nil {
		return nil, err
	}
	more, err := extractSamplesAt(ctx, o, src, info, work, "hard", hard)
	if err != nil {
		return nil, err
	}
	for i := range more {
		more[i].hard, more[i].spot = true, true
	}
	return append(smp, more...), nil
}

// wholeFileSample reports whether a file is too short to sample: it is
// then used whole.
//
// That is when the samples (capped at MaxSampleShare, see cappedPlan)
// would cover half of it or more: then they save little over encoding
// it whole, and the search's encode becomes the file. A one-minute clip
// is still searched on two 10-second samples, each try costing a third
// of a whole encode, not all of it.
func wholeFileSample(o EncodeOptions, info *MediaInfo) bool {
	if info.Duration <= 0 {
		return true
	}
	n, secs := o.cappedPlan(info)
	return info.Duration < float64(n)*secs*2
}

// extraSampleSpots are where the re-check of a close call samples: between
// and beyond the usual sample spots, so it sees other parts of the file.
func extraSampleSpots(n int) []float64 {
	step := 1 / float64(n+1)
	spots := []float64{step / 2}
	for _, f := range []float64{0.5 + step/2*float64(n%2), 1 - step/2} {
		if f != spots[len(spots)-1] {
			spots = append(spots, f)
		}
	}
	return spots
}

// extractSamplesAt takes a sample centred at each fraction of the file, or
// the whole video stream when at is nil.
func extractSamplesAt(ctx context.Context, o EncodeOptions, src string, info *MediaInfo, work, prefix string, at []float64) ([]sample, error) {
	if at == nil {
		smp, err := extractSpan(ctx, o, src, info, filepath.Join(work, prefix+"0.mkv"), 0, -1)
		if err != nil {
			return nil, err
		}
		return []sample{smp}, nil
	}
	_, secs := o.samplePlan(info)
	var out []sample
	for i, f := range at {
		// Centred on the spot, but kept inside the file.
		start := math.Max(0, math.Min(info.Duration*f-secs/2, info.Duration-secs))
		smp, err := extractSpan(ctx, o, src, info, filepath.Join(work, fmt.Sprintf("%s%d.mkv", prefix, i)), start, secs)
		if err != nil {
			return nil, err
		}
		out = append(out, smp)
	}
	return out, nil
}

// extractSpan copies secs seconds of the video stream from start into p,
// without re-encoding it; secs below 0 copies all of it.
func extractSpan(ctx context.Context, o EncodeOptions, src string, info *MediaInfo, p string, start, secs float64) (sample, error) {
	args := []string{"-hide_banner", "-nostdin", "-y"}
	length := info.Duration
	if secs >= 0 {
		length = math.Min(secs, info.Duration-start)
		args = append(args, "-ss", strconv.FormatFloat(start, 'f', 3, 64), "-t", strconv.FormatFloat(secs, 'f', 3, 64))
	}
	args = append(args, "-i", src, "-map", fmt.Sprintf("0:v:%d", info.VideoIndex), "-c:v", "copy", "-an", "-sn", "-dn", "-f", "matroska", p)
	if err := runFFmpeg(ctx, o.FFmpeg, args, nil); err != nil {
		return sample{}, fmt.Errorf("taking a sample: %w", err)
	}
	st, err := os.Stat(p)
	if err != nil || st.Size() == 0 {
		return sample{}, errors.New("taking a sample: ffmpeg produced no output")
	}
	return sample{path: p, size: st.Size(), seconds: length, start: start}, nil
}

type sampleResult struct {
	vmaf    float64 // mean over all sample frames
	low     float64 // 5th percentile of frame scores
	percent float64
	sizes   sampleSizes
	// encodeTime is how long the sample encodes took, without scoring.
	encodeTime time.Duration
	// encodes are the sample encodes, kept when searcher.keep is set.
	encodes []string
	// scratch are the sample encodes kept only for a full re-score (see
	// searcher.subsample); never reused as the file's video.
	scratch []string
	// subsampled says the scores come from every subsample-th frame.
	subsampled bool
	// spread is how far apart the samples' own means are (see
	// meanSpread); spreadKnown is false for a measurement saved before
	// it was recorded.
	spread      float64
	spreadKnown bool
	// startLag is how far the start sample's mean falls below the regular
	// samples' (see startLag); startLagKnown is false for a measurement
	// saved before it was recorded.
	startLag      float64
	startLagKnown bool
	// perSample is each sample's own scores and sizes, in sample order
	// (nil for a saved measurement).
	perSample []SampleScore
	// predicted says the samples weren't encoded at this CRF: the figures
	// follow from its neighbours (see land).
	predicted bool
}

// StageTimes is the time a file spent in each step, for the telemetry.
// Probe reads the file; Extract cuts the samples; SampleVMAF scores the
// sample encodes (while searching and the pick's every-frame re-score);
// Recheck is a close call's extra samples; Verify re-probes the finished
// encode. The sample encodes, full encode and quality check are
// EncodeJob.SampleEncodeTime, FullEncodeTime and CheckTime.
type StageTimes struct {
	Probe, Extract, SampleVMAF, Recheck, Verify time.Duration
}

// SampleScore is one sample's result at one CRF, for the telemetry: how
// much the samples of a file differ shows how many it needs.
type SampleScore struct {
	// Start is where the sample begins in the original and Seconds how
	// long it is, in seconds.
	Start   float64 `json:"start_seconds"`
	Seconds float64 `json:"seconds"`
	// VMAF and LowVMAF (worst 5% of frames) over the Frames scored.
	VMAF    float64 `json:"vmaf"`
	LowVMAF float64 `json:"low_vmaf"`
	Frames  int     `json:"frames"`
	// SrcBytes and EncBytes: the sample's video in the original and in
	// the AV1 encode.
	SrcBytes int64 `json:"src_bytes"`
	EncBytes int64 `json:"enc_bytes"`
	// EncodeSec and VMAFSec: how long encoding and scoring it took.
	EncodeSec float64 `json:"encode_seconds"`
	VMAFSec   float64 `json:"vmaf_seconds"`
	// Hard: a redo added it at a stretch the quality check found hardest.
	Hard bool `json:"hard,omitempty"`
}

type searcher struct {
	// ctx carries the run's pausing, whose time the stage timers leave out.
	ctx     context.Context
	o       EncodeOptions
	info    *MediaInfo
	samples []sample
	work    string
	grain   int
	emit    func(EncodeEvent)
	tried   map[int]sampleResult
	// measure, if set, replaces encoding and scoring the samples (tests).
	measure func(o EncodeOptions, crf int) sampleResult
	// measureFull, if set, replaces the every-frame re-score (tests).
	measureFull func(o EncodeOptions, crf int) sampleResult
	// targetCRF is the CRF quality found for the target, before the
	// diminishing-returns walk.
	targetCRF int
	// fileBytes is the original's size, for EncodeRatioLimit.
	fileBytes int64
	// measured, if set, gets every sample encode, for the speed costs.
	measured func(speed int, r sampleResult)
	// loses, if set, reports whether samples this size would clearly
	// lose the comparison; a failing CRF that loses ends the search (any
	// passing CRF is lower, so bigger), with lost set.
	loses func(r sampleResult) bool
	// closeCall, if set, reports whether samples this size put the file
	// near or past losing the comparison: that pick is measured, not
	// predicted (see land), and must be closer to the target (see
	// closeEnough).
	closeCall func(r sampleResult) bool
	// baseSpeed and baseRatio: the speed asked for and its predicted
	// encode ratio, when the search starts faster because the speed
	// costs measured so far put that speed well over the budget.
	baseSpeed int
	baseRatio float64
	// speedFactor, if set, is how many times longer speed to takes than
	// from, from the speed costs measured so far.
	speedFactor func(from, to int) (float64, bool)
	lost        bool
	// why is the reason for the next CRF tried, for its search row.
	why string
	// loadSamples, if set, extracts the samples the first time a CRF
	// must really be encoded: a search that finds every point it needs
	// among the saved measurements (known) extracts none.
	loadSamples func() ([]sample, error)
	// known returns a measurement saved by an earlier search of this file
	// with the same encoder settings, at this speed and CRF; record saves
	// a new one. Either may be nil.
	known  func(speed, crf int) (sampleResult, bool)
	record func(speed, crf int, r sampleResult)
	// reused and ran count the CRFs taken from saved measurements and the
	// ones encoded, over the whole search.
	reused, ran int
	// subsample, above 1, scores only every subsample-th frame while
	// searching, which is about that much faster; quality then scores
	// its final pick on every frame.
	subsample int
	// keep keeps each CRF's sample encodes (sampleResult.encodes) instead
	// of deleting them once scored; drop deletes the ones not needed.
	keep     bool
	vmafRuns int
	// trials and expect count the CRFs tried and the expected total, for
	// the progress estimate.
	trials, expect int
	done           float64 // the search's progress so far, 0 to 1
	// stages, if set, gets the time spent extracting and scoring samples.
	stages *StageTimes
	// blendSpots: a redo's worst 5% is blendSpotLow, not the pooled one.
	blendSpots bool
}

// vmafShare is the part of a trial's time spent scoring rather than
// encoding, for the progress estimate (about a quarter at speed 4–6).
const vmafShare = 0.25

// fallbackSlope is the assumed VMAF lost per CRF step until the search
// has two scores to measure it from (around 0.3 to 0.5 near VMAF 95).
const fallbackSlope = 0.35

// maxGuessStep limits how far the search's first guess jumps from the
// first CRF tried.
const maxGuessStep = 15

// search finds the highest CRF in lo..hi (smallest file) whose samples
// still reach the target VMAF, starting from start. Each next CRF is
// interpolated from the scores so far, which usually lands next to the
// answer in two or three tries; a bisection step keeps the worst case
// close to plain bisection. It returns -1 when even lo falls short, with
// that result.
func (s *searcher) search(ctx context.Context, lo, hi, start int) (int, sampleResult, error) {
	low := lo
	best := -1
	mid := min(max(start, lo), hi)
	if s.why == "" {
		s.why = "start"
	}
	if mid != start {
		s.why += fmt.Sprintf(", kept within CRF %d–%d", lo, hi)
	}
	s.expect = s.trials + min(4, rangeTrials(lo, hi))
	same, lastPass := 0, false
	for lo <= hi {
		r, err := s.try(ctx, mid)
		if err != nil {
			return 0, r, err
		}
		pass := s.passes(r)
		if !pass && s.loses != nil && s.loses(r) {
			s.lost = true
			s.note(fmt.Sprintf("CRF %d fails the target and would already lose the comparison: lower CRFs are only bigger, so the search stops", mid))
			return mid, r, errLoses
		}
		// Far over the budget on the first try: no CRF will bring it in
		// (a higher CRF saves only some of the time), so go faster now.
		if s.trials == 1 && s.tooSlow(r) && encodeRatio(r) > s.o.EncodeRatioLimit(s.fileBytes)*earlySwitchMargin {
			return mid, r, errTooSlow
		}
		if pass && s.o.CloseEnoughVMAF > 0 && s.slack(r) <= s.closeEnough(r) {
			best = mid
			s.note(fmt.Sprintf("CRF %d passes by %.2f, within %g: close enough, the search stops", mid, s.slack(r), s.closeEnough(r)))
			break
		}
		if floor := s.o.TargetVMAF - s.o.LowVMAFMargin; pass && s.o.CloseEnoughLow > 0 && r.low-floor <= s.o.CloseEnoughLow {
			best = mid
			s.note(fmt.Sprintf("CRF %d passes with its worst 5%% at %.2f, within %g of the %g floor: close enough, the search stops", mid, r.low, s.o.CloseEnoughLow, floor))
			break
		}
		if pass {
			best, lo = mid, mid+1
		} else {
			hi = mid - 1
		}
		if lo > hi {
			break
		}
		if s.trials > 1 && pass == lastPass {
			same++
		} else {
			same = 0
		}
		lastPass = pass
		if c, lr, how, ok := s.land(lo, hi); ok {
			if _, tried := s.tried[c]; tried {
				best = c
				s.note(fmt.Sprintf("CRF %d is the pick: %s put CRF %d too near the target or below it", c, how, c+1))
				break
			}
			measured := false
			if s.known != nil {
				_, measured = s.known(s.o.Preset, c)
			}
			if !measured && (s.closeCall == nil || !s.closeCall(lr)) {
				best = c
				s.tried[c] = lr
				s.note(fmt.Sprintf("CRF %d is the pick, not test-encoded: %s predict VMAF %.2f, worst 5%% %.2f there; the quality check scores the whole file", c, how, lr.vmaf, lr.low))
				break
			}
			mid, s.why = c, "where "+how+" put the pick"
			s.expect = s.trials + 1
			continue
		}
		// Tries landing on the same side of the answer again and again
		// mean the line is a poor fit: guess pulls harder towards the
		// other side each time (see guess), and in the end bisects.
		if same >= 3 && best >= 0 && s.failSeen() {
			mid, same = (lo+hi)/2, 0
			s.why = fmt.Sprintf("halfway between CRF %d and %d (guesses kept landing on one side)", lo, hi)
		} else {
			mid, s.why = s.guess(lo, hi, same, pass)
		}
		s.expect = s.trials + min(2, rangeTrials(lo, hi))
	}
	s.expect = s.trials
	if best < 0 {
		return -1, s.tried[low], nil
	}
	// A higher CRF is a smaller file, so the highest passing CRF is the
	// smallest passing file. Should the sample sizes say otherwise (a
	// quirk of the encoder at neighbouring CRFs), the smallest wins.
	for crf, r := range s.tried {
		if b := s.tried[best]; s.passes(r) && r.sizes.Enc > 0 && (r.sizes.Enc < b.sizes.Enc || r.sizes.Enc == b.sizes.Enc && crf > best) {
			best = crf
		}
	}
	return best, s.tried[best], nil
}

// codecBitsFactor is roughly how many bits a codec needs for the same
// quality as H.264, for LeanBitsPerPixel; 0 for codecs it doesn't judge
// (intermediate and lossless codecs are never lean).
func codecBitsFactor(codec string) float64 {
	switch codec {
	case "h264":
		return 1
	case "hevc", "vp9":
		return 0.6
	case "mpeg4", "msmpeg4v3", "vc1", "wmv3":
		return 1.3
	case "mpeg2video":
		return 1.6
	}
	return 0
}

// resolutionBitsFactor scales LeanBitsPerPixel for sources above 1080p,
// which need fewer bits per pixel for the same look: by the square root
// of 1080p's pixel count over theirs (0.5 for 4K, 0.75 for 1440p). 1080p
// and below: 1. At 4K, 0.049 bits per pixel is about 12 Mbit/s at 30
// fps, and in 0.4.22's telemetry two 4K files at 0.12 came out at 0.016
// and 0.033 in AV1 at VMAF 95. A lean 4K file the cutoff misses is still
// caught after its samples, as not worth encoding.
func resolutionBitsFactor(info *MediaInfo) float64 {
	const hd = 1920 * 1080
	if px := info.Width * info.Height; px > hd {
		return math.Sqrt(float64(hd) / float64(px))
	}
	return 1
}

// BitsPerPixel is the file's bitrate (all streams, so it errs high) per
// pixel per frame; 0 when it can't be told.
func BitsPerPixel(size int64, info *MediaInfo) float64 {
	if info.Duration <= 0 || info.Width <= 0 || info.Height <= 0 || info.FrameRate <= 0 {
		return 0
	}
	return float64(size) * 8 / info.Duration / (float64(info.Width*info.Height) * info.FrameRate)
}

// tooLeanToEncode explains why a file isn't worth encoding before any
// samples are taken (too small, or a bitrate already low for its codec),
// or returns "".
func tooLeanToEncode(o EncodeOptions, size int64, info *MediaInfo) string {
	if o.AlwaysEncode {
		return ""
	}
	if o.MinSizeBytes > 0 && size < o.MinSizeBytes {
		return fmt.Sprintf("Not worth encoding: only %s (smaller than %s)", HumanSize(size), HumanSize(o.MinSizeBytes))
	}
	f := codecBitsFactor(info.Codec) * resolutionBitsFactor(info)
	if bpp := BitsPerPixel(size, info); o.LeanBitsPerPixel > 0 && f > 0 && bpp > 0 && bpp < o.LeanBitsPerPixel*f {
		return fmt.Sprintf("Not worth encoding: already lean, %s at %.3f bits per pixel (below %.3f)", info.Codec, bpp, o.LeanBitsPerPixel*f)
	}
	return ""
}

// errLoses stops a search at a CRF that fails the target and would
// already lose the comparison.
var errLoses = errors.New("would lose the comparison")

// searchSubsample scores every 3rd frame while searching, about three
// times as fast; with RescorePick, the final pick is scored on every frame. Not every 2nd:
// SVT-AV1's mini-GOPs are powers of two long, so even frames sit in the
// better-coded layers more often and every 2nd frame scores about half a
// point high. A step of 3 meets every layer equally.
const searchSubsample = 3

// encodeRatio is how long the samples took to encode as a multiple of
// their running time: the same ratio holds, roughly, for the whole file.
func encodeRatio(r sampleResult) float64 {
	if r.sizes.Seconds <= 0 {
		return 0
	}
	return r.encodeTime.Seconds() / r.sizes.Seconds
}

// minEncodeRatio is the lowest encode-time cap EncodeRatioPerGB gives.
const minEncodeRatio = 2.5

// earlySwitchMargin is how far over its budget the first try must be to
// switch speed at once; nearer, the search goes on and the time is judged
// at the CRF it finds.
const earlySwitchMargin = 1.3

// maxAutoSpeed is the fastest speed the time budget steps up to.
const maxAutoSpeed = 8

// errTooSlow stops a search whose first try shows the encode would go
// over its time budget at this speed.
var errTooSlow = errors.New("encode too slow at this speed")

// tooSlow reports whether an encode at this speed would go over the time
// budget, with a faster speed left to try.
func (s *searcher) tooSlow(r sampleResult) bool {
	return s.o.MaxEncodeRatio > 0 && !s.o.FixedSpeed && s.o.Preset < maxAutoSpeed && encodeRatio(r) > s.o.EncodeRatioLimit(s.fileBytes)
}

// minAutoSpeed is the slowest speed a file with time to spare steps down
// to.
const minAutoSpeed = 4

// shortMargin is ShortClipMargin for a file searched on one sample, else 0.
func (o EncodeOptions) shortMargin(info *MediaInfo) float64 {
	if o.oneSample(info) {
		return o.ShortClipMargin
	}
	return 0
}

// slowerFactor is how much longer 2 speed steps slower is assumed to take
// until speed costs have been measured (SVT-AV1 4 vs 6: about 2×; erring
// long).
const slowerFactor = 2.5

// slowerFits reports whether 2 speed steps slower should fit the budget,
// judged from r at the current speed.
func (s *searcher) slowerFits(r sampleResult) bool {
	if s.o.MaxEncodeRatio <= 0 || s.o.FixedSpeed || s.o.Preset-2 < minAutoSpeed {
		return false
	}
	f := slowerFactor
	if s.speedFactor != nil {
		if m, ok := s.speedFactor(s.o.Preset, s.o.Preset-2); ok {
			f = m
		}
	}
	return encodeRatio(r)*f <= s.o.EncodeRatioLimit(s.fileBytes)
}

// EncodeRatioLimit is the encode-time cap, as a multiple of the running
// time, for an original of size bytes (0: not known, MaxEncodeRatio).
func (o EncodeOptions) EncodeRatioLimit(size int64) float64 {
	if o.EncodeRatioPerGB <= 0 || size <= 0 {
		return o.MaxEncodeRatio
	}
	return min(o.MaxEncodeRatio, max(minEncodeRatio, o.EncodeRatioPerGB*float64(size)/(1<<30)))
}

// overBudget is a note when an encode at this speed would take longer
// than MaxEncodeRatio allows, else "".
func (s *searcher) overBudget(r sampleResult) string {
	limit := s.o.EncodeRatioLimit(s.fileBytes)
	if s.o.MaxEncodeRatio <= 0 || encodeRatio(r) <= limit {
		return ""
	}
	return fmt.Sprintf("over the time budget: about %.1f× the running time to encode (budget %.3g×)", encodeRatio(r), limit)
}

// quality finds the CRF for the samples: the highest in lo..hi that
// passes the target (searched from start), scored again on every frame.
// It returns -1 when the target is out of reach, and a note when the
// encode would go over its time budget.
func (s *searcher) quality(ctx context.Context, lo, hi, start int) (crf int, r sampleResult, note string, err error) {
	from, fromRatio := s.o.Preset, 0.0
	if s.baseSpeed > 0 && s.baseSpeed < from { // sped up before the search
		from, fromRatio = s.baseSpeed, s.baseRatio
	}
	for {
		crf, r, err = s.search(ctx, lo, hi, start)
		// The time is judged at the CRF found (the first try's lower CRF
		// is slower), unless the first try was already far over.
		overAtPick := err == nil && crf >= 0 && s.tooSlow(r)
		if !errors.Is(err, errTooSlow) && !overAtPick {
			break
		}
		if s.o.Preset == from {
			fromRatio = encodeRatio(r)
		}
		// Search again, faster, from the CRF tried: the time hardly
		// depends on the CRF, the CRF found hardly on the speed.
		faster := min(s.o.Preset+2, maxAutoSpeed)
		over := "over"
		if errors.Is(err, errTooSlow) {
			over = "far over, on the first try,"
		}
		s.note(fmt.Sprintf("speed %d → %d: CRF %d would take about %.1f× the running time at speed %d, %s the %.3g× budget; searching again from CRF %d",
			s.o.Preset, faster, crf, encodeRatio(r), s.o.Preset, over, s.o.EncodeRatioLimit(s.fileBytes), crf))
		s.o.Preset = faster
		s.tried, s.trials, start = map[int]sampleResult{}, 0, crf
		s.why = fmt.Sprintf("start at speed %d, from the CRF found at %d", faster, faster-2)
	}
	if s.o.Preset != from {
		note = fmt.Sprintf("speed %d: speed %d would take about %.1f× the running time (budget %.3g×)", s.o.Preset, from, fromRatio, s.o.EncodeRatioLimit(s.fileBytes))
	}
	// Time to spare: a slower speed gives a smaller file at the same
	// quality. Search again 2 steps slower from the CRF found, and keep
	// it if it passes within the budget.
	for err == nil && crf >= 0 && s.o.Preset <= from && s.slowerFits(r) {
		keep := struct {
			speed, trials, crf int
			tried              map[int]sampleResult
			r                  sampleResult
		}{s.o.Preset, s.trials, crf, s.tried, r}
		s.note(fmt.Sprintf("speed %d → %d: time to spare, about %.1f× the running time at speed %d (budget %.3g×); searching again from CRF %d",
			s.o.Preset, s.o.Preset-2, encodeRatio(r), s.o.Preset, s.o.EncodeRatioLimit(s.fileBytes), crf))
		s.o.Preset -= 2
		s.tried, s.trials = map[int]sampleResult{}, 0
		s.why = fmt.Sprintf("start at speed %d, from the CRF found at %d", s.o.Preset, s.o.Preset+2)
		c2, r2, err2 := s.search(ctx, lo, hi, crf)
		if err2 != nil && !errors.Is(err2, errTooSlow) && !errors.Is(err2, errLoses) {
			return 0, r2, note, err2
		}
		if err2 != nil || c2 < 0 || encodeRatio(r2) > s.o.EncodeRatioLimit(s.fileBytes) {
			why := "it misses the target"
			if err2 == nil && c2 >= 0 {
				why = fmt.Sprintf("it would take about %.1f× the running time", encodeRatio(r2))
			}
			s.note(fmt.Sprintf("speed %d doesn't fit (%s): back to speed %d at CRF %d", s.o.Preset, why, keep.speed, keep.crf))
			s.o.Preset, s.trials, crf, s.tried, r = keep.speed, keep.trials, keep.crf, keep.tried, keep.r
			s.lost = false
			break
		}
		crf, r = c2, r2
	}
	note = joinNotes(note, s.overBudget(r))
	if errors.Is(err, errLoses) {
		s.targetCRF = -1
		return crf, r, note, nil
	}
	s.targetCRF = crf
	if err != nil || crf < 0 {
		return crf, r, note, err
	}
	if !s.o.RescorePick {
		return crf, r, note, nil
	}
	if r, err = s.rescore(ctx, crf); err != nil { // the pick, on every frame
		return 0, r, note, err
	}
	// Scored on every frame it may fall just short: step down to a CRF
	// that holds.
	for !s.passes(r) && crf > lo {
		crf--
		s.why = fmt.Sprintf("CRF %d fell short on every frame: one lower", crf+1)
		if _, err := s.try(ctx, crf); err != nil {
			return 0, r, note, err
		}
		if r, err = s.rescore(ctx, crf); err != nil {
			return 0, r, note, err
		}
	}
	return crf, r, note, nil
}

// stepEvent reports a CRF tried, with its predicted size and time.
func (s *searcher) stepEvent(kind EncodeEventKind, crf int, r sampleResult) EncodeEvent {
	e := EncodeEvent{Kind: kind, CRF: crf, VMAF: r.vmaf, LowVMAF: r.low, Percent: r.percent, Done: s.done,
		SVTSpeed: s.o.Preset, Ratio: encodeRatio(r), AllFrames: !r.subsampled, Why: s.why, Samples: r.perSample,
		MeanPass: r.vmaf >= s.meanBar(r), LowPass: r.low >= s.o.TargetVMAF-s.o.LowVMAFMargin}
	if s.info != nil {
		e.Bytes = r.sizes.predictBytes(s.fileBytes, s.info.Duration)
		e.Time = time.Duration(e.Ratio * s.info.Duration * float64(time.Second))
	}
	return e
}

// rescore scores a subsampled result again on every frame, for the
// scores reported and cached.
func (s *searcher) rescore(ctx context.Context, crf int) (sampleResult, error) {
	r := s.tried[crf]
	if !r.subsampled {
		return r, nil
	}
	if s.measureFull != nil {
		full := s.measureFull(s.o, crf)
		r.vmaf, r.low, r.subsampled = full.vmaf, full.low, false
		s.tried[crf] = r
		if s.record != nil {
			s.record(s.o.Preset, crf, r)
		}
		s.why = "the pick, scored again on every frame"
		s.emit(s.stepEvent(EncodeSearchStep, crf, r))
		s.why = ""
		return r, nil
	}
	files := r.scratch
	if len(files) == 0 {
		files = r.encodes // kept (searcher.keep): scored again, not removed
	}
	if len(files) == 0 { // a saved measurement: encode it again to score it
		delete(s.tried, crf)
		known := s.known
		s.known, s.why = nil, "the pick, measured earlier on every 3rd frame: encoded again"
		var err error
		r, err = s.try(ctx, crf)
		s.known = known
		if err != nil {
			return r, err
		}
		files = r.scratch
		if len(files) == 0 {
			files = r.encodes
		}
	}
	var scored [][]float64
	per := append([]SampleScore(nil), r.perSample...)
	for i, p := range files {
		scoreStart := time.Now()
		v, err := s.vmaf(ctx, p, s.samples[i], 1, func(pct float64) { s.stage(crf, i, true, pct) })
		if err != nil {
			return r, err
		}
		scored = append(scored, v)
		if i < len(per) { // the encode is the same; the scores are now from every frame
			per[i].VMAF, per[i].LowVMAF, per[i].Frames = mean(v), percentile(v, 5), len(v)
			per[i].EncodeSec, per[i].VMAFSec = 0, since(ctx, scoreStart).Seconds()
		}
	}
	r.perSample = per
	for _, p := range r.scratch {
		_ = os.Remove(p)
	}
	r.vmaf, r.low = poolScores(s.samples, scored, s.info)
	if s.blendSpots {
		r.low = blendSpotLow(s.samples, scored, r.low)
	}
	r.spread, r.spreadKnown = meanSpread(s.samples, scored), true
	r.startLag, r.startLagKnown = startLag(s.samples, scored), true
	r.scratch, r.subsampled = nil, false
	s.tried[crf] = r
	if s.record != nil {
		s.record(s.o.Preset, crf, r)
	}
	s.why = "the pick, scored again on every frame"
	s.emit(s.stepEvent(EncodeSearchStep, crf, r))
	s.why = ""
	return r, nil
}

// rangeTrials is how many tries bisection needs at most for lo..hi.
func rangeTrials(lo, hi int) int {
	if lo > hi {
		return 0
	}
	return bits.Len(uint(hi - lo + 1))
}

// closeEnough is by how much a passing result may beat the target for the
// search to stop there: CloseEnoughVMAF, or WholeCloseEnough for a clip
// sampled whole, unless its size is near losing the comparison (a higher
// CRF might then win it).
func (s *searcher) closeEnough(r sampleResult) float64 {
	if s.keep && s.o.WholeCloseEnough > s.o.CloseEnoughVMAF && (s.closeCall == nil || !s.closeCall(r)) {
		return s.o.WholeCloseEnough
	}
	return s.o.CloseEnoughVMAF
}

// slack is how far a result is above the target (negative: below), on
// whichever of the two conditions in passes is tighter.
func (s *searcher) slack(r sampleResult) float64 {
	return min(r.vmaf-s.meanBar(r), r.low-(s.o.TargetVMAF-s.o.LowVMAFMargin))
}

// upscaleBox is the frame a source smaller than 1080p is scaled up into
// for scoring, "1920:1080" (or "1080:1920" for portrait); ok is false
// for 1080p and larger. A letterboxed 1920×800 film fills the width
// already, so it isn't upscaled.
func upscaleBox(w, h int) (string, bool) {
	if w <= 0 || h <= 0 {
		return "", false
	}
	if w >= h {
		return "1920:1080", w < 1920 && h < 1080
	}
	return "1080:1920", h < 1920 && w < 1080
}

// SearchStartCRF is the CRF the quality search tries first for a video
// of this size: about where files of its resolution class (see
// ResolutionClass) settled in the telemetry up to 0.4.27, rounded down a
// little. Medians of the final CRF there: SD 24.5 (6 files), 720p 32
// (31), 1080p 38 (250, middle half 34–41), 4K 45–51 (2). 1440p had no
// files, so it sits just above 1080p. The class goes by the long and
// short sides, so a portrait 1080×1920 clip counts as 1080p, and a
// letterboxed 1920×800 film too. Until 0.4.28 the start went by width
// alone (20 up to 1280 wide, 22 to 2560, else 27): 1080p files that
// started at 20 or 22 ended at a median of 36–41, none within 3.
func SearchStartCRF(info *MediaInfo) int {
	if info == nil {
		return 37
	}
	switch ResolutionClass(info.Width, info.Height) {
	case "SD":
		return 24
	case "720p":
		return 32
	case "1440p":
		return 38
	case "4K":
		return 45
	default: // 1080p, unknown
		return 37
	}
}

// bracketAim is how far past the target (in VMAF points) the search
// aims while every try so far is on one side of it, so the next try is
// likely to land on the other side and bracket the answer. VMAF is not a
// straight line in the CRF, so aiming exactly at the target tends to
// creep up on it one side at a time.
const bracketAim = 0.2

// note reports a turn the search took, for its table and log.
func (s *searcher) note(text string) {
	if s.emit != nil {
		s.emit(EncodeEvent{Kind: EncodeSearchNote, Stage: text})
	}
}

// failSeen reports whether any CRF tried so far failed.
func (s *searcher) failSeen() bool {
	for _, r := range s.tried {
		if !s.passes(r) {
			return true
		}
	}
	return false
}

// guess predicts the highest passing CRF in lo..hi from the CRFs tried so
// far: interpolated between the closest pass and fail when there are
// both; else extrapolated, from the two tries nearest the answer or from
// one try at fallbackSlope, aiming bracketAim past the target.
// same > 0 says the last tries all landed on one side (passed, or
// failed): the other side's score then counts for less, by half each
// time, so the guess moves towards it (the Illinois method). It also
// says why the search tries that CRF next.
func (s *searcher) guess(lo, hi, same int, lastPassed bool) (int, string) {
	mid := func(why string) (int, string) {
		return (lo + hi) / 2, fmt.Sprintf("halfway between CRF %d and %d (%s)", lo, hi, why)
	}
	crfs := make([]int, 0, len(s.tried))
	for crf := range s.tried {
		crfs = append(crfs, crf)
	}
	sort.Ints(crfs)
	pass, fail := -1, -1
	for _, crf := range crfs {
		if s.passes(s.tried[crf]) {
			pass = crf
		} else if fail < 0 {
			fail = crf
		}
	}
	// a and b are the two tries to draw the line through, aim the slack
	// to find on it.
	var a, b int
	aim := 0.0
	side := "all failed so far: aiming lower, for a pass"
	switch {
	case pass >= 0 && fail >= 0:
		sa, sb := s.slack(s.tried[pass]), s.slack(s.tried[fail])
		w := math.Pow(0.5, float64(same))
		if lastPassed {
			sb *= w
		} else {
			sa *= w
		}
		if sa-sb <= 0 {
			return mid("scores don't fall as the CRF rises")
		}
		// Aim SearchAim above the target (but no further than halfway
		// from the target to the pass's score), so the pick lands in the
		// upper part of the tolerance. Rounded, not floored: the next try
		// then tends to land just past the aim as often as just before it.
		e := math.Min(s.o.SearchAim, sa/2)
		return clampGuess(float64(pass)+(sa-e)/(sa-sb)*float64(fail-pass)+0.5, lo, hi),
			fmt.Sprintf("interpolated between CRF %d ✓ and %d ✗", pass, fail)
	case fail < 0: // all passed: look higher, aiming for a fail
		aim = s.o.SearchAim - bracketAim
		side = "all passed so far: aiming higher, for a fail"
		if len(crfs) >= 2 {
			a, b = crfs[len(crfs)-2], crfs[len(crfs)-1]
		} else {
			a, b = crfs[0], -1
		}
	default: // all failed: look lower, aiming for a pass
		aim = s.o.SearchAim + bracketAim
		if len(crfs) >= 2 {
			a, b = crfs[0], crfs[1]
		} else {
			a, b = crfs[0], -1
		}
	}
	sa := s.slack(s.tried[a])
	if b < 0 {
		step := math.Max(-maxGuessStep, math.Min(maxGuessStep, (sa-aim)/fallbackSlope))
		return clampGuess(float64(a)+step, lo, hi), fmt.Sprintf("%s (%+.2f from the target at CRF %d)", side, sa, a)
	}
	sb := s.slack(s.tried[b])
	if sa <= sb { // scores not falling as the CRF rises: no line to follow
		return mid("scores don't fall as the CRF rises")
	}
	return clampGuess(float64(a)+(sa-aim)/(sa-sb)*float64(b-a), lo, hi), fmt.Sprintf("%s (extrapolated from CRF %d and %d)", side, a, b)
}

// clampGuess rounds a predicted CRF down, into lo..hi.
func clampGuess(at float64, lo, hi int) int {
	if math.IsNaN(at) {
		return (lo + hi) / 2
	}
	return int(math.Min(math.Max(math.Floor(at), float64(lo)), float64(hi)))
}

// ensureSamples extracts the samples if that was put off (loadSamples).
func (s *searcher) ensureSamples() error {
	if s.samples != nil || s.loadSamples == nil {
		return nil
	}
	start := time.Now()
	smp, err := s.loadSamples()
	if s.stages != nil {
		s.stages.Extract += since(s.ctx, start)
	}
	if err != nil {
		return err
	}
	s.samples = smp
	return nil
}

// stage reports what the search is running: sample i (from 0) of the
// current CRF, encoding or scoring, pct through that run.
func (s *searcher) stage(crf, i int, scoring bool, pct float64) {
	n := len(s.samples)
	what := "encoding"
	part := (1 - vmafShare) * pct / 100
	if scoring {
		what = "scoring VMAF of"
		part = 1 - vmafShare + vmafShare*pct/100
	}
	stage := what + " the sample"
	if n > 1 {
		stage = fmt.Sprintf("%s sample %d of %d", what, i+1, n)
	}
	total := max(s.expect, s.trials+1)
	s.done = math.Max(s.done, math.Min(1, (float64(s.trials)+(float64(i)+part)/float64(max(n, 1)))/float64(total)))
	s.emit(EncodeEvent{Kind: EncodeStage, CRF: crf, Stage: stage, Percent: pct, Done: s.done})
}

// progressPercent returns an ffmpeg -progress line handler that reports
// how far through seconds of video it is.
func progressPercent(seconds float64, report func(pct float64)) func(string) {
	last := -1.0
	return func(line string) {
		key, val, _ := strings.Cut(line, "=")
		if key != "out_time_us" || seconds <= 0 {
			return
		}
		us, err := strconv.ParseFloat(val, 64)
		if err != nil {
			return
		}
		pct := math.Min(100, math.Max(0, us/1e6/seconds*100))
		if pct-last >= 1 || pct == 100 {
			last = pct
			report(pct)
		}
	}
}

// progressFrames returns an ffmpeg -progress line handler that reports
// how far through total frames it is.
func progressFrames(total int, report func(pct float64)) func(string) {
	last := -1.0
	return func(line string) {
		key, val, _ := strings.Cut(line, "=")
		if key != "frame" || total <= 0 {
			return
		}
		n, err := strconv.Atoi(strings.TrimSpace(val))
		if err != nil {
			return
		}
		pct := math.Min(100, math.Max(0, float64(n)/float64(total)*100))
		if pct-last >= 1 || (pct == 100 && last < 100) {
			last = pct
			report(pct)
		}
	}
}

// try encodes every sample at crf and scores it against the sample.
func (s *searcher) try(ctx context.Context, crf int) (sampleResult, error) {
	if r, ok := s.tried[crf]; ok {
		return r, nil
	}
	if s.known != nil {
		if r, ok := s.known(s.o.Preset, crf); ok && (r.spreadKnown || s.o.SpreadMargin == 0) && (r.startLagKnown || s.o.StartMargin == 0) {
			s.tried[crf] = r
			s.trials++
			s.reused++
			s.why = joinNotes(s.why, "measured earlier")
			s.emit(s.stepEvent(EncodeSearchStep, crf, r))
			s.why = ""
			return r, nil
		}
	}
	s.ran++
	if s.measure != nil {
		r := s.measure(s.o, crf)
		s.tried[crf] = r
		s.trials++
		if s.measured != nil {
			s.measured(s.o.Preset, r)
		}
		if s.record != nil {
			s.record(s.o.Preset, crf, r)
		}
		s.emit(s.stepEvent(EncodeSearchStep, crf, r))
		s.why = ""
		return r, nil
	}
	if err := s.ensureSamples(); err != nil {
		return sampleResult{}, err
	}
	var scored [][]float64
	var sizes sampleSizes
	var encodes, scratch []string
	var per []SampleScore
	var took time.Duration
	for i, smp := range s.samples {
		enc := filepath.Join(s.work, fmt.Sprintf("enc%d-crf%d-s%d.mkv", i, crf, s.o.Preset))
		args := []string{"-hide_banner", "-nostdin", "-y", "-i", smp.path, "-map", "0:v:0"}
		args = append(args, videoArgs(s.o, s.info, crf, s.grain)...)
		args = append(args, "-an", "-progress", "pipe:1", "-nostats", "-f", "matroska", enc)
		s.stage(crf, i, false, 0)
		start := time.Now()
		err := runFFmpeg(ctx, s.o.FFmpeg, args, progressPercent(smp.seconds, func(pct float64) { s.stage(crf, i, false, pct) }))
		encTook := since(ctx, start)
		took += encTook
		if err != nil {
			return sampleResult{}, fmt.Errorf("encoding a sample at CRF %d: %w", crf, err)
		}
		st, err := os.Stat(enc)
		if err != nil {
			return sampleResult{}, err
		}
		s.stage(crf, i, true, 0)
		scoreStart := time.Now()
		v, err := s.vmaf(ctx, enc, smp, s.subsample, func(pct float64) { s.stage(crf, i, true, pct) })
		scoreTook := since(ctx, scoreStart)
		if err != nil {
			return sampleResult{}, err
		}
		switch {
		case s.keep:
			encodes = append(encodes, enc)
		case s.subsample > 1:
			scratch = append(scratch, enc)
		default:
			_ = os.Remove(enc)
		}
		scored = append(scored, v)
		if !smp.hard { // a hard stretch would skew the size prediction
			sizes = sizes.add(sampleSizes{Src: smp.size, Enc: st.Size(), Seconds: smp.seconds})
		}
		per = append(per, SampleScore{Start: smp.start, Seconds: smp.seconds, VMAF: mean(v), LowVMAF: percentile(v, 5), Frames: len(v),
			SrcBytes: smp.size, EncBytes: st.Size(), EncodeSec: encTook.Seconds(), VMAFSec: scoreTook.Seconds(), Hard: smp.hard})
	}
	vm, low := poolScores(s.samples, scored, s.info)
	if s.blendSpots {
		low = blendSpotLow(s.samples, scored, low)
	}
	r := sampleResult{vmaf: vm, low: low, spread: meanSpread(s.samples, scored), spreadKnown: true,
		startLag: startLag(s.samples, scored), startLagKnown: true, percent: sizes.percent(), sizes: sizes, encodeTime: took,
		encodes: encodes, scratch: scratch, subsampled: s.subsample > 1, perSample: per}
	s.tried[crf] = r
	s.trials++
	if s.measured != nil {
		s.measured(s.o.Preset, r)
	}
	if s.record != nil {
		s.record(s.o.Preset, crf, r)
	}
	s.done = math.Max(s.done, float64(s.trials)/float64(max(s.expect, s.trials+1)))
	s.emit(s.stepEvent(EncodeSearchStep, crf, r))
	s.why = ""
	return r, nil
}

// raisesBar reports whether the samples may have to beat the target by a
// margin (see meanBar).
func (o EncodeOptions) raisesBar() bool {
	return o.SpreadMargin > 0 || o.StartMargin > 0 || o.ShortClipMargin > 0
}

// plainBar is o with the samples judged on the target itself.
func (o EncodeOptions) plainBar() EncodeOptions {
	o.SpreadMargin, o.StartMargin, o.ShortClipMargin = 0, 0, 0
	return o
}

// plainMayWin reports whether searching j again for the target itself could
// pick a higher CRF, so a smaller file, than the one it settled on: its
// samples there beat the target by more than the search would stop at.
func (o EncodeOptions) plainMayWin(j *EncodeJob) bool {
	return j.VMAF-o.TargetVMAF > o.CloseEnoughVMAF && j.LowVMAF-(o.TargetVMAF-o.LowVMAFMargin) > o.CloseEnoughLow
}

// passes reports whether a result meets the target: the mean score, and
// the worst 5% of frames within LowVMAFMargin of it.
func (s *searcher) passes(r sampleResult) bool {
	return r.vmaf >= s.meanBar(r) && r.low >= s.o.TargetVMAF-s.o.LowVMAFMargin
}

// meanBar is what the samples' mean must reach: the target plus
// SpreadMargin times how far apart the samples' own means are, plus
// StartMargin times how far the start sample trails them, plus
// ShortClipMargin when one sample stands for the file. The spread and the
// start raise it by at most MaxRaise together.
func (s *searcher) meanBar(r sampleResult) float64 {
	raise, _ := s.o.raise(r)
	return s.o.TargetVMAF + s.o.shortMargin(s.info) + raise
}

// raise is how far r's spread and start sample raise the bar, and whether
// MaxRaise limited it.
func (o EncodeOptions) raise(r sampleResult) (points float64, limited bool) {
	points = o.SpreadMargin*r.spread + o.StartMargin*r.startLag
	if o.MaxRaise > 0 && points > o.MaxRaise {
		return o.MaxRaise, true
	}
	return points, false
}

// startLag is how far the start sample's mean falls below the regular
// (not hard) samples' mean, frames counting alike: 0 when it scores as
// well or better, or there is no start sample.
func startLag(samples []sample, v [][]float64) float64 {
	var reg []float64
	start, ok := 0.0, false
	for i, x := range v {
		if len(x) == 0 || i >= len(samples) {
			continue
		}
		switch {
		case samples[i].isStart:
			start, ok = mean(x), true
		case !samples[i].hard:
			reg = append(reg, x...)
		}
	}
	if !ok || len(reg) == 0 {
		return 0
	}
	return max(0, mean(reg)-start)
}

// meanSpread is how far apart the regular (not hard) samples' means
// are, on the scale of two samples: 0 with fewer than 2.
//
// The best-minus-worst range of more samples is wider for the same file
// (each extra sample is another chance at an outlier), so a long file's
// 6 samples would face a higher bar than a short file's 2 that agree as
// well. The range is scaled by d2(spreadBaseSamples)/d2(n), d2 being the
// expected range of n draws from a unit normal, so files with
// spreadBaseSamples samples, the count SpreadMargin was tuned on, keep
// their bar.
func meanSpread(samples []sample, v [][]float64) float64 {
	lo, hi, n := math.Inf(1), math.Inf(-1), 0
	for i, x := range v {
		if len(x) == 0 || i < len(samples) && samples[i].hard {
			continue
		}
		m := mean(x)
		lo, hi, n = math.Min(lo, m), math.Max(hi, m), n+1
	}
	if n < 2 {
		return 0
	}
	return (hi - lo) * rangeFactor(spreadBaseSamples) / rangeFactor(n)
}

// spreadBaseSamples is the sample count meanSpread is scaled to: the
// default Samples, on which SpreadMargin was tuned.
const spreadBaseSamples = 2

// rangeFactor is d2(n), the expected range of n draws from a unit normal
// (n from 2; past the table it grows slowly, so the last entry is used).
func rangeFactor(n int) float64 {
	d2 := []float64{2: 1.128, 1.693, 2.059, 2.326, 2.534, 2.704, 2.847, 2.970, 3.078}
	return d2[min(max(n, 2), len(d2)-1)]
}

func mean(v []float64) float64 {
	if len(v) == 0 {
		return 0
	}
	var sum float64
	for _, x := range v {
		sum += x
	}
	return sum / float64(len(v))
}

// poolScores is the mean and worst 5% of the samples' frame scores, v[i]
// being samples[i]'s. Every frame counts the same, unless a redo added hard
// samples (see hardSpots): each of those then stands for its own stretch
// of the file and the regular samples for the rest, so the hardest
// stretches weigh about as much as they do in the whole file, and not a
// third or half of it.
func poolScores(samples []sample, v [][]float64, info *MediaInfo) (vmaf, low float64) {
	var hardSecs, regFrames float64
	hard := false
	for i, smp := range samples {
		if i >= len(v) {
			break
		}
		if smp.hard {
			hard, hardSecs = true, hardSecs+smp.seconds
		} else {
			regFrames += float64(len(v[i]))
		}
	}
	if !hard || info == nil || info.Duration <= hardSecs || regFrames == 0 {
		var all []float64
		for _, x := range v {
			all = append(all, x...)
		}
		return mean(all), percentile(all, 5)
	}
	var scores, weights []float64
	for i, x := range v {
		if len(x) == 0 {
			continue
		}
		w := (info.Duration - hardSecs) / regFrames
		if i < len(samples) && samples[i].hard {
			w = samples[i].seconds / float64(len(x))
		}
		for _, f := range x {
			scores, weights = append(scores, f), append(weights, w)
		}
	}
	return weightedMean(scores, weights), weightedPercentile(scores, weights, 5)
}

// blendSpotLow is what a redo with samples at the hardest stretches
// (spot) tracks for the worst 5%: halfway between the pooled worst 5%
// (low) and the spot samples' own worst 5%, averaged. The whole file's
// worst 5% is mostly frames like those stretches, so it rises with the
// CRF faster than the pooled figure, where they weigh only their few
// seconds; in 0.4.18's telemetry it rose about halfway between the two.
// A redo that held the pooled figure's gap at the failed CRF fixed
// overshot: one file went from CRF 43 to 30 and came out 3.3 over the
// floor; following this it would have stopped at about 37. low when
// there are no spot samples.
func blendSpotLow(samples []sample, v [][]float64, low float64) float64 {
	var spots []float64
	for i, x := range v {
		if len(x) > 0 && i < len(samples) && samples[i].spot {
			spots = append(spots, percentile(x, 5))
		}
	}
	if len(spots) == 0 {
		return low
	}
	return (low + mean(spots)) / 2
}

func weightedMean(v, w []float64) float64 {
	var sum, total float64
	for i, x := range v {
		sum += x * w[i]
		total += w[i]
	}
	if total == 0 {
		return 0
	}
	return sum / total
}

// weightedPercentile is the p-th percentile of v, each value counting
// its weight in w: the lowest value at which the weights so far reach p%
// of the total (nearest rank, as percentile).
func weightedPercentile(v, w []float64, p float64) float64 {
	if len(v) == 0 {
		return 0
	}
	idx := make([]int, len(v))
	var total float64
	for i := range idx {
		idx[i] = i
		total += w[i]
	}
	sort.SliceStable(idx, func(a, b int) bool { return v[idx[a]] < v[idx[b]] })
	need, sum := p/100*total, 0.0
	for _, i := range idx {
		sum += w[i]
		if sum >= need {
			return v[i]
		}
	}
	return v[idx[len(idx)-1]]
}

// percentile is the p-th percentile (nearest rank) of v.
func percentile(v []float64, p float64) float64 {
	if len(v) == 0 {
		return 0
	}
	sorted := append([]float64(nil), v...)
	sort.Float64s(sorted)
	rank := int(math.Ceil(p / 100 * float64(len(sorted))))
	return sorted[min(max(rank, 1), len(sorted))-1]
}

// vmaf scores the encoded sample against the reference sample frame by
// frame. Synthetic film grain is left out of the decode (grain that is
// re-created on playback never matches the original pixel for pixel, so
// VMAF would count it as damage). Sources over 2560 pixels on the longer side use the
// 4K model; sources under 1080 lines are upscaled to 1080 for the 1080p
// model.
// report, if set, gets the percentage of the sample scored so far.
func (s *searcher) vmaf(ctx context.Context, encoded string, smp sample, subsample int, report func(pct float64)) ([]float64, error) {
	s.vmafRuns++
	if s.stages != nil {
		defer func(start time.Time) { s.stages.SampleVMAF += since(ctx, start) }(time.Now())
	}
	return scoreVMAF(ctx, vmafRun{o: s.o, info: s.info, work: s.work, grain: s.grain,
		log: fmt.Sprintf("vmaf%d.json", s.vmafRuns), encoded: encoded, ref: smp.path,
		subsample: subsample, report: report})
}

// vmafRun is one VMAF measurement: encoded (its first video stream)
// against ref's video stream refStream.
type vmafRun struct {
	o         EncodeOptions
	info      *MediaInfo
	work      string // ffmpeg runs here; the log is written here
	grain     int
	log       string // the log's name in work
	encoded   string
	ref       string
	refStream int
	subsample int // score every subsample-th frame (0 or 1: all)
	report    func(pct float64)
	// frames, if set, gets each score's frame number.
	frames *[]int
	// traits, if set, also measures the original's picture in the same
	// pass (see traitsBranch).
	traits **ContentTraits
	// v1Model, if set, is a VMAF v1 model to score the same frames with in
	// the same pass; v1 gets its scores.
	v1Model string
	v1      *[]float64
}

// scoreVMAF runs a VMAF measurement and returns the frame scores.
func scoreVMAF(ctx context.Context, v vmafRun) ([]float64, error) {
	// A dropped or extra frame shifts every later comparison and wrecks the
	// score, so make sure the two line up first.
	ne, err1 := packetCount(ctx, v.o.FFprobe, v.encoded, 0)
	nr, err2 := packetCount(ctx, v.o.FFprobe, v.ref, v.refStream)
	if err := errors.Join(err1, err2); err != nil {
		return nil, fmt.Errorf("counting frames: %w", err)
	}
	if ne != nr {
		// A stream-copied cut can keep a packet the decoder drops, such as
		// a leading frame that refers to a picture before the cut (open
		// GOP). The encode never had it, and the score's decode of the
		// original drops it too, so the frames still line up: count what
		// the original decodes to before calling it a mismatch.
		nd, err := frameCount(ctx, v.o.FFprobe, v.ref, v.refStream)
		if err != nil {
			return nil, fmt.Errorf("counting frames: %w", err)
		}
		if ne != nd {
			return nil, fmt.Errorf("%w: the encode has %d frames but the original has %d", errFrameMismatch, ne, nd)
		}
	}
	// The log path is relative to the work folder: a Windows drive letter
	// would break the filter syntax.
	opts := fmt.Sprintf("n_threads=%d:log_fmt=json:log_path=%s", runtime.NumCPU(), v.log)
	if v.subsample > 1 {
		opts += fmt.Sprintf(":n_subsample=%d", v.subsample)
	}
	model := ""
	if uses4KModel(v.info) {
		model = "version=vmaf_4k_v0.6.1"
	}
	if v.v1Model != "" {
		// Two models in one pass share the decoding. Each needs a name in
		// the log; the first keeps the one it has when alone.
		if model == "" {
			model = "version=vmaf_v0.6.1"
		}
		model += `\\:name=vmaf|version=` + v.v1Model + `\\:name=vmaf_v1`
	}
	if model != "" {
		opts += ":model=" + model
	}
	// The 1080p model assumes a 1080p picture on a TV. Smaller sources are
	// watched upscaled, so score them that way: both sides are scaled
	// (bicubic, like a typical player) to fill a 1920×1080 frame, or
	// 1080×1920 for portrait video, keeping the shape.
	//
	// Frames are paired by number, not by timestamp: the counts match
	// (checked above), but containers round timestamps differently (MKV
	// to the millisecond, MP4 to its own time base), so pairing by time
	// can match a frame with its neighbour and wreck the score.
	prep := "settb=AVTB,setpts=N,format=yuv420p10le"
	if box, ok := upscaleBox(v.info.Width, v.info.Height); ok {
		prep += ",scale=" + box + ":force_original_aspect_ratio=decrease:force_divisible_by=2:flags=bicubic"
	}
	filter := fmt.Sprintf("[0:v:0]%s[dis];[1:v:%d]%s[ref];[dis][ref]libvmaf=%s", prep, v.refStream, prep, opts)
	if v.traits != nil {
		// The original is decoded for the score anyway: measure its
		// picture from the same frames.
		filter = fmt.Sprintf("[0:v:0]%s[dis];[1:v:%d]split[ref0][pic];[ref0]%s[ref];[dis][ref]libvmaf=%s;%s",
			prep, v.refStream, prep, opts, traitsBranch("pic"))
	}
	args := []string{"-hide_banner", "-nostdin"}
	if v.grain > 0 {
		args = append(args, "-export_side_data", "film_grain")
	}
	args = append(args, "-i", v.encoded, "-i", v.ref, "-lavfi", filter, "-progress", "pipe:1", "-nostats", "-f", "null", "-")
	var onLine func(string)
	if v.report != nil {
		// setpts=N above makes the output's clock count frames in
		// microseconds, so out_time stays near 0 until the end: count
		// frames instead.
		onLine = progressFrames(ne, v.report)
	}
	if err := runFFmpegIn(ctx, v.work, v.o.FFmpeg, args, onLine, nil); err != nil {
		return nil, fmt.Errorf("measuring VMAF: %w", err)
	}
	if v.traits != nil {
		*v.traits = readTraits(v.work) // only for the telemetry: nil if unreadable
	}
	logPath := filepath.Join(v.work, v.log)
	defer func() { _ = os.Remove(logPath) }()
	b, err := os.ReadFile(logPath)
	if err != nil {
		return nil, fmt.Errorf("measuring VMAF: no log written: %w", err)
	}
	var log struct {
		Frames []struct {
			FrameNum int `json:"frameNum"`
			Metrics  struct {
				VMAF *float64 `json:"vmaf"`
				V1   *float64 `json:"vmaf_v1"`
			} `json:"metrics"`
		} `json:"frames"`
	}
	if err := json.Unmarshal(b, &log); err != nil {
		return nil, fmt.Errorf("measuring VMAF: unreadable log: %w", err)
	}
	var scores []float64
	for _, f := range log.Frames {
		if f.Metrics.VMAF != nil {
			scores = append(scores, *f.Metrics.VMAF)
			if v.frames != nil {
				*v.frames = append(*v.frames, f.FrameNum)
			}
			if v.v1 != nil && f.Metrics.V1 != nil {
				*v.v1 = append(*v.v1, *f.Metrics.V1)
			}
		}
	}
	if len(scores) == 0 {
		return nil, errors.New("measuring VMAF: no frame scores")
	}
	return scores, nil
}

// errFrameMismatch: the two sides of a VMAF measurement have different
// frame counts, so it can't line them up.
var errFrameMismatch = errors.New("frame counts differ")

// packetCount counts the packets (frames) of a file's video stream
// stream without decoding it.
func packetCount(ctx context.Context, ffprobe, path string, stream int) (int, error) {
	out, err := exec.CommandContext(ctx, ffprobe, "-v", "error", "-select_streams", fmt.Sprintf("v:%d", stream), "-count_packets",
		"-show_entries", "stream=nb_read_packets", "-of", "csv=p=0", path).Output()
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(strings.Split(strings.TrimSpace(string(out)), "\n")[0]))
}

// frameCount counts the frames a file's video stream stream decodes to.
// Slower than packetCount: it decodes the stream.
func frameCount(ctx context.Context, ffprobe, path string, stream int) (int, error) {
	out, err := exec.CommandContext(ctx, ffprobe, "-v", "error", "-select_streams", fmt.Sprintf("v:%d", stream), "-count_frames",
		"-show_entries", "stream=nb_read_frames", "-of", "csv=p=0", path).Output()
	if err != nil {
		return 0, err
	}
	return strconv.Atoi(strings.TrimSpace(strings.Split(strings.TrimSpace(string(out)), "\n")[0]))
}

func runFFmpeg(ctx context.Context, ffmpeg string, args []string, onLine func(string)) error {
	return runFFmpegCapture(ctx, ffmpeg, args, onLine, nil)
}

func runFFmpegCapture(ctx context.Context, ffmpeg string, args []string, onLine func(string), capture io.Writer) error {
	return runFFmpegIn(ctx, "", ffmpeg, args, onLine, capture)
}

// runFFmpegIn runs ffmpeg in dir (if set), feeding each stdout line to
// onLine and copying stderr to capture (if set). On failure the error
// carries the last line ffmpeg printed. Cancelling ctx stops ffmpeg.
func runFFmpegIn(ctx context.Context, dir, ffmpeg string, args []string, onLine func(string), capture io.Writer) error {
	cmd := exec.CommandContext(ctx, ffmpeg, args...)
	cmd.Dir = dir
	tail := &tailBuffer{max: 8 << 10}
	if capture != nil {
		cmd.Stderr = io.MultiWriter(tail, capture)
	} else {
		cmd.Stderr = tail
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	g := pauseOf(ctx)
	where, canFreeze := ctx.Value(freezeKey{}).(string)
	if !canFreeze {
		where = "search"
	}
	// A pause at once holds the run here before ffmpeg starts.
	if err := g.wait(ctx, where, ""); err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("ffmpeg could not be started: %w", err)
	}
	if g != nil && canFreeze && PauseNowSupported {
		stop := make(chan struct{})
		watched := make(chan struct{})
		go func() { defer close(watched); g.watch(cmd.Process, where, stop) }()
		defer func() { close(stop); <-watched }()
	}
	sc := bufio.NewScanner(stdout)
	for sc.Scan() {
		if onLine != nil {
			onLine(sc.Text())
		}
	}
	err = cmd.Wait()
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("ffmpeg failed: %s", firstLine(tail.String(), err))
	}
	return nil
}

// tailBuffer keeps the last max bytes written to it.
type tailBuffer struct {
	mu  sync.Mutex
	buf []byte
	max int
}

func (t *tailBuffer) Write(p []byte) (int, error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.buf = append(t.buf, p...)
	if len(t.buf) > t.max {
		t.buf = t.buf[len(t.buf)-t.max:]
	}
	return len(p), nil
}

func (t *tailBuffer) String() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return string(t.buf)
}

// EncodeSummary totals an encode run.
type EncodeSummary struct {
	Total, Queued, Encoded, Skipped, Failed, Cancelled int
	NotWorth                                           int   // of Skipped: predicted to lose the comparison
	CheckShort                                         int   // of Encoded: short of the target in the quality check
	Redone                                             int   // of Encoded: searched and encoded again after falling short
	SourceBytes, OutputBytes                           int64 // encoded files only
	Time                                               time.Duration
}

// SummarizeEncode totals a plan.
func SummarizeEncode(p *EncodePlan) EncodeSummary {
	s := EncodeSummary{Total: len(p.Jobs)}
	for _, j := range p.Jobs {
		s.Time += j.EncodeTime
		switch j.Status {
		case EncodeQueued:
			s.Queued++
		case EncodeDone:
			s.Encoded++
			if j.Redos > 0 {
				s.Redone++
			}
			if j.CheckShort {
				s.CheckShort++
			}
			s.SourceBytes += j.Source.Size
			s.OutputBytes += j.OutputSize
		case EncodeSkipped:
			s.Skipped++
			if j.NotWorth {
				s.NotWorth++
			}
		case EncodeFailed:
			s.Failed++
		case EncodeCancelled:
			s.Cancelled++
		}
	}
	return s
}
