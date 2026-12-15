package engine

import (
	"fmt"
	"time"
)

// SearchTableHeader heads the table of a file's search: one SearchRow per
// CRF tried, and one for the pick.
func SearchTableHeader() string {
	return fmt.Sprintf("  %4s %5s %6s %8s %11s %6s %8s %8s", "CRF", "speed", "VMAF", "worst 5%", "size", "size %", "time", "time/run")
}

// SearchRow is one row of the search table for an EncodeSearchStep or
// EncodeSearchDone: size and time are predicted for the whole file, size
// % is of the original file's size.
func SearchRow(e EncodeEvent) string {
	mark := " "
	if e.Kind == EncodeSearchDone {
		mark = "→"
		if e.CRF < 0 {
			return fmt.Sprintf("%s %4s  %s", mark, "–", e.Stage)
		}
	}
	size, pct := "–", "–"
	if e.Bytes > 0 {
		size = HumanSize(e.Bytes)
		if e.Job != nil && e.Job.Source.Size > 0 {
			pct = fmt.Sprintf("%.0f%%", float64(e.Bytes)/float64(e.Job.Source.Size)*100)
		}
	}
	tm, ratio := "–", "–"
	if e.Ratio > 0 {
		ratio = fmt.Sprintf("%.1f×", e.Ratio)
		if e.Time > 0 {
			tm = ShortDuration(e.Time)
		}
	}
	row := fmt.Sprintf("%s %4d %5d %6.2f %8.2f %11s %6s %8s %8s", mark, e.CRF, e.SVTSpeed, e.VMAF, e.LowVMAF, size, pct, tm, ratio)
	switch {
	case e.Kind == EncodeSearchDone:
		row += "  " + e.Stage
	case e.AllFrames:
		row += "  all frames"
	}
	return row
}

// ShortDuration is a compact duration, e.g. "45s", "12m02s" or "1h05m".
func ShortDuration(d time.Duration) string {
	d = d.Round(time.Second)
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d/time.Second))
	case d < time.Hour:
		return fmt.Sprintf("%dm%02ds", int(d/time.Minute), int(d%time.Minute/time.Second))
	default:
		return fmt.Sprintf("%dh%02dm", int(d/time.Hour), int(d%time.Hour/time.Minute))
	}
}
