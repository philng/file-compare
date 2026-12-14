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

// HumanSize formats a byte count, e.g. "1.25 GB".
func HumanSize(n int64) string {
	sign := ""
	if n < 0 {
		sign, n = "-", -n
	}
	if n < 1024 {
		return fmt.Sprintf("%s%d B", sign, n)
	}
	v := float64(n)
	for _, unit := range []string{"KB", "MB", "GB", "TB"} {
		v /= 1024
		if v < 1024 || unit == "TB" {
			return fmt.Sprintf("%s%.2f %s", sign, v, unit)
		}
	}
	return ""
}

func compression(d *Decision) string {
	if p, ok := d.CompressionPercent(); ok {
		return strconv.FormatFloat(p, 'f', 1, 64)
	}
	return ""
}

func pct(d *Decision) string {
	if p, ok := d.SavedPercent(); ok {
		return strconv.FormatFloat(p, 'f', 1, 64)
	}
	return ""
}

func sizeOf(e *FileEntry) (raw, human string) {
	if e == nil {
		return "", ""
	}
	return strconv.FormatInt(e.Size, 10), HumanSize(e.Size)
}

// CSVColumns is the CSV header.
var CSVColumns = []string{
	"file", "status", "original_path", "original_bytes", "new_path", "new_bytes", "compression_percent",
	"kept", "kept_bytes", "saved_bytes", "saved_percent", "output_path", "outcome", "note",
}

// WriteCSV writes one row per decision.
func WriteCSV(p *Plan, path string) error {
	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }() // closed again below to report errors
	w := csv.NewWriter(f)
	_ = w.Write(CSVColumns)
	for _, d := range p.Decisions {
		origPath, newPath := "", ""
		if d.Original != nil {
			origPath = d.Original.Path
		}
		if d.New != nil {
			newPath = d.New.Path
		}
		origBytes, _ := sizeOf(d.Original)
		newBytes, _ := sizeOf(d.New)
		keptBytes, _ := sizeOf(d.Winner)
		kept := ""
		if d.Winner != nil {
			kept = "new"
			if d.KeptOriginal() {
				kept = "original"
			}
		}
		saved := ""
		if s, ok := d.SavedBytes(); ok {
			saved = strconv.FormatInt(s, 10)
		}
		_ = w.Write([]string{d.Name(), string(d.Status), origPath, origBytes, newPath, newBytes, compression(d),
			kept, keptBytes, saved, pct(d), d.Dest, string(d.Outcome), d.Note})
	}
	for _, wr := range p.Warnings {
		_ = w.Write([]string{wr.Rel, "warning", "", "", "", "", "", "", "", "", "", "", "", wr.Folder + ": " + wr.Message})
	}
	w.Flush()
	if err := w.Error(); err != nil {
		return err
	}
	return f.Close()
}

const reportCSS = `
body{font-family:system-ui,-apple-system,Segoe UI,Roboto,sans-serif;margin:2rem;color:#1f2328;background:#fff}
h1{margin-bottom:.2rem}.meta{color:#59636e;margin-bottom:1.5rem}
.banner{background:#fff8c5;border:1px solid #d4a72c;padding:.6rem 1rem;border-radius:6px;margin-bottom:1rem}
.cards{display:flex;flex-wrap:wrap;gap:.75rem;margin-bottom:1.5rem}
.card{border:1px solid #d1d9e0;border-radius:8px;padding:.75rem 1rem;min-width:9rem}
.card .v{font-size:1.5rem;font-weight:600}.card .l{color:#59636e;font-size:.85rem}
table{border-collapse:collapse;width:100%;font-size:.9rem;margin-bottom:2rem}
th,td{border-bottom:1px solid #d1d9e0;padding:.4rem .6rem;text-align:left;vertical-align:top}
th{background:#f6f8fa}td.n{text-align:right;font-variant-numeric:tabular-nums}
.s-kept_new{color:#1a7f37}.s-kept_original{color:#0969da}.s-error{color:#cf222e}
.s-missing_new,.s-missing_original{color:#9a6700}.s-already_in_output{color:#59636e}
@media (prefers-color-scheme:dark){body{background:#0d1117;color:#e6edf3}th{background:#161b22}
.card,th,td{border-color:#30363d}.meta,.card .l{color:#9198a1}.banner{background:#3b2e00;border-color:#9e6a03}}
`

func section(b *strings.Builder, title string, rows []*Decision, empty string) {
	esc := html.EscapeString
	if len(rows) == 0 {
		fmt.Fprintf(b, "<h2>%s</h2><p>%s</p>\n", esc(title), esc(empty))
		return
	}
	fmt.Fprintf(b, "<h2>%s (%d)</h2><table><tr><th>File</th><th>Status</th><th>Original</th><th>New</th><th>Compression</th>"+
		"<th>Kept</th><th>Saved</th><th>Saved %%</th><th>Result</th><th>Note</th></tr>\n", esc(title), len(rows))
	for _, d := range rows {
		_, o := sizeOf(d.Original)
		_, n := sizeOf(d.New)
		_, k := sizeOf(d.Winner)
		saved := ""
		if s, ok := d.SavedBytes(); ok {
			saved = HumanSize(s)
		}
		comp := compression(d)
		if comp != "" {
			comp += "%"
		}
		fmt.Fprintf(b, "<tr><td>%s</td><td class='s-%s'>%s</td><td class='n'>%s</td><td class='n'>%s</td><td class='n'>%s</td>"+
			"<td class='n'>%s</td><td class='n'>%s</td><td class='n'>%s</td><td>%s</td><td>%s</td></tr>\n",
			esc(d.Name()), d.Status, d.Status.Label(), o, n, comp, k, saved, pct(d),
			strings.ReplaceAll(string(d.Outcome), "_", " "), esc(d.Note))
	}
	b.WriteString("</table>\n")
}

