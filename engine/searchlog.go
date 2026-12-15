package engine

import (
	"bufio"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// SearchLogName is the prefix of the search logs written beside the
// encode reports: filecompare-search-<date>-<time>.log.
const SearchLogName = "filecompare-search"

// SearchLog is a plain-text log of every file's quality search, as the
// tables printed while it runs: each CRF tried, the pick and why, and the
// file's result. Encode runs and estimates write one.
type SearchLog struct {
	mu   sync.Mutex
	f    *os.File
	w    *bufio.Writer
	path string
	cur  *EncodeJob // the file whose table is being written
}

// OpenSearchLog starts a search log in dir. what says what ran, e.g.
// "Encode" or "Estimate", and goes on the first line with the settings.
func OpenSearchLog(dir, what string, when time.Time, o EncodeOptions) (*SearchLog, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	path := filepath.Join(dir, SearchLogName+"-"+when.Format("20060102-150405")+".log")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return nil, err
	}
	l := &SearchLog{f: f, w: bufio.NewWriter(f), path: path}
	fmt.Fprintf(l.w, "%s searches, %s\n%s\n", what, when.Format("2006-01-02 15:04:05"), o.Mode())
	return l, nil
}

// Path is where the log is written.
func (l *SearchLog) Path() string { return l.path }

// Event writes an encode or estimate event to the log; nil logs nothing.
func (l *SearchLog) Event(e EncodeEvent) {
	if l == nil || e.Job == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	switch e.Kind {
	case EncodeJobStarted:
		fmt.Fprintf(l.w, "\n[%d/%d] %s (%s)\n", e.Index, e.Total, e.Job.Name(), HumanSize(e.Job.Source.Size))
		if g := TestedFileLine(e); g != "" {
			fmt.Fprintf(l.w, "  %s\n", g)
		}
		l.cur = nil
	case EncodeSearchStep, EncodeSearchDone:
		if l.cur != e.Job {
			l.cur = e.Job
			fmt.Fprintf(l.w, "  %s\n", SearchTableHeader())
		}
		fmt.Fprintf(l.w, "  %s\n", SearchRow(e))
	case EncodeSearchNote:
		if l.cur != e.Job {
			l.cur = e.Job
			fmt.Fprintf(l.w, "  %s\n", SearchTableHeader())
		}
		fmt.Fprintf(l.w, "  %s\n", SearchNoteLine(e, nil))
	case EncodeRecheck:
		fmt.Fprintf(l.w, "    close to the threshold: re-checking CRF %d with %.0f more samples\n", e.CRF, e.Percent)
	case EncodeJobFinished:
		fmt.Fprintf(l.w, "    %s\n", SearchResultLine(e.Job))
	}
	_ = l.w.Flush()
}

// Close finishes the log.
func (l *SearchLog) Close() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if err := l.w.Flush(); err != nil {
		_ = l.f.Close()
		return err
	}
	return l.f.Close()
}

// SearchResultLine is a file's outcome after its search: what was chosen
// and what happened to it.
func SearchResultLine(j *EncodeJob) string {
	switch j.Status {
	case EncodeDone:
		line := fmt.Sprintf("Encoded: CRF %d (%s), speed %d, VMAF %.2f, %s -> %s (%.1f%% smaller)", j.CRF, j.CRFFrom, j.Speed, j.VMAF,
			HumanSize(j.Source.Size), HumanSize(j.OutputSize), 100-float64(j.OutputSize)/float64(max(j.Source.Size, 1))*100)
		if c := CheckText(j); c != "" {
			line += "; " + c
		}
		return line + settledSuffix(j)
	case EncodeQueued:
		if j.PredictedBytes > 0 {
			return fmt.Sprintf("Would encode: CRF %d (%s), speed %d, VMAF %.2f, about %s (%.0f%% of %s)", j.CRF, j.CRFFrom, j.Speed, j.VMAF,
				HumanSize(j.PredictedBytes), float64(j.PredictedBytes)/float64(max(j.Source.Size, 1))*100, HumanSize(j.Source.Size)) + settledSuffix(j)
		}
		return "Would encode" + settledSuffix(j)
	case EncodeSkipped:
		return "Skipped: " + j.Note + settledSuffix(j)
	case EncodeCancelled:
		return "Cancelled: " + j.Note
	default:
		return "Failed: " + j.Note
	}
}

// CheckText describes a finished file's quality check, e.g. "checked on
// every 5th frame: VMAF 93.41, worst 5% 89.20", or "" if it wasn't checked.
func CheckText(j *EncodeJob) string {
	if j.CheckedEvery <= 0 {
		return ""
	}
	t := fmt.Sprintf("checked on %s: VMAF %.2f, worst 5%% %.2f", CheckStage(j.CheckedEvery), j.CheckVMAF, j.CheckLowVMAF)
	if j.CheckShort {
		t += ", SHORT OF THE TARGET"
	}
	return t
}

func settledSuffix(j *EncodeJob) string {
	if j.Settled == "" {
		return ""
	}
	return "; " + j.Settled
}

// TestedFileLine describes the file an estimate tests for its batch
// group, from its EncodeJobStarted event: codec, picture size, frame
// rate, HDR and bitrate; "" for other events.
func TestedFileLine(e EncodeEvent) string {
	if !e.Tested || e.Job == nil || e.Job.Info == nil {
		return ""
	}
	in := e.Job.Info
	parts := []string{in.Codec, fmt.Sprintf("%d×%d", in.Width, in.Height)}
	if in.FrameRate > 0 {
		parts = append(parts, strconv.FormatFloat(math.Round(in.FrameRate*1000)/1000, 'f', -1, 64)+" fps")
	}
	if in.HDR() {
		parts = append(parts, "HDR")
	} else {
		parts = append(parts, "SDR")
	}
	if in.Duration > 0 && e.Job.Source != nil {
		parts = append(parts, fmt.Sprintf("%.1f Mb/s", float64(e.Job.Source.Size)*8/in.Duration/1e6))
	}
	if bpp := BitsPerPixel(e.Job.Source.Size, in); bpp > 0 {
		parts = append(parts, fmt.Sprintf("%.3f bits per pixel", bpp))
	}
	if in.Duration > 0 {
		parts = append(parts, ShortDuration(time.Duration(in.Duration*float64(time.Second))))
	}
	return "tested file: " + strings.Join(parts, ", ")
}
