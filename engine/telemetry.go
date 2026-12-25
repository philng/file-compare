package engine

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// TelemetryFile is the telemetry log kept in each New folder, beside the
// search cache: one JSON record per line, appended by every encode and
// estimate run and never rewritten, so it outlives cache resets. Nothing
// in it leaves the machine; the dashboard (WriteDashboard) is built from it.
const TelemetryFile = ".filecompare-telemetry.jsonl"

// TelemetryRecord is one line of the telemetry log. Kind says which of
// Run, File, Try and Estimate is set.
type TelemetryRecord struct {
	Kind string `json:"kind"` // "run", "file", "try" or "estimate"
	// RunID ties a run's file and estimate records to its run record.
	RunID    string             `json:"run_id"`
	RunKind  string             `json:"run_kind"` // "encode" or "estimate"
	When     time.Time          `json:"when"`
	Run      *RunTelemetry      `json:"run,omitempty"`
	File     *FileTelemetry     `json:"file,omitempty"`
	Try      *TryTelemetry      `json:"try,omitempty"`
	Estimate *EstimateTelemetry `json:"estimate,omitempty"`
	// Version is the filecompare release that wrote the record ("" for a
	// development build), on every record. Machine is the computer and
	// tools, on run and file records.
	Version string            `json:"version,omitempty"`
	Machine *MachineTelemetry `json:"machine,omitempty"`
}

// RunTelemetry is a finished (or stopped) encode or estimate run.
type RunTelemetry struct {
	Version    string    `json:"version,omitempty"`
	Mode       string    `json:"mode"`
	TargetVMAF float64   `json:"target_vmaf,omitempty"`
	CRF        int       `json:"crf,omitempty"`
	Speed      int       `json:"speed"`
	FilmGrain  int       `json:"film_grain"`
	Threshold  float64   `json:"threshold_percent"`
	Batch      bool      `json:"batch"`
	Started    time.Time `json:"started"`
	Seconds    float64   `json:"seconds"`
	// PausedSec is the time the run was paused between files (see
	// RequestPause), left out of Seconds.
	PausedSec float64 `json:"paused_seconds,omitempty"`
	// Outcome is "finished", "cancelled" or "stopped" (an error ended
	// it), and Reason says why it didn't finish.
	Outcome  string `json:"outcome"`
	Reason   string `json:"reason,omitempty"`
	Files    int    `json:"files"`
	Encoded  int    `json:"encoded"`
	Skipped  int    `json:"skipped"`
	NotWorth int    `json:"not_worth"`
	// SkippedBefore: files the plan skipped before the run (already
	// done, ambiguous names), not among Files. SkipReasons counts every
	// skipped file, those and the run's, by SkipReason.
	SkippedBefore int            `json:"skipped_before,omitempty"`
	SkipReasons   map[string]int `json:"skip_reasons,omitempty"`
	Failed        int            `json:"failed"`
	Cancelled     int            `json:"cancelled"`
	SourceBytes   int64          `json:"source_bytes"`
	OutputBytes   int64          `json:"output_bytes"`
}