func warnings(b *strings.Builder, ws []Warning) {
	if len(ws) == 0 {
		return
	}
	esc := html.EscapeString
	fmt.Fprintf(b, "<h2>Skipped while scanning (%d)</h2><p>These were not compared. Check them by hand.</p>"+
		"<table><tr><th>Folder</th><th>Path</th><th>Why</th></tr>\n", len(ws))
	for _, w := range ws {
		fmt.Fprintf(b, "<tr><td>%s</td><td>%s</td><td class='s-error'>%s</td></tr>\n", esc(w.Folder), esc(w.Path), esc(w.Message))
	}
	b.WriteString("</table>\n")
}

// RenderHTML returns a self-contained HTML report.
func RenderHTML(p *Plan, when time.Time) string {
	s := Summarize(p)
	esc := html.EscapeString
	var b strings.Builder
	b.WriteString("<!DOCTYPE html>\n<html lang=\"en\"><head><meta charset=\"utf-8\"><title>filecompare report</title>" +
		"<meta name=\"viewport\" content=\"width=device-width,initial-scale=1\"><style>" + reportCSS + "</style></head><body>\n")
	b.WriteString("<h1>filecompare report</h1>\n")
	fmt.Fprintf(&b, "<div class=\"meta\">%s · Original: %s · New: %s · Output: %s · Rule: keep original if within %g%% of the new file</div>\n",
		when.Format("2006-01-02 15:04:05"), esc(p.OriginalRoot), esc(p.NewRoot), esc(p.OutputRoot), p.ThresholdPercent)
	if p.DryRun {
		b.WriteString("<div class=\"banner\"><b>Dry run:</b> nothing was moved. This shows what would happen.</div>\n")
	}
	cards := [][2]string{
		{"Matched pairs", strconv.Itoa(s.Pairs)},
		{"AV1 kept", strconv.Itoa(s.KeptNew)},
		{"Originals kept", strconv.Itoa(s.KeptOriginal)},
		{"Missing from New", strconv.Itoa(s.MissingNew)},
		{"Missing from Original", strconv.Itoa(s.MissingOriginal)},
		{"Already in Output", strconv.Itoa(s.AlreadyDone)},
		{"Errors", strconv.Itoa(s.Errors + s.Failed)},
		{"Warnings", strconv.Itoa(s.Warnings)},
		{"AV1 compression", fmt.Sprintf("%.1f%%", s.CompressionPercent())},
		{"Space saved", fmt.Sprintf("%s (%.1f%%)", HumanSize(s.SavedBytes()), s.SavedPercent())},
		{"Original size", HumanSize(s.OriginalBytes)},
		{"Output size", HumanSize(s.KeptBytes)},
	}
	b.WriteString("<div class=\"cards\">")
	for _, c := range cards {
		fmt.Fprintf(&b, "<div class='card'><div class='v'>%s</div><div class='l'>%s</div></div>", esc(c[1]), esc(c[0]))
	}
	b.WriteString("</div>\n")

	var problems []*Decision
	for _, d := range p.Decisions {
		if d.Status == Error || d.Outcome == Failed || d.Outcome == Cancelled {
			problems = append(problems, d)
		}
	}
	section(&b, "Errors", problems, "No errors.")
	warnings(&b, p.Warnings)
	section(&b, "Missing files", append(p.ByStatus(MissingNew), p.ByStatus(MissingOriginal)...), "Every file has a match.")
	if done := p.ByStatus(AlreadyDone); len(done) > 0 {
		section(&b, "Already in Output from an earlier run", done, "")
	}
	section(&b, "Originals kept", p.ByStatus(KeepOriginal), "No originals were kept.")
	section(&b, "AV1 kept", p.ByStatus(KeepNew), "No AV1 files were kept.")
	b.WriteString("</body></html>\n")
	return b.String()
}

// WriteReports writes the HTML and CSV reports into dir and returns their paths.
func WriteReports(p *Plan, dir string, when time.Time) (htmlPath, csvPath string, err error) {
	if err = os.MkdirAll(dir, 0o755); err != nil {
		return "", "", err
	}
	prefix := "filecompare-report"
	if p.DryRun {
		prefix = "filecompare-dryrun"
	}
	base := filepath.Join(dir, prefix+"-"+when.Format("20060102-150405"))
	htmlPath, csvPath = base+".html", base+".csv"
	if err = WriteCSV(p, csvPath); err != nil {
		return "", "", err
	}
	if err = os.WriteFile(htmlPath, []byte(RenderHTML(p, when)), 0o644); err != nil {
		return "", "", err
	}
	return htmlPath, csvPath, nil
}
