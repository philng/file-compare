package engine

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
)

// This file re-encodes the files in the Original folder to AV1 (SVT-AV1 via
// ffmpeg) and writes them into the New folder, so the comparison can then
// pick the smaller good copy. ffmpeg and ffprobe are separate programs that
// are run, not linked in.

// EncodePreset names a set of encoder defaults.
type EncodePreset string

const (
	// PresetQuality favours speed and a safe quality margin.
	PresetQuality EncodePreset = "quality"
	// PresetCompact spends more encoding time for smaller files.
	PresetCompact EncodePreset = "compact"
)

// EncodePresets lists the presets in the order they are offered.
var EncodePresets = []EncodePreset{PresetQuality, PresetCompact}

// Describe is a one-line explanation of the preset.
func (p EncodePreset) Describe() string {
	switch p {
	case PresetCompact:
		return "smaller files, about twice as slow: speed 4, VMAF 94, film grain only on grainy sources"
	default:
		return "faster, extra quality margin: speed 6, VMAF 95, film grain 8"
	}
}

// FilmGrainAuto measures each source and turns film-grain synthesis on only
// for grainy ones.
const FilmGrainAuto = -1

// FilmGrainKeep turns film-grain synthesis off and keeps the source's real
// grain, at the cost of a bigger file: SVT-AV1's temporal filtering, which
// smooths grain away, is turned off too.
const FilmGrainKeep = -2

// Grain detection thresholds: the luma PSNR between a sample and a strongly
// denoised (hqdn3d) copy of it. Clean sources change little when denoised (high
// PSNR); grainy ones change a lot.
const (
	grainHeavyPSNR = 38.0 // below this: heavy grain, film-grain 15
	grainLightPSNR = 43.0 // below this: some grain, film-grain 10
)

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
	// CRF is the fixed quality used when TargetVMAF is 0, and the first
	// guess of the search otherwise. Lower is better quality, bigger file.
	CRF int
	// LowVMAFMargin also requires the worst 5% of frames to score at least
	// TargetVMAF - LowVMAFMargin, so a bad scene can't hide in the average.
	LowVMAFMargin float64
	// MinCRF and MaxCRF bound the search.
	MinCRF, MaxCRF int
	// FilmGrain is SVT-AV1's film-grain denoise level (0 off, up to 50),
	// FilmGrainAuto or FilmGrainKeep. A .filecompare-batch file can
	// override it for a folder with grain=N|auto|keep.
	FilmGrain int
	// KeyframeSeconds sets the keyframe interval, scaled to each file's
	// frame rate (scene cuts still get their own keyframes).
	KeyframeSeconds float64
	// Samples and SampleSeconds set how much of each file is test-encoded
	// for the search and for grain detection.
	Samples       int
	SampleSeconds float64
	// MaxEncodedPercent skips a file when the search predicts the AV1 video
	// will be more than this percentage of the original's video size, as
	// the saving would not be worth hours of encoding. 0 disables the check.
	MaxEncodedPercent float64
	// Batch reuses the CRF found for similar files (see GroupKey): later
	// files of a group only check one sample, and search near the group's
	// CRF if the score drifts.
	Batch bool
	// Extensions and AllFiles choose which files in Original are encoded,
	// as in Options.
	Extensions []string
	AllFiles   bool
}

// DefaultEncodeOptions returns the quality preset.
func DefaultEncodeOptions() EncodeOptions {
	o, _ := EncodeOptionsFor(PresetQuality)
	return o
}

// EncodeOptionsFor returns the defaults of a preset.
func EncodeOptionsFor(p EncodePreset) (EncodeOptions, error) {
	o := EncodeOptions{
		FFmpeg: "ffmpeg", FFprobe: "ffprobe",
		Preset: 6, TargetVMAF: 95, LowVMAFMargin: 5, CRF: 30, MinCRF: 10, MaxCRF: 55,
		FilmGrain: 8, KeyframeSeconds: 10,
		Samples: 4, SampleSeconds: 20, MaxEncodedPercent: 85, Batch: true,
	}
	switch p {
	case PresetQuality, "":
	case PresetCompact:
		o.Preset, o.TargetVMAF, o.FilmGrain = 4, 94, FilmGrainAuto
	default:
		return o, fmt.Errorf("unknown preset %q (choose quality or compact)", p)
	}
	return o, nil
}