// FileTelemetry is one file handled by a run: what it was, what the
// search predicted and what the encode produced, and where the time went.
type FileTelemetry struct {
	Rel         string  `json:"rel"`
	Group       string  `json:"group,omitempty"`
	Codec       string  `json:"codec,omitempty"`
	Width       int     `json:"width,omitempty"`
	Height      int     `json:"height,omitempty"`
	HDR         bool    `json:"hdr,omitempty"`
	DurationSec float64 `json:"duration_seconds,omitempty"`
	// What the original is like: its pixel format and bits per sample,
	// frame rate, overall bitrate and bits per pixel per frame (all
	// streams counted), and its picture (Traits, from the quality check).
	PixFmt       string         `json:"pix_fmt,omitempty"`
	BitDepth     int            `json:"bit_depth,omitempty"`
	FrameRate    float64        `json:"frame_rate,omitempty"`
	BitrateKbps  float64        `json:"bitrate_kbps,omitempty"`
	BitsPerPixel float64        `json:"bits_per_pixel,omitempty"`
	Traits       *ContentTraits `json:"traits,omitempty"`
	SourceBytes  int64          `json:"source_bytes"`
	Status       string         `json:"status"`
	NotWorth     bool           `json:"not_worth,omitempty"`
	NearMiss     bool           `json:"near_miss,omitempty"`
	// TargetVMAF is the file's own target when it isn't the run's (4K).
	TargetVMAF float64 `json:"target_vmaf,omitempty"`
	Note       string  `json:"note,omitempty"`

	CRF       int    `json:"crf"`
	CRFFrom   string `json:"crf_from,omitempty"`
	Speed     int    `json:"speed"`
	FilmGrain int    `json:"film_grain"`
	// Landed: the search picked CRF without encoding the samples there, so
	// the scores and predictions below follow from neighbouring CRFs.
	Landed bool `json:"landed,omitempty"`
	// Sampled scores and predictions, from the search.
	VMAF           float64 `json:"vmaf,omitempty"`
	LowVMAF        float64 `json:"low_vmaf,omitempty"`
	PredictedBytes int64   `json:"predicted_bytes,omitempty"`
	// PredictedEncodeSec is the full encode's time the samples predicted.
	PredictedEncodeSec float64 `json:"predicted_encode_seconds,omitempty"`
	// What the finished file scored on every CheckEvery-th frame.
	CheckVMAF    float64 `json:"check_vmaf,omitempty"`
	CheckLowVMAF float64 `json:"check_low_vmaf,omitempty"`
	CheckEvery   int     `json:"check_every,omitempty"`
	CheckShort   bool    `json:"check_short,omitempty"`
	// The same frames scored with a VMAF v1 model, for comparison only
	// (see EncodeJob.CheckV1VMAF).
	CheckV1VMAF    float64 `json:"check_vmaf_v1,omitempty"`
	CheckV1LowVMAF float64 `json:"check_low_vmaf_v1,omitempty"`
	CheckV1Model   string  `json:"check_v1_model,omitempty"`
	// CheckSpread is how the check's frame scores spread: the worst frames
	// and the worst stretches, and whether the samples covered them.
	CheckSpread *VMAFSpread `json:"check_spread,omitempty"`
	OutputBytes int64       `json:"output_bytes,omitempty"`

	// The search's starting point (see EncodeJob.StartCRF).
	StartCRF    int     `json:"start_crf,omitempty"`
	StartFrom   string  `json:"start_from,omitempty"`
	StartBytes  int64   `json:"start_bytes,omitempty"`
	StartVMAF   float64 `json:"start_vmaf,omitempty"`
	StartPassed bool    `json:"start_passed,omitempty"`

	TriesNew     int  `json:"tries_new,omitempty"`
	TriesReused  int  `json:"tries_reused,omitempty"`
	ExtraSamples int  `json:"extra_samples,omitempty"`
	Redos        int  `json:"redos,omitempty"`
	Remuxed      bool `json:"remuxed,omitempty"`

	// Where the time went (see EncodeJob.Stages). SearchSec covers
	// ExtractSec, SampleEncodeSec, SampleVMAFSec and RecheckSec, and the
	// search's own work between them.
	SearchSec       float64 `json:"search_seconds"`
	ProbeSec        float64 `json:"probe_seconds"`
	ExtractSec      float64 `json:"extract_seconds"`
	SampleEncodeSec float64 `json:"sample_encode_seconds"`
	SampleVMAFSec   float64 `json:"sample_vmaf_seconds"`
	RecheckSec      float64 `json:"recheck_seconds"`
	EncodeSec       float64 `json:"encode_seconds"`
	VerifySec       float64 `json:"verify_seconds"`
	CheckSec        float64 `json:"check_seconds"`
	TotalSec        float64 `json:"total_seconds"`
	// What redos cost, inside the times above: their searches (in
	// search_seconds) and the full encodes, checks and verifying of the
	// attempts they threw away. Set on every file a redo was tried on;
	// records from before these fields have none (see RedoKnown).
	RedoSearchSec float64 `json:"redo_search_seconds,omitempty"`
	RedoEncodeSec float64 `json:"redo_encode_seconds,omitempty"`
	RedoCheckSec  float64 `json:"redo_check_seconds,omitempty"`
	RedoVerifySec float64 `json:"redo_verify_seconds,omitempty"`
	// RedoSampleEncodeSec is the part of redo_search_seconds spent
	// encoding samples. Set (even to 0) on every file with redo search
	// time; nil on records from before it was kept apart.
	RedoSampleEncodeSec *float64 `json:"redo_sample_encode_seconds,omitempty"`
}

