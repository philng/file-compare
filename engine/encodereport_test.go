package engine

import (
	"context"
	"encoding/csv"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// encodeReportPlan runs an encode of three files: one encoded, one not
// worth encoding (re-checked), one already done; batch off so each file
// is searched on its own.
func encodeReportPlan(t *testing.T) *EncodePlan {
	t.Helper()
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "good.mkv"), 110, 100000)
	makeVideoFile(t, filepath.Join(o, "close & call.mkv"), 103, 100000)
	makeFile(t, filepath.Join(o, "done.mkv"), 1000)
	makeFile(t, filepath.Join(n, "done.mkv"), 500)
	opts, _ := fakeOptions(t, fakeDefaults())
	opts.Batch = false
	plan, err := BuildEncodePlan(o, n, "", opts)
	if err != nil {
		t.Fatal(err)
	}
	if err := RunEncode(context.Background(), plan, EncodeRunOptions{}); err != nil {
		t.Fatal(err)
	}
	return plan
}

func TestEncodeReports(t *testing.T) {
	plan := encodeReportPlan(t)
	when := time.Date(2026, 12, 14, 9, 30, 0, 0, time.UTC)
	htmlPath, csvPath, err := WriteEncodeReports(plan, plan.NewRoot, when)
	if err != nil {
		t.Fatal(err)
	}
	if filepath.Base(htmlPath) != "filecompare-encode-20261214-093000.html" || filepath.Base(csvPath) != "filecompare-encode-20261214-093000.csv" {
		t.Errorf("paths %s %s", htmlPath, csvPath)
	}

	f, err := os.Open(csvPath)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	rows, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(rows[0], ",") != strings.Join(EncodeCSVColumns, ",") {
		t.Errorf("header %v", rows[0])
	}
	byName := map[string]map[string]string{}
	for _, r := range rows[1:] {
		m := map[string]string{}
		for i, c := range EncodeCSVColumns {
			m[c] = r[i]
		}
		byName[r[0]] = m
	}
	good := byName["good.mkv"]
	if good["status"] != "encoded" || good["crf"] != "30" || good["crf_source"] != FromSearch || good["vmaf"] != "95.00" ||
		good["vmaf_worst_5_percent"] != "93.00" || good["film_grain"] != "8" || good["speed"] != "6" || good["av1_bytes"] == "" || good["saved_percent"] != "40.0" ||
		good["batch_group"] == "" || good["encode_seconds"] == "" || !strings.HasSuffix(good["output_path"], "good.mkv") {
		t.Errorf("encoded row: %v", good)
	}
	closeCall := byName["close & call.mkv"]
	if closeCall["status"] != "not_worth_encoding" || closeCall["av1_bytes"] != "" || closeCall["predicted_av1_bytes"] == "" ||
		closeCall["extra_samples"] != "3" || !strings.Contains(closeCall["note"], "15% threshold") {
		t.Errorf("not-worth row: %v", closeCall)
	}
	if d := byName["done.mkv"]; d["status"] != "skipped" || !strings.HasPrefix(d["note"], "Already done") || d["crf"] != "" {
		t.Errorf("done row: %v", d)
	}

	b, _ := os.ReadFile(htmlPath)
	page := string(b)
	for _, want := range []string{
		"<title>filecompare encode report</title>", ReportCSS, "color-scheme:dark",
		"target VMAF 95", "threshold 15%",
		"<div class='v'>1</div><div class='l'>Encoded</div>",
		"<div class='v'>1</div><div class='l'>Not worth encoding</div>",
		"<h2>Not worth encoding (1)</h2>", "<h2>Encoded (1)</h2>", "<h2>Already done by an earlier run (1)</h2>",
		"close &amp; call.mkv", "predicted", "30 <span class='dim'>(search)</span>", "40.0%", "No errors.",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("HTML missing %q", want)
		}
	}
	if strings.Contains(page, "close & call") {
		t.Error("file name not escaped")
	}
}

func TestEncodeReportStoppedAndFixed(t *testing.T) {
	plan := &EncodePlan{OriginalRoot: "o", NewRoot: "n", Options: fixedCRF(28), Jobs: []*EncodeJob{
		{Source: &FileEntry{Rel: "a.mkv", Size: 10}, Status: EncodeCancelled, Note: "Run cancelled before this file"},
		{Source: &FileEntry{Rel: "b.mkv", Size: 10}, Status: EncodeFailed, Note: "ffmpeg failed: boom"},
	}}
	page := RenderEncodeHTML(plan, time.Now())
	for _, want := range []string{"Stopped early", "fixed CRF 28", "encode every file", "<h2>Errors (2)</h2>", "class='bad'>failed", "boom", "Nothing was encoded."} {
		if !strings.Contains(page, want) {
			t.Errorf("missing %q", want)
		}
	}
}

func TestScansIgnoreReports(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"filecompare-encode-20261214-093000.html", "filecompare-report-20261214-093000.csv", "movie.mkv", "filecompare-notes.txt"} {
		makeFile(t, filepath.Join(dir, name), 10)
	}
	res, err := ScanFolder(dir, "New", nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Files) != 2 {
		t.Errorf("files: %v", res.Files)
	}
	if !IsReportFile("filecompare-dryrun-20261214-093000.HTML") || IsReportFile("movie.html") {
		t.Error("IsReportFile")
	}
}