func (o EncodeOptions) validate() error {
	switch {
	case o.Preset < 0 || o.Preset > 13:
		return errors.New("preset (speed) must be between 0 and 13")
	case o.TargetVMAF < 0 || o.TargetVMAF > 100:
		return errors.New("target VMAF must be between 0 (off) and 100")
	case o.CRF < 1 || o.CRF > 63:
		return errors.New("CRF must be between 1 and 63")
	case o.TargetVMAF > 0 && (o.MinCRF < 1 || o.MaxCRF > 63 || o.MinCRF > o.MaxCRF):
		return errors.New("the CRF search range must be within 1–63, minimum first")
	case o.FilmGrain != FilmGrainAuto && o.FilmGrain != FilmGrainKeep && (o.FilmGrain < 0 || o.FilmGrain > 50):
		return errors.New("film grain must be auto, keep, or between 0 and 50")
	case o.KeyframeSeconds <= 0:
		return errors.New("keyframe interval must be positive")
	case o.needsSamples() && (o.Samples < 1 || o.SampleSeconds <= 0):
		return errors.New("at least one sample of positive length is needed")
	case o.LowVMAFMargin < 0:
		return errors.New("the low-VMAF margin must be zero or positive")
	case o.MaxEncodedPercent < 0:
		return errors.New("maximum encoded size must be zero (off) or positive")
	}
	return nil
}

func (o EncodeOptions) needsSamples() bool {
	return o.TargetVMAF > 0 || o.FilmGrain == FilmGrainAuto
}

// GrainLabel names a film-grain setting.
func GrainLabel(g int) string {
	switch g {
	case FilmGrainAuto:
		return "auto"
	case FilmGrainKeep:
		return "keep real grain"
	}
	return strconv.Itoa(g)
}

