package engine

import (
	"fmt"
	"strings"
	"time"
)

// Column names a column of the search and estimate tables, for Styler.
type Column int

const (
	ColMark   Column = iota // "→" on a pick row
	ColCRF                  // CRF
	ColSpeed                // SVT-AV1 speed
	ColVMAF                 // mean VMAF
	ColLow                  // worst 5% of frames
	ColSize                 // predicted size of the whole file
	ColPct                  // that size as % of the original's
	ColTime                 // predicted encode time of the whole file
	ColRatio                // that time ÷ the running time
	ColFile                 // the file (estimate table)
	ColNote                 // why: the pick's reason, a skip, a time-budget note
	ColHeader               // a header row
	ColPass                 // a search row's result when the CRF passes
	ColFail                 // its result when it fails, and the score that fell short
)

// Styler colours a cell of a table, already padded to its width. pick is
// true on a pick row (→), skip on a file that would be skipped. A nil
// Styler leaves the text plain.
type Styler func(col Column, cell string, pick, skip bool) string

func (st Styler) apply(col Column, cell string, pick, skip bool) string {
	if st == nil || strings.TrimSpace(cell) == "" {
		return cell
	}
	return st(col, cell, pick, skip)
}

// statWidths are the widths of the stat columns, CRF to time/run: each
// fits its header and its widest value ("1023.99 MB", "12h05m"), so every
// column is set off by the same gap.
var statWidths = []int{3, 5, 6, 8, 10, 6, 6, 8}

// gap separates the columns of the tables.
const gap = "  "

var statNames = []string{"CRF", "speed", "VMAF", "worst 5%", "size", "size %", "time", "time/run"}

// statsHeader is the header of the stat columns, after the mark column.
func statsHeader(st Styler) string {
	cells := make([]string, len(statNames))
	for i, n := range statNames {
		cells[i] = fmt.Sprintf("%*s", statWidths[i], n)
	}
	return st.apply(ColHeader, "  "+strings.Join(cells, gap), false, false)
}

// stats are the stat cells of a row: CRF, speed, VMAF, worst 5%, size,
// size %, time, time/run; "–" where unknown.
type stats struct {
	crf, speed      int
	vmaf, low       float64
	bytes, original int64
	time            time.Duration
	ratio           float64
}

func (s stats) cells(st Styler, pick, skip bool) string {
	return s.cellsFailing(st, pick, skip, false, false)
}

// cellsFailing is cells, with the VMAF or worst 5% cell marked as falling
// short of the target.
func (s stats) cellsFailing(st Styler, pick, skip, meanFails, lowFails bool) string {
	size, pct := "–", "–"
	if s.bytes > 0 {
		size = HumanSize(s.bytes)
		if s.original > 0 {
			pct = fmt.Sprintf("%.0f%%", float64(s.bytes)/float64(s.original)*100)
		}
	}
	tm, ratio := "–", "–"
	if s.ratio > 0 {
		ratio = fmt.Sprintf("%.1f×", s.ratio)
		if s.time > 0 {
			tm = ShortDuration(s.time)
		}
	}
	vals := []string{fmt.Sprint(s.crf), fmt.Sprint(s.speed), fmt.Sprintf("%.2f", s.vmaf), fmt.Sprintf("%.2f", s.low), size, pct, tm, ratio}
	cols := []Column{ColCRF, ColSpeed, ColVMAF, ColLow, ColSize, ColPct, ColTime, ColRatio}
	if meanFails {
		cols[2] = ColFail
	}
	if lowFails {
		cols[3] = ColFail
	}
	out := make([]string, len(vals))
	for i, v := range vals {
		out[i] = st.apply(cols[i], fmt.Sprintf("%*s", statWidths[i], v), pick, skip)
	}
	return strings.Join(out, gap)
}

// SearchTableHeader heads the table of a file's search: one SearchRow per
// CRF tried, and one for the pick.
func SearchTableHeader() string { return StyledSearchHeader(nil) }