// RedoSec is all the time f's redos cost.
func (f *FileTelemetry) RedoSec() float64 {
	return f.RedoSearchSec + f.RedoEncodeSec + f.RedoCheckSec + f.RedoVerifySec
}

// RedoKnown says whether f's redo time is recorded: a file with no redo
// has none to record; one with redos from before the redo fields doesn't.
func (f *FileTelemetry) RedoKnown() bool {
	return f.RedoSec() > 0 || (f.Redos == 0 && !strings.Contains(f.Note, "Redo 1:"))
}

// TryTelemetry is one CRF a search tried: the raw search steps behind
// a file's pick.
type TryTelemetry struct {
	Rel       string  `json:"rel"`
	CRF       int     `json:"crf"`
	Speed     int     `json:"speed"`
	VMAF      float64 `json:"vmaf"`
	LowVMAF   float64 `json:"low_vmaf"`
	Pass      bool    `json:"pass"`
	AllFrames bool    `json:"all_frames,omitempty"`
	// Percent is the samples' AV1 video size as a percentage of the
	// original's; PredictedBytes the whole file it predicts.
	Percent            float64 `json:"percent"`
	PredictedBytes     int64   `json:"predicted_bytes,omitempty"`
	PredictedEncodeSec float64 `json:"predicted_encode_seconds,omitempty"`
	// Reused: taken from a measurement saved by an earlier search.
	Reused bool   `json:"reused,omitempty"`
	Why    string `json:"why,omitempty"`
	// Samples are each sample's own scores and sizes.
	Samples []SampleScore `json:"samples,omitempty"`
}

// EstimateTelemetry is an estimate's prediction for the folder, file by
// file, so later encodes can be scored against it.
type EstimateTelemetry struct {
	Mode        string           `json:"mode"`
	Groups      int              `json:"groups"`
	Files       int              `json:"files"`
	SourceBytes int64            `json:"source_bytes"`
	Bytes       int64            `json:"bytes"`
	TimeSec     float64          `json:"time_seconds"`
	SkipFiles   int              `json:"skip_files"`
	SkipBytes   int64            `json:"skip_bytes"`
	Predictions []FilePrediction `json:"predictions"`
}

// FilePrediction is what an estimate predicted for one file it would
// encode. Seconds is the full encode's time (0: not predicted).
type FilePrediction struct {
	Rel         string  `json:"rel"`
	Group       string  `json:"group,omitempty"`
	SourceBytes int64   `json:"source_bytes"`
	Bytes       int64   `json:"bytes"`
	Seconds     float64 `json:"seconds,omitempty"`
	// Tested marks the file the estimate searched for its group.
	Tested bool `json:"tested,omitempty"`
}

// telemetryLog appends one run's records to a New folder's telemetry log.
// It never fails a run: a log that can't be written is skipped.
type telemetryLog struct {
	mu      sync.Mutex
	path    string
	runID   string
	runKind string
	started time.Time
	version string
	machine *MachineTelemetry
	// pause is the run's pausing, whose time is left out of the run's.
	pause *pauseGate
}

// openTelemetry starts a run's telemetry; version is the release, and
// ffmpeg the program whose versions are recorded.
func openTelemetry(ctx context.Context, newRoot, runKind, version, ffmpeg string, started time.Time) *telemetryLog {
	if newRoot == "" {
		return nil
	}
	return &telemetryLog{path: filepath.Join(newRoot, TelemetryFile),
		runID: runKind + "-" + started.Format("20060102-150405.000"), runKind: runKind, started: started,
		version: version, machine: machineInfo(ctx, ffmpeg)}
}