// Mode describes how quality is chosen, e.g. for a summary line.
func (o EncodeOptions) Mode() string {
	grain := GrainLabel(o.FilmGrain)
	if o.TargetVMAF > 0 {
		return fmt.Sprintf("target VMAF %g, worst 5%% of frames ≥ %g (CRF %d–%d), speed %d, film grain %s", o.TargetVMAF, o.TargetVMAF-o.LowVMAFMargin, o.MinCRF, o.MaxCRF, o.Preset, grain)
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
	// CRFFrom says how the CRF was chosen: FromFixed, FromSearch,
	// FromBatch, FromNarrowed or FromCache.
	CRFFrom string
	// GrainPSNR is the grain measurement when film grain is auto (dB;
	// lower means grainier).
	GrainPSNR float64
	// VMAF and PredictedPercent come from the sample encodes (0 if none).
	VMAF             float64
	PredictedPercent float64
	OutputSize       int64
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
// run it again and only the files not yet encoded are done.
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
	// EncodeGrain reports the film-grain level chosen by detection.
	EncodeGrain
	// EncodeSearchStep reports one CRF tried by the search (CRF, VMAF,
	// Percent = predicted size as % of the original's video).
	EncodeSearchStep
	// EncodeProgress reports progress of the full encode (Percent, Speed).
	EncodeProgress
	// EncodeJobFinished is sent once a file is handled; Job.Status is final.
	EncodeJobFinished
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
}

// EncodeRunOptions control RunEncode.
type EncodeRunOptions struct {
	DryRun  bool
	OnEvent func(EncodeEvent)
}

// CheckTools verifies that ffmpeg and ffprobe run and that ffmpeg has the
// SVT-AV1 encoder, and the VMAF filter when the search needs it.
func CheckTools(ctx context.Context, opts EncodeOptions) error {
	if _, err := exec.LookPath(opts.FFprobe); err != nil {
		return fmt.Errorf("ffprobe not found (%s): install ffmpeg, or pass its location", opts.FFprobe)
	}
	out, err := exec.CommandContext(ctx, opts.FFmpeg, "-hide_banner", "-encoders").Output()
	if err != nil {
		return fmt.Errorf("ffmpeg could not be run (%s): install ffmpeg, or pass its location: %v", opts.FFmpeg, err)
	}
	if !strings.Contains(string(out), "libsvtav1") {
		return errors.New("this ffmpeg has no SVT-AV1 encoder (libsvtav1); use a build that includes it")
	}
	if opts.TargetVMAF > 0 {
		out, err := exec.CommandContext(ctx, opts.FFmpeg, "-hide_banner", "-filters").Output()
		if err != nil {
			return fmt.Errorf("ffmpeg could not list its filters: %v", err)
		}
		if !strings.Contains(string(out), "libvmaf") {
			return errors.New("this ffmpeg has no VMAF filter (libvmaf), which target-quality search needs; use a build that includes it, or set a fixed CRF")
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
func RunEncode(ctx context.Context, plan *EncodePlan, opts EncodeRunOptions) error {
	emit := func(e EncodeEvent) {
		if opts.OnEvent != nil {
			opts.OnEvent(e)
		}
	}
	todo := plan.Queued()
	if opts.DryRun || len(todo) == 0 {
		return nil
	}
	if err := CheckTools(ctx, plan.Options); err != nil {
		if ctx.Err() != nil {
			cancelRest(todo)
			return ctx.Err()
		}
		return err
	}
	batch := loadBatchState(plan)
	for i, j := range todo {
		ev := EncodeEvent{Index: i + 1, Total: len(todo), Job: j}
		if ctx.Err() != nil {
			cancelRest(todo[i:])
			return ctx.Err()
		}
		ev.Kind = EncodeJobStarted
		emit(ev)
		err := encodeOne(ctx, plan, batch, j, func(e EncodeEvent) {
			e.Index, e.Total, e.Job = ev.Index, ev.Total, j
			emit(e)
		})
		switch {
		case err == nil:
		case ctx.Err() != nil:
			j.Status = EncodeCancelled
			j.addNote("Encode cancelled; partial file removed")
		default:
			j.Status = EncodeFailed
			j.addNote(err.Error())
		}
		ev.Kind = EncodeJobFinished
		emit(ev)
		if j.Status == EncodeCancelled {
			cancelRest(todo[i+1:])
			return ctx.Err()
		}
	}
	return nil
}

func cancelRest(jobs []*EncodeJob) {
	for _, j := range jobs {
		j.Status = EncodeCancelled
		j.addNote("Run cancelled before this file")
	}
}

func encodeOne(ctx context.Context, plan *EncodePlan, batch *batchState, j *EncodeJob, emit func(EncodeEvent)) error {
	o, err := applyBatchSettings(plan.Options, plan.OriginalRoot, j.Source.Rel)
	if err != nil {
		return err
	}
	info, err := Probe(ctx, o.FFprobe, j.Source.Path)
	if err != nil {
		return err
	}
	j.Info = info
	if info.Codec == "av1" {
		j.Status = EncodeSkipped
		j.Note = "Already AV1; not re-encoded"
		return nil
	}
	if info.DolbyVision == 5 {
		j.Status = EncodeSkipped
		j.Note = "Dolby Vision profile 5 has no HDR10 fallback, so the AV1 colours would be wrong; not encoded"
		return nil
	}
	// Read HDR10 metadata whenever the video could carry it: some files
	// have it without tagging the transfer function on the stream.
	if info.HDR() || strings.Contains(info.PixFmt, "10") || strings.Contains(info.PixFmt, "12") {
		if err := ProbeHDR10(ctx, o.FFprobe, j.Source.Path, info); err != nil {
			return err
		}
	}
	j.CRF, j.FilmGrain, j.CRFFrom = o.CRF, o.FilmGrain, FromFixed

	if o.TargetVMAF > 0 {
		crf, err := chooseQuality(ctx, o, plan, batch, j, emit)
		if err != nil {
			return err
		}
		if crf < 0 {
			j.Status = EncodeSkipped
			j.Note = fmt.Sprintf("VMAF %g not reached even at CRF %d (got %.1f); not encoded", o.TargetVMAF, o.MinCRF, j.VMAF)
			return nil
		}
		j.CRF = crf
		if o.MaxEncodedPercent > 0 && j.PredictedPercent > o.MaxEncodedPercent {
			j.Status = EncodeSkipped
			j.Note = fmt.Sprintf("AV1 would be about %.0f%% of the original's video size (over the %g%% limit); not worth encoding", j.PredictedPercent, o.MaxEncodedPercent)
			return nil
		}
	} else if o.FilmGrain == FilmGrainAuto {
		work, err := os.MkdirTemp("", "filecompare-encode-")
		if err != nil {
			return err
		}
		defer func() { _ = os.RemoveAll(work) }()
		samples, err := extractSamples(ctx, o, j.Source.Path, info, work)
		if err != nil {
			return err
		}
		psnr, err := grainPSNR(ctx, o.FFmpeg, samples)
		if err != nil {
			return err
		}
		j.GrainPSNR, j.FilmGrain = psnr, grainLevel(psnr)
		emit(EncodeEvent{Kind: EncodeGrain})
	}

	if _, err := os.Lstat(j.Dest); err == nil {
		j.Status = EncodeSkipped
		j.Note = "Destination already exists; not overwritten"
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(j.Dest), 0o755); err != nil {
		return err
	}
	tmp := partialPath(j.Dest)
	_ = os.Remove(tmp) // a partial left by an interrupted earlier run
	args := []string{"-hide_banner", "-nostdin", "-y", "-i", j.Source.Path,
		"-map", fmt.Sprintf("0:v:%d", info.VideoIndex), "-map", "0:a?", "-map", "0:s?", "-map", "0:t?",
		"-map_metadata", "0", "-map_chapters", "0"}
	args = append(args, videoArgs(o, info, j.CRF, j.FilmGrain)...)
	args = append(args, "-c:a", "copy", "-c:s", "copy", "-c:t", "copy")
	for i, c := range info.Subtitles {
		if c == "mov_text" { // MP4 text subtitles can't go into MKV as-is
			args = append(args, fmt.Sprintf("-c:s:%d", i), "srt")
		}
	}
	args = append(args, "-progress", "pipe:1", "-nostats", "-f", "matroska", tmp)
	var percent float64
	var speed string
	err = runFFmpeg(ctx, o.FFmpeg, args, func(line string) {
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
		return err
	}
	out, err := os.Stat(tmp)
	if err != nil || out.Size() == 0 {
		_ = os.Remove(tmp)
		return errors.New("ffmpeg produced no output")
	}
	if err := verifyEncode(ctx, o.FFprobe, info, tmp); err != nil {
		_ = os.Remove(tmp)
		return err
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
	params := "tune=0"
	if grain > 0 {
		params += fmt.Sprintf(":film-grain=%d", grain)
	} else if grain == FilmGrainKeep {
		params += ":enable-tf=0"
	}
	// HDR10 static metadata, which ffmpeg does not always pass on itself.
	if info.MasteringDisplay != "" {
		params += ":mastering-display=" + info.MasteringDisplay
	}
	if info.ContentLight != "" {
		params += ":content-light=" + info.ContentLight
	}
	args := []string{"-c:v", "libsvtav1", "-preset", strconv.Itoa(o.Preset), "-crf", strconv.Itoa(crf),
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
	path string
	size int64
}

// extractSamples copies short stretches of the video stream, spread across
// the file, without re-encoding them. A short file is used whole.
func extractSamples(ctx context.Context, o EncodeOptions, src string, info *MediaInfo, work string) ([]sample, error) {
	n, secs := o.Samples, o.SampleSeconds
	whole := info.Duration <= 0 || info.Duration < float64(n)*secs*2
	if whole {
		n = 1
	}
	var out []sample
	for i := 0; i < n; i++ {
		p := filepath.Join(work, fmt.Sprintf("sample%d.mkv", i))
		args := []string{"-hide_banner", "-nostdin", "-y"}
		if !whole {
			start := info.Duration*float64(i+1)/float64(n+1) - secs/2
			args = append(args, "-ss", strconv.FormatFloat(math.Max(0, start), 'f', 3, 64), "-t", strconv.FormatFloat(secs, 'f', 3, 64))
		}
		args = append(args, "-i", src, "-map", fmt.Sprintf("0:v:%d", info.VideoIndex), "-c:v", "copy", "-an", "-sn", "-dn", "-f", "matroska", p)
		if err := runFFmpeg(ctx, o.FFmpeg, args, nil); err != nil {
			return nil, fmt.Errorf("taking a sample: %w", err)
		}
		st, err := os.Stat(p)
		if err != nil || st.Size() == 0 {
			return nil, errors.New("taking a sample: ffmpeg produced no output")
		}
		out = append(out, sample{path: p, size: st.Size()})
	}
	return out, nil
}

var (
	psnrRe = regexp.MustCompile(`PSNR y:([0-9.]+|inf)`)
)

// grainPSNR compares each sample with a denoised copy of itself and
// returns the mean luma PSNR. This is a heuristic: it was calibrated on
// generated noise, where clean video scores about 47 dB and grain-like
// noise 34–41 dB.
func grainPSNR(ctx context.Context, ffmpeg string, samples []sample) (float64, error) {
	var sum float64
	for _, s := range samples {
		var stderr strings.Builder
		args := []string{"-hide_banner", "-nostdin", "-i", s.path,
			"-lavfi", "[0:v]split[a][b];[b]hqdn3d=10:8:15:12[d];[a][d]psnr", "-f", "null", "-"}
		if err := runFFmpegCapture(ctx, ffmpeg, args, nil, &stderr); err != nil {
			return 0, fmt.Errorf("measuring film grain: %w", err)
		}
		m := psnrRe.FindAllStringSubmatch(stderr.String(), -1)
		if m == nil {
			return 0, errors.New("measuring film grain: ffmpeg reported no PSNR")
		}
		v := 99.0 // "inf": identical, no grain at all
		if last := m[len(m)-1][1]; last != "inf" {
			v, _ = strconv.ParseFloat(last, 64)
		}
		sum += v
	}
	return sum / float64(len(samples)), nil
}

// grainLevel maps the denoise PSNR to an SVT-AV1 film-grain level.
func grainLevel(psnr float64) int {
	switch {
	case psnr < grainHeavyPSNR:
		return 15
	case psnr < grainLightPSNR:
		return 10
	default:
		return 0
	}
}

type sampleResult struct {
	vmaf    float64 // mean over all sample frames
	low     float64 // 5th percentile of frame scores
	percent float64
}

type searcher struct {
	o        EncodeOptions
	info     *MediaInfo
	samples  []sample
	work     string
	grain    int
	emit     func(EncodeEvent)
	tried    map[int]sampleResult
	vmafRuns int
}

// search finds the highest CRF in lo..hi (smallest file) whose samples
// still reach the target VMAF, by bisection starting from start. It returns
// -1 when even lo falls short, with that result.
func (s *searcher) search(ctx context.Context, lo, hi, start int) (int, sampleResult, error) {
	low := lo
	best := -1
	mid := min(max(start, lo), hi)
	for lo <= hi {
		r, err := s.try(ctx, mid)
		if err != nil {
			return 0, r, err
		}
		if s.passes(r) {
			best, lo = mid, mid+1
		} else {
			hi = mid - 1
		}
		mid = (lo + hi) / 2
	}
	if best < 0 {
		return -1, s.tried[low], nil
	}
	return best, s.tried[best], nil
}

// try encodes every sample at crf and scores it against the sample.
func (s *searcher) try(ctx context.Context, crf int) (sampleResult, error) {
	if r, ok := s.tried[crf]; ok {
		return r, nil
	}
	var frames []float64
	var encBytes, srcBytes int64
	for i, smp := range s.samples {
		enc := filepath.Join(s.work, fmt.Sprintf("enc%d-crf%d.mkv", i, crf))
		args := []string{"-hide_banner", "-nostdin", "-y", "-i", smp.path, "-map", "0:v:0"}
		args = append(args, videoArgs(s.o, s.info, crf, s.grain)...)
		args = append(args, "-an", "-f", "matroska", enc)
		if err := runFFmpeg(ctx, s.o.FFmpeg, args, nil); err != nil {
			return sampleResult{}, fmt.Errorf("encoding a sample at CRF %d: %w", crf, err)
		}
		st, err := os.Stat(enc)
		if err != nil {
			return sampleResult{}, err
		}
		v, err := s.vmaf(ctx, enc, smp.path)
		if err != nil {
			return sampleResult{}, err
		}
		_ = os.Remove(enc)
		frames = append(frames, v...)
		encBytes += st.Size()
		srcBytes += smp.size
	}
	r := sampleResult{vmaf: mean(frames), low: percentile(frames, 5)}
	if srcBytes > 0 {
		r.percent = float64(encBytes) / float64(srcBytes) * 100
	}
	s.tried[crf] = r
	s.emit(EncodeEvent{Kind: EncodeSearchStep, CRF: crf, VMAF: r.vmaf, LowVMAF: r.low, Percent: r.percent})
	return r, nil
}

// passes reports whether a result meets the target: the mean score, and
// the worst 5% of frames within LowVMAFMargin of it.
func (s *searcher) passes(r sampleResult) bool {
	return r.vmaf >= s.o.TargetVMAF && r.low >= s.o.TargetVMAF-s.o.LowVMAFMargin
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
// VMAF would count it as damage). Sources wider than 2560 pixels use the
// 4K model; sources under 1080 lines are upscaled to 1080 for the 1080p
// model.
func (s *searcher) vmaf(ctx context.Context, encoded, ref string) ([]float64, error) {
	// A dropped or extra frame shifts every later comparison and wrecks the
	// score, so make sure the two line up first.
	ne, err1 := packetCount(ctx, s.o.FFprobe, encoded)
	nr, err2 := packetCount(ctx, s.o.FFprobe, ref)
	if err := errors.Join(err1, err2); err != nil {
		return nil, fmt.Errorf("counting sample frames: %w", err)
	}
	if ne != nr {
		return nil, fmt.Errorf("sample encode has %d frames but the source sample has %d, so VMAF can't compare them", ne, nr)
	}
	s.vmafRuns++
	logName := fmt.Sprintf("vmaf%d.json", s.vmafRuns)
	// The log path is relative to the work folder: a Windows drive letter
	// would break the filter syntax.
	opts := fmt.Sprintf("n_threads=%d:log_fmt=json:log_path=%s", runtime.NumCPU(), logName)
	if s.info.Width > 2560 {
		opts += ":model=version=vmaf_4k_v0.6.1"
	}
	// The 1080p model assumes a 1080p picture on a TV. Smaller sources are
	// watched upscaled, so score them that way: both sides are scaled to
	// 1080 lines (bicubic, like a typical player) before comparing.
	prep := "setpts=PTS-STARTPTS,format=yuv420p10le"
	if s.info.Height > 0 && s.info.Height < 1080 && s.info.Width <= 2560 {
		prep += ",scale=-2:1080:flags=bicubic"
	}
	filter := "[0:v]" + prep + "[dis];[1:v]" + prep + "[ref];[dis][ref]libvmaf=" + opts
	args := []string{"-hide_banner", "-nostdin"}
	if s.grain > 0 {
		args = append(args, "-export_side_data", "film_grain")
	}
	args = append(args, "-i", encoded, "-i", ref, "-lavfi", filter, "-f", "null", "-")
	if err := runFFmpegIn(ctx, s.work, s.o.FFmpeg, args, nil, nil); err != nil {
		return nil, fmt.Errorf("measuring VMAF: %w", err)
	}
	logPath := filepath.Join(s.work, logName)
	defer func() { _ = os.Remove(logPath) }()
	b, err := os.ReadFile(logPath)
	if err != nil {
		return nil, fmt.Errorf("measuring VMAF: no log written: %w", err)
	}
	var log struct {
		Frames []struct {
			Metrics struct {
				VMAF *float64 `json:"vmaf"`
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
		}
	}
	if len(scores) == 0 {
		return nil, errors.New("measuring VMAF: no frame scores")
	}
	return scores, nil
}

// packetCount counts the video packets (frames) of a file without
// decoding it.
func packetCount(ctx context.Context, ffprobe, path string) (int, error) {
	out, err := exec.CommandContext(ctx, ffprobe, "-v", "error", "-select_streams", "v:0", "-count_packets",
		"-show_entries", "stream=nb_read_packets", "-of", "csv=p=0", path).Output()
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
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("ffmpeg could not be started: %w", err)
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
	SourceBytes, OutputBytes                           int64 // encoded files only
}

// SummarizeEncode totals a plan.
func SummarizeEncode(p *EncodePlan) EncodeSummary {
	s := EncodeSummary{Total: len(p.Jobs)}
	for _, j := range p.Jobs {
		switch j.Status {
		case EncodeQueued:
			s.Queued++
		case EncodeDone:
			s.Encoded++
			s.SourceBytes += j.Source.Size
			s.OutputBytes += j.OutputSize
		case EncodeSkipped:
			s.Skipped++
		case EncodeFailed:
			s.Failed++
		case EncodeCancelled:
			s.Cancelled++
		}
	}
	return s
}
