package engine

import (
	"encoding/csv"
	"fmt"
	"html"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

// EncodeCSVColumns is the header of the encode report's CSV.
var EncodeCSVColumns = []string{
	"file", "status", "crf", "crf_source", "batch_group", "vmaf", "vmaf_worst_5_percent", "check_vmaf", "check_vmaf_worst_5_percent", "check_every", "check_short", "film_grain", "speed",
	"original_bytes", "av1_bytes", "predicted_av1_bytes", "saved_percent", "extra_samples", "encode_seconds", "output_path", "note",
	"check_vmaf_v1", "check_vmaf_v1_worst_5_percent",
}

func savedPercent(j *EncodeJob) (float64, bool) {
	if j.Status != EncodeDone || j.Source.Size <= 0 {
		return 0, false
	}
	return 100 - float64(j.OutputSize)/float64(j.Source.Size)*100, true
}

// encodeCells are a job's values, shared by the CSV and the HTML.
type encodeCells struct {
	crf, vmaf, low, checkVMAF, checkLow, checkEvery, checkShort, grain, speed, out, predicted, saved, secs, note, checkV1, checkV1Low string
}

func cellsOf(j *EncodeJob) encodeCells {
	var c encodeCells
	if j.CRF > 0 && j.Status != EncodeQueued && j.Info != nil {
		c.crf = strconv.Itoa(j.CRF)
		c.grain = GrainLabel(j.FilmGrain)
		c.speed = strconv.Itoa(j.Speed)
	}
	c.note = j.Note
	if j.Settled != "" {
		c.note = strings.TrimPrefix(c.note+"; "+j.Settled, "; ")
	}
	if j.VMAF > 0 {
		c.vmaf = strconv.FormatFloat(j.VMAF, 'f', 2, 64)
	}
	if j.LowVMAF > 0 {
		c.low = strconv.FormatFloat(j.LowVMAF, 'f', 2, 64)
	}
	if j.CheckedEvery > 0 {
		c.checkVMAF = strconv.FormatFloat(j.CheckVMAF, 'f', 2, 64)
		c.checkLow = strconv.FormatFloat(j.CheckLowVMAF, 'f', 2, 64)
		c.checkEvery = strconv.Itoa(j.CheckedEvery)
		c.checkShort = strconv.FormatBool(j.CheckShort)
	}
	if j.CheckV1Model != "" {
		c.checkV1 = strconv.FormatFloat(j.CheckV1VMAF, 'f', 2, 64)
		c.checkV1Low = strconv.FormatFloat(j.CheckV1LowVMAF, 'f', 2, 64)
	}
	if j.Status == EncodeDone {
		c.out = strconv.FormatInt(j.OutputSize, 10)
	}
	if j.PredictedBytes > 0 {
		c.predicted = strconv.FormatInt(j.PredictedBytes, 10)
	}
	if p, ok := savedPercent(j); ok {
		c.saved = strconv.FormatFloat(p, 'f', 1, 64)
	}
	if j.EncodeTime > 0 {
		c.secs = strconv.FormatFloat(j.EncodeTime.Seconds(), 'f', 0, 64)
	}
	return c
}

// encodeStatus is the status column: a not-worth skip is told apart.
func encodeStatus(j *EncodeJob) string {
	if j.NotWorth {
		return "not_worth_encoding"
	}
	return string(j.Status)
}

// WriteEncodeCSV writes one row per file in Original.
func WriteEncodeCSV(p *EncodePlan, path string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	w := csv.NewWriter(f)
	_ = w.Write(EncodeCSVColumns)
	for _, j := range p.Jobs {
		c := cellsOf(j)
		out := ""
		if j.Status == EncodeDone {
			out = j.Dest
		}
		extra := ""
		if j.ExtraSamples > 0 {
			extra = strconv.Itoa(j.ExtraSamples)
		}
		_ = w.Write([]string{j.Name(), encodeStatus(j), c.crf, j.CRFFrom, j.Group, c.vmaf, c.low, c.checkVMAF, c.checkLow, c.checkEvery, c.checkShort, c.grain, c.speed,
			strconv.FormatInt(j.Source.Size, 10), c.out, c.predicted, c.saved, extra, c.secs, out, c.note, c.checkV1, c.checkV1Low})
	}
	for _, wr := range p.Warnings {
		_ = w.Write([]string{wr.Rel, "warning", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "", "", wr.Folder + ": " + wr.Message, "", ""})
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return err
	}
	return f.Close()
}

// shortDuration formats a duration for the report, e.g. "1h 05m" or "42s".
func shortDuration(d time.Duration) string {
	switch {
	case d <= 0:
		return ""
	case d < time.Minute:
		return fmt.Sprintf("%ds", int(d.Round(time.Second).Seconds()))
	case d < time.Hour:
		return fmt.Sprintf("%dm %02ds", int(d.Minutes()), int(d.Seconds())%60)
	}
	return fmt.Sprintf("%dh %02dm", int(d.Hours()), int(d.Minutes())%60)
}

var encodeStatusClass = map[EncodeStatus]string{
	EncodeDone: "ok", EncodeSkipped: "dim", EncodeFailed: "bad", EncodeCancelled: "warn", EncodeQueued: "info",
}

func encodeSection(b *strings.Builder, title, intro string, rows []*EncodeJob, empty string) {
	esc := html.EscapeString
	if len(rows) == 0 {
		if empty != "" {
			fmt.Fprintf(b, "<h2>%s</h2><p>%s</p>\n", esc(title), esc(empty))
		}
		return
	}
	fmt.Fprintf(b, "<h2>%s (%d)</h2>", esc(title), len(rows))
	if intro != "" {
		fmt.Fprintf(b, "<p>%s</p>", esc(intro))
	}
	b.WriteString("<table><tr><th>File</th><th>Status</th><th>CRF</th><th>VMAF</th><th>Worst 5%</th><th>Checked</th><th>Film grain</th><th>Speed</th>" +
		"<th>Original</th><th>AV1</th><th>Saved %</th><th>Time</th><th>Batch group</th><th>Note</th></tr>\n")
	for _, j := range rows {
		c := cellsOf(j)
		crf := c.crf
		if crf != "" && j.CRFFrom != "" && j.CRFFrom != FromFixed {
			crf += " <span class='dim'>(" + esc(j.CRFFrom) + ")</span>"
		}
		av1 := ""
		switch {
		case j.Status == EncodeDone:
			av1 = HumanSize(j.OutputSize)
		case j.PredictedBytes > 0:
			av1 = "<span class='dim'>~" + HumanSize(j.PredictedBytes) + " predicted</span>"
		}
		saved := c.saved
		if saved != "" {
			saved += "%"
		}
		status := strings.ReplaceAll(encodeStatus(j), "_", " ")
		checked := ""
		if c.checkVMAF != "" {
			class := "ok"
			if j.CheckShort {
				class = "bad"
			}
			checked = fmt.Sprintf("<span class='%s'>%s / %s</span> <span class='dim'>(every %s)</span>", class, c.checkVMAF, c.checkLow, c.checkEvery)
		}
		fmt.Fprintf(b, "<tr><td>%s</td><td class='%s'>%s</td><td class='n'>%s</td><td class='n'>%s</td><td class='n'>%s</td><td class='n'>%s</td><td>%s</td><td class='n'>%s</td>"+
			"<td class='n'>%s</td><td class='n'>%s</td><td class='n'>%s</td><td class='n'>%s</td><td class='dim'>%s</td><td>%s</td></tr>\n",
			esc(j.Name()), encodeStatusClass[j.Status], esc(status), crf, c.vmaf, c.low, checked, esc(c.grain), c.speed,
			HumanSize(j.Source.Size), av1, saved, shortDuration(j.EncodeTime), esc(j.Group), esc(c.note))
	}
	b.WriteString("</table>\n")
}

// RenderEncodeHTML returns a self-contained HTML report of an encode run,
// in the same style as the comparison report.
func RenderEncodeHTML(p *EncodePlan, when time.Time) string {
	s := SummarizeEncode(p)
	o := p.Options
	esc := html.EscapeString
	var b strings.Builder
	b.WriteString(HTMLHead("filecompare encode report"))
	b.WriteString("<style>td.n{white-space:nowrap}</style>\n")
	b.WriteString("<h1>filecompare encode report</h1>\n")
	rule := fmt.Sprintf("skip files predicted to lose the comparison (threshold %g%%)", o.ThresholdPercent)
	if o.AlwaysEncode || o.TargetVMAF == 0 {
		rule = "encode every file"
	}
	fmt.Fprintf(&b, "<div class=\"meta\">%s · Original: %s · New: %s · %s · %s</div>\n",
		when.Format("2006-01-02 15:04:05"), esc(p.OriginalRoot), esc(p.NewRoot), esc(o.Mode()), esc(rule))
	if s.Cancelled > 0 {
		b.WriteString("<div class=\"banner\"><b>Stopped early:</b> run the same encode again to continue where it left off.</div>\n")
	}
	saved := s.SourceBytes - s.OutputBytes
	savedPct := 0.0
	if s.SourceBytes > 0 {
		savedPct = float64(saved) / float64(s.SourceBytes) * 100
	}
	cards := [][2]string{
		{"Files in Original", strconv.Itoa(s.Total)},
		{"Encoded", strconv.Itoa(s.Encoded)},
		{"Not worth encoding", strconv.Itoa(s.NotWorth)},
		{"Skipped otherwise", strconv.Itoa(s.Skipped - s.NotWorth)},
		{"Failed", strconv.Itoa(s.Failed)},
		{"Redone after the quality check", strconv.Itoa(s.Redone)},
		{"Short in the quality check", strconv.Itoa(s.CheckShort)},
		{"Cancelled", strconv.Itoa(s.Cancelled)},
		{"Originals encoded", HumanSize(s.SourceBytes)},
		{"AV1 size", HumanSize(s.OutputBytes)},
		{"Space saved", fmt.Sprintf("%s (%.1f%%)", HumanSize(saved), savedPct)},
		{"Time", shortDuration(s.Time)},
	}
	b.WriteString("<div class=\"cards\">")
	for _, c := range cards {
		fmt.Fprintf(&b, "<div class='card'><div class='v'>%s</div><div class='l'>%s</div></div>", esc(c[1]), esc(c[0]))
	}
	b.WriteString("</div>\n")

	var problems, short, notWorth, done, earlier, skipped []*EncodeJob
	for _, j := range p.Jobs {
		switch {
		case j.Status == EncodeFailed || j.Status == EncodeCancelled:
			problems = append(problems, j)
		case j.Status == EncodeDone && j.CheckShort:
			short = append(short, j)
		case j.NotWorth:
			notWorth = append(notWorth, j)
		case j.Status == EncodeDone:
			done = append(done, j)
		case j.Status == EncodeSkipped && strings.HasPrefix(j.Note, "Already done"):
			earlier = append(earlier, j)
		case j.Status == EncodeSkipped:
			skipped = append(skipped, j)
		}
	}
	encodeSection(&b, "Errors", "", problems, "No errors.")
	if len(p.Warnings) > 0 {
		fmt.Fprintf(&b, "<h2>Skipped while scanning (%d)</h2><p>These were not considered. Check them by hand.</p>"+
			"<table><tr><th>Folder</th><th>Path</th><th>Why</th></tr>\n", len(p.Warnings))
		for _, w := range p.Warnings {
			fmt.Fprintf(&b, "<tr><td>%s</td><td>%s</td><td class='bad'>%s</td></tr>\n", esc(w.Folder), esc(w.Path), esc(w.Message))
		}
		b.WriteString("</table>\n")
	}
	encodeSection(&b, "Short in the quality check",
		"These were encoded and kept, but scoring the whole file (Checked: mean VMAF / worst 5% of frames) came in under the target that the samples reached. Compare them by eye, or encode them again at a lower CRF.",
		short, "")
	encodeSection(&b, "Not worth encoding",
		"The sample encodes predicted an AV1 file too close to the original's size to win the comparison, so these were not encoded. Close calls were re-checked with extra samples first.",
		notWorth, "")
	encodeSection(&b, "Skipped", "", skipped, "")
	encodeSection(&b, "Encoded", "", done, "Nothing was encoded.")
	encodeSection(&b, "Already done by an earlier run", "", earlier, "")
	b.WriteString("</body></html>\n")
	return b.String()
}

// WriteEncodeReports writes filecompare-encode-<date>-<time>.html and .csv
// into dir and returns their paths.
func WriteEncodeReports(p *EncodePlan, dir string, when time.Time) (htmlPath, csvPath string, err error) {
	if err = os.MkdirAll(dir, 0o755); err != nil {
		return "", "", err
	}
	base := filepath.Join(dir, "filecompare-encode-"+when.Format("20060102-150405"))
	htmlPath, csvPath = base+".html", base+".csv"
	if err = WriteEncodeCSV(p, csvPath); err != nil {
		return "", "", err
	}
	if err = os.WriteFile(htmlPath, []byte(RenderEncodeHTML(p, when)), 0o644); err != nil {
		return "", "", err
	}
	return htmlPath, csvPath, nil
}