func (t *telemetryLog) write(r TelemetryRecord) {
	if t == nil {
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	r.RunID, r.RunKind, r.Version = t.runID, t.runKind, t.version
	if r.Kind == "run" || r.Kind == "file" {
		r.Machine = t.machine
	}
	if r.When.IsZero() {
		r.When = time.Now()
	}
	data, err := json.Marshal(r)
	if err != nil {
		return
	}
	if err := os.MkdirAll(filepath.Dir(t.path), 0o755); err != nil {
		return
	}
	f, err := os.OpenFile(t.path, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return
	}
	_, _ = f.Write(append(data, '\n'))
	_ = f.Close()
}

// event records the events worth keeping: each CRF tried, and each file
// once it is handled.
func (t *telemetryLog) event(e EncodeEvent) {
	if t == nil || e.Job == nil || e.Job.Source == nil {
		return
	}
	switch e.Kind {
	case EncodeSearchStep:
		t.write(TelemetryRecord{Kind: "try", Try: &TryTelemetry{Rel: e.Job.Source.Rel, CRF: e.CRF, Speed: e.SVTSpeed, VMAF: e.VMAF,
			LowVMAF: e.LowVMAF, Pass: e.MeanPass && e.LowPass, AllFrames: e.AllFrames, Percent: e.Percent, PredictedBytes: e.Bytes,
			PredictedEncodeSec: e.Time.Seconds(), Reused: strings.Contains(e.Why, "measured earlier") && e.Samples == nil, Why: e.Why, Samples: e.Samples}})
	case EncodeJobFinished:
		t.file(e.Job)
	}
}

// file records a job once it is handled.
func (t *telemetryLog) file(j *EncodeJob) {
	if t == nil || j == nil || j.Source == nil {
		return
	}
	t.write(TelemetryRecord{Kind: "file", File: fileTelemetry(j)})
}

func fileTelemetry(j *EncodeJob) *FileTelemetry {
	f := &FileTelemetry{Rel: j.Source.Rel, Group: j.Group, SourceBytes: j.Source.Size, Status: string(j.Status), NotWorth: j.NotWorth, NearMiss: j.NearMiss, TargetVMAF: j.TargetVMAF,
		Note: j.Note, CRF: j.CRF, CRFFrom: j.CRFFrom, Speed: j.Speed, FilmGrain: j.FilmGrain, VMAF: j.VMAF, LowVMAF: j.LowVMAF,
		PredictedBytes: j.PredictedBytes, CheckVMAF: j.CheckVMAF, CheckLowVMAF: j.CheckLowVMAF, CheckEvery: j.CheckedEvery,
		CheckV1VMAF: j.CheckV1VMAF, CheckV1LowVMAF: j.CheckV1LowVMAF, CheckV1Model: j.CheckV1Model,
		CheckShort: j.CheckShort, StartCRF: j.StartCRF, StartFrom: j.StartFrom, StartBytes: j.StartBytes, StartVMAF: j.StartVMAF,
		StartPassed: j.StartPassed, TriesNew: j.NewTries, TriesReused: j.ReusedTries, ExtraSamples: j.ExtraSamples, Redos: j.Redos,
		Remuxed: j.Remuxed, Landed: j.Landed, SearchSec: j.SearchTime.Seconds(), SampleEncodeSec: j.SampleEncodeTime.Seconds(),
		ProbeSec: j.Stages.Probe.Seconds(), ExtractSec: j.Stages.Extract.Seconds(), SampleVMAFSec: j.Stages.SampleVMAF.Seconds(),
		RecheckSec: j.Stages.Recheck.Seconds(), VerifySec: j.Stages.Verify.Seconds(),
		Traits: j.Traits, CheckSpread: j.Spread,
		EncodeSec: j.FullEncodeTime.Seconds(), CheckSec: j.CheckTime.Seconds(), TotalSec: j.EncodeTime.Seconds(),
		RedoSearchSec: j.RedoSearchTime.Seconds(), RedoEncodeSec: j.RedoEncodeTime.Seconds(), RedoCheckSec: j.RedoCheckTime.Seconds(),
		RedoVerifySec: j.RedoVerifyTime.Seconds()}
	if j.RedoSearchTime > 0 {
		sec := j.RedoSampleEncodeTime.Seconds()
		f.RedoSampleEncodeSec = &sec
	}
	if j.Status == EncodeDone {
		f.OutputBytes = j.OutputSize
	}
	if in := j.Info; in != nil {
		f.Codec, f.Width, f.Height, f.HDR, f.DurationSec = in.Codec, in.Width, in.Height, in.HDR(), in.Duration
		f.PixFmt, f.BitDepth, f.FrameRate = in.PixFmt, bitDepth(in.PixFmt), in.FrameRate
		if in.Duration > 0 {
			f.BitrateKbps = round2(float64(j.Source.Size) * 8 / in.Duration / 1000)
			if px := float64(in.Width*in.Height) * in.FrameRate; px > 0 {
				f.BitsPerPixel = math.Round(float64(j.Source.Size)*8/in.Duration/px*1e6) / 1e6
			}
		}
		if j.TimeRatio > 0 {
			f.PredictedEncodeSec = j.TimeRatio * in.Duration
		}
	}
	if len(f.Note) > 500 {
		f.Note = f.Note[:500] + "…"
	}
	return f
}

// run records the end of the run over jobs.
// all is every job of the plan, for the files skipped before the run.
func (t *telemetryLog) run(o EncodeOptions, version string, jobs, all []*EncodeJob, ctx context.Context, runErr error) {
	if t == nil {
		return
	}
	r := &RunTelemetry{Version: version, Mode: o.Mode(), TargetVMAF: o.TargetVMAF, Speed: o.Preset, FilmGrain: o.FilmGrain,
		Threshold: o.ThresholdPercent, Batch: o.Batch, Started: t.started, Seconds: time.Since(t.started).Seconds(), Outcome: "finished"}
	if p := t.pause.total(); p > 0 {
		r.PausedSec = p.Seconds()
		r.Seconds -= r.PausedSec
	}
	if o.TargetVMAF == 0 {
		r.CRF = o.CRF
	}
	switch {
	case runErr == nil:
	case ctx.Err() != nil:
		r.Outcome, r.Reason = "cancelled", strings.TrimSuffix(strings.TrimPrefix(causeText(ctx), " ("), ")")
	default:
		r.Outcome, r.Reason = "stopped", runErr.Error()
	}
	for _, j := range jobs {
		r.Files++
		switch j.Status {
		case EncodeDone:
			r.Encoded++
			r.SourceBytes += j.Source.Size
			r.OutputBytes += j.OutputSize
		case EncodeSkipped:
			r.Skipped++
			if j.NotWorth {
				r.NotWorth++
			}
		case EncodeFailed:
			r.Failed++
		case EncodeCancelled:
			r.Cancelled++
		}
	}
	var skipped []*EncodeJob
	for _, j := range all {
		if j.Status == EncodeSkipped {
			skipped = append(skipped, j)
		}
	}
	r.SkippedBefore = max(0, len(skipped)-r.Skipped)
	if len(skipped) > 0 {
		r.SkipReasons = SkipCounts(skipped)
	}
	t.write(TelemetryRecord{Kind: "run", Run: r})
}

// ReadTelemetry reads a New folder's telemetry log, oldest first. A
// missing log is empty; damaged lines (a crash mid-write) are skipped.
func ReadTelemetry(newRoot string) ([]TelemetryRecord, error) {
	f, err := os.Open(filepath.Join(newRoot, TelemetryFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	var out []TelemetryRecord
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 0, 64*1024), 16*1024*1024)
	for sc.Scan() {
		var r TelemetryRecord
		if json.Unmarshal(sc.Bytes(), &r) != nil {
			continue
		}
		switch {
		case r.Kind == "run" && r.Run != nil, r.Kind == "file" && r.File != nil, r.Kind == "estimate" && r.Estimate != nil,
			r.Kind == "try" && r.Try != nil:
			out = append(out, r)
		}
	}
	return out, sc.Err()
}