// StyledSearchHeader is SearchTableHeader, coloured by st.
func StyledSearchHeader(st Styler) string {
	return statsHeader(st) + gap + st.apply(ColHeader, "result", false, false)
}

// resultWidth is the width of the search table's result column.
const resultWidth = 10

// searchResult is a search row's result: "✓ pass" when the CRF reaches
// the target, else "✗ " and what fell short.
func searchResult(e EncodeEvent) (string, bool) {
	switch {
	case e.MeanPass && e.LowPass:
		return "✓ pass", true
	case !e.MeanPass && !e.LowPass:
		return "✗ both low", false
	case !e.MeanPass:
		return "✗ VMAF low", false
	default:
		return "✗ 5% low", false
	}
}

// SearchRow is one row of the search table for an EncodeSearchStep or
// EncodeSearchDone: size and time are predicted for the whole file, size
// % is of the original file's size.
func SearchRow(e EncodeEvent) string { return StyledSearchRow(e, nil) }

// StyledSearchRow is SearchRow, coloured by st.
func StyledSearchRow(e EncodeEvent, st Styler) string {
	pick := e.Kind == EncodeSearchDone
	mark := " "
	if pick {
		mark = st.apply(ColMark, "→", true, false)
		if e.CRF < 0 {
			return fmt.Sprintf("%s %*s%s%s", mark, statWidths[0], "–", gap, st.apply(ColNote, e.Stage, true, true))
		}
	}
	var original int64
	if e.Job != nil && e.Job.Source != nil {
		original = e.Job.Source.Size
	}
	result, pass := searchResult(e)
	resCol := ColPass
	if !pass {
		resCol = ColFail
	}
	row := mark + " " + stats{crf: e.CRF, speed: e.SVTSpeed, vmaf: e.VMAF, low: e.LowVMAF, bytes: e.Bytes, original: original,
		time: e.Time, ratio: e.Ratio}.cellsFailing(st, pick, false, !e.MeanPass, !e.LowPass) +
		gap + st.apply(resCol, result, pick, false)
	pad := strings.Repeat(" ", resultWidth-len([]rune(result))) + gap
	switch {
	case pick:
		row += pad + st.apply(ColNote, e.Stage, true, false)
	case e.Why != "":
		row += pad + st.apply(ColNote, e.Why, false, false)
	case e.AllFrames:
		row += pad + st.apply(ColNote, "all frames", false, false)
	}
	return row
}

// SearchNoteLine is a line of the search table for an EncodeSearchNote:
// a turn the search took between tries, such as a change of speed.
func SearchNoteLine(e EncodeEvent, st Styler) string {
	return "  " + st.apply(ColNote, "↳ "+e.Stage, false, strings.Contains(e.Stage, "budget"))
}

// EstimateTableHeader heads the table of the files an estimate tested.
func EstimateTableHeader(st Styler) string {
	return statsHeader(st) + gap + st.apply(ColHeader, "file", false, false)
}

// EstimateRow is a tested file's row: its pick's stats, the file, and a
// note (a time-budget note, or why it would be skipped).
func EstimateRow(j *EncodeJob, st Styler) string {
	name := j.Name()
	if j.Status != EncodeQueued {
		blank := strings.Repeat(" ", len([]rune(statsHeader(nil)))-2-statWidths[0])
		return fmt.Sprintf("  %*s%s%s%s%s", statWidths[0], "–", blank, gap, st.apply(ColFile, name, false, true), gap+st.apply(ColNote, j.Note, false, true))
	}
	s := stats{crf: j.CRF, speed: j.Speed, vmaf: j.VMAF, low: j.LowVMAF, bytes: j.PredictedBytes, original: j.Source.Size, ratio: j.TimeRatio}
	if j.Info != nil {
		s.time = time.Duration(j.TimeRatio * j.Info.Duration * float64(time.Second))
	}
	row := "  " + s.cells(st, false, false) + gap + st.apply(ColFile, name, false, false)
	if j.Settled != "" {
		row += gap + st.apply(ColNote, j.Settled, false, false)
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
