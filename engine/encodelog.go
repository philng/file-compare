package engine

import (
	"fmt"
	"time"

	"github.com/philng/file-compare/internal/safety"
)

// EncodeLogName is the prefix of encode run logs, which sit beside the
// encode reports: filecompare-encode-<date>-<time>.jsonl.
const EncodeLogName = "filecompare-encode"

// OpenEncodeLog starts the log of an encode run in dir. It records every
// VMAF score the search measured, each decision (the CRF chosen, a skip and
// why), errors, and each encode as a step. version goes on the first line
// with the folders and settings.
func OpenEncodeLog(plan *EncodePlan, dir string, when time.Time, version string) (*safety.RunLog, error) {
	o := plan.Options
	return safety.OpenRunLog(dir, EncodeLogName, when, map[string]any{
		"version": version, "original": plan.OriginalRoot, "new": plan.NewRoot, "output": plan.OutputRoot,
		"mode": o.Mode(), "target_vmaf": o.TargetVMAF, "crf": o.CRF, "speed": o.Preset, "film_grain": o.FilmGrain,
		"threshold_percent": o.ThresholdPercent, "check_every": o.CheckEvery, "always_encode": o.AlwaysEncode, "batch": o.Batch,
	})
}

// CloseEncodeLog writes the run's totals and closes the log. runErr is the
// error RunEncode returned, if any.
func CloseEncodeLog(log *safety.RunLog, plan *EncodePlan, runErr error) error {
	s := SummarizeEncode(plan)
	msg := fmt.Sprintf("Finished: %d encoded, %d skipped (%d not worth encoding), %d failed, %d cancelled; %s -> %s",
		s.Encoded, s.Skipped, s.NotWorth, s.Failed, s.Cancelled, HumanSize(s.SourceBytes), HumanSize(s.OutputBytes))
	if runErr != nil {
		msg += "; stopped: " + runErr.Error()
	}
	return log.Close(msg, s)
}

// logEncodeEvent writes the events worth keeping to the run log.
func logEncodeEvent(log *safety.RunLog, e EncodeEvent) {
	if log == nil {
		return
	}
	switch e.Kind {
	case EncodePaused:
		log.Event("paused", e.Stage, "Paused after this file, as asked from the "+whoAsked(e.Note), nil)
		return
	case EncodeResumed:
		log.Event("resumed", "", "Carried on after a pause of "+shortDuration(e.Time), map[string]any{"paused_seconds": e.Time.Seconds()})
		return
	}
	if e.Job == nil {
		return
	}
	j := e.Job
	switch e.Kind {
	case EncodeSearchStep:
		result, _ := searchResult(e)
		log.Event("vmaf", j.Name(), fmt.Sprintf("CRF %d, speed %d: VMAF %.2f, worst 5%% %.2f, %.0f%% of the original's video, %.1f× the running time (%s)", e.CRF, e.SVTSpeed, e.VMAF, e.LowVMAF, e.Percent, e.Ratio, result),
			map[string]any{"crf": e.CRF, "speed": e.SVTSpeed, "vmaf": e.VMAF, "vmaf_worst_5_percent": e.LowVMAF, "percent": e.Percent,
				"predicted_bytes": e.Bytes, "encode_ratio": e.Ratio, "pass": e.MeanPass && e.LowPass})
	case EncodeSearchDone:
		result, _ := searchResult(e)
		log.Event("search", j.Name(), fmt.Sprintf("Picked CRF %d at speed %d (%s): %s", e.CRF, e.SVTSpeed, result, e.Stage),
			map[string]any{"crf": e.CRF, "speed": e.SVTSpeed, "vmaf": e.VMAF, "vmaf_worst_5_percent": e.LowVMAF,
				"predicted_bytes": e.Bytes, "encode_ratio": e.Ratio, "reason": e.Stage})
	case EncodeCheck:
		// progress only; the result is on the encode event
	case EncodeRecheck:
		log.Event("recheck", j.Name(), fmt.Sprintf("Close to the threshold: re-checking CRF %d with %.0f more samples", e.CRF, e.Percent), nil)
	case EncodeJobFinished:
		data := map[string]any{"crf": j.CRF, "crf_source": j.CRFFrom, "group": j.Group, "vmaf": j.VMAF,
			"vmaf_worst_5_percent": j.LowVMAF, "film_grain": j.FilmGrain, "original_bytes": j.Source.Size,
			"predicted_bytes": j.PredictedBytes, "extra_samples": j.ExtraSamples, "seconds": j.EncodeTime.Seconds()}
		switch j.Status {
		case EncodeDone:
			data["av1_bytes"] = j.OutputSize
			if j.CheckedEvery > 0 {
				data["check_vmaf"], data["check_vmaf_worst_5_percent"] = j.CheckVMAF, j.CheckLowVMAF
				data["check_every"], data["check_short"] = j.CheckedEvery, j.CheckShort
				if j.CheckV1Model != "" {
					data["check_vmaf_v1"], data["check_vmaf_v1_worst_5_percent"], data["check_v1_model"] = j.CheckV1VMAF, j.CheckV1LowVMAF, j.CheckV1Model
				}
			}
			msg := fmt.Sprintf("Encoded at CRF %d (%s): %s -> %s", j.CRF, j.CRFFrom, HumanSize(j.Source.Size), HumanSize(j.OutputSize))
			if c := CheckText(j); c != "" {
				msg += "; " + c
			}
			log.Event("encode", j.Name(), msg, data)
		case EncodeSkipped:
			data["reason"] = SkipReason(j)
			log.Event("skip", j.Name(), j.Note, data)
		case EncodeFailed:
			log.Event("error", j.Name(), j.Note, data)
		case EncodeCancelled:
			log.Event("cancel", j.Name(), j.Note, nil)
		}
	}
}

// whoAsked names where a pause was asked from.
func whoAsked(by string) string {
	if by == "" {
		return "pause file"
	}
	return by
}
