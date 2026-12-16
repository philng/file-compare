package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// While an encode runs, the dashboard is rewritten after each file and
// says the run is going; the one written at the end does not.
func TestEncodeWritesLiveDashboard(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeVideoFile(t, filepath.Join(o, "s1", "e1.mkv"), 110, 100000)
	makeVideoFile(t, filepath.Join(o, "s1", "e2.mkv"), 113, 100000)
	opts, _ := fakeOptions(t, fakeDefaults())
	opts.AlwaysEncode = true
	plan, err := BuildEncodePlan(o, n, "", opts)
	if err != nil {
		t.Fatal(err)
	}
	var pages []string
	err = RunEncode(context.Background(), plan, EncodeRunOptions{Version: "1.2.3", OnEvent: func(e EncodeEvent) {
		if e.Kind != EncodeJobFinished {
			return
		}
		b, err := os.ReadFile(filepath.Join(n, DashboardFile))
		if err != nil {
			t.Errorf("no dashboard after %s: %v", e.Job.Source.Rel, err)
			return
		}
		pages = append(pages, string(b))
	}})
	if err != nil {
		t.Fatal(err)
	}
	if len(pages) != 2 {
		t.Fatalf("%d live pages", len(pages))
	}
	for i, p := range pages {
		if !strings.Contains(p, "An encode is running") || !strings.Contains(p, "location.reload()") || !strings.Contains(p, "in progress") {
			t.Errorf("page %d is not marked live", i)
		}
	}
	// The first page has the first file, before the second is done.
	if !strings.Contains(pages[0], "s1/e1.mkv") || strings.Contains(pages[0], "s1/e2.mkv") || !strings.Contains(pages[1], "s1/e2.mkv") {
		t.Error("live pages don't follow the files")
	}
	if _, err := os.Stat(filepath.Join(n, DashboardFile+".tmp")); !os.IsNotExist(err) {
		t.Errorf("temporary page left behind: %v", err)
	}
	// The run's own end (WriteDashboard, as the CLI and TUI call it).
	path, err := WriteDashboard(n, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(path)
	if strings.Contains(string(b), "An encode is running") || strings.Contains(string(b), "location.reload()") || strings.Contains(string(b), "in progress") {
		t.Error("finished dashboard still marked live")
	}
}

func versionRecs(t0 time.Time) []TelemetryRecord {
	var recs []TelemetryRecord
	add := func(run, version string, when time.Time, src, out int64, search float64, check float64) {
		short := check < 93
		f := rec("file", run, when)
		f.Version = version
		f.File = &FileTelemetry{Rel: run + ".mkv", Group: "g", Status: "encoded", TriesNew: 2, SearchSec: search, SourceBytes: src, OutputBytes: out,
			CheckEvery: 11, VMAF: 94, CheckVMAF: check, CheckShort: short, PredictedBytes: out}
		r := rec("run", run, when.Add(time.Minute))
		r.Version = version
		r.Run = &RunTelemetry{Version: version, Outcome: "finished", Seconds: search + 10, TargetVMAF: 93}
		recs = append(recs, f, r)
	}
	add("encode-1", "0.5.0", t0, 1000, 500, 100, 92)
	add("encode-2", "0.5.0", t0.Add(time.Hour), 1000, 300, 60, 94)
	add("encode-3", "", t0.Add(2*time.Hour), 2000, 1000, 10, 95) // a dev build
	add("encode-4", "0.6.0", t0.Add(3*time.Hour), 1000, 400, 20, 93.5)
	return recs
}

// Versions come newest first, by when each was last used; a record with
// no version is a dev build.
func TestTelemetryVersions(t *testing.T) {
	recs := versionRecs(time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC))
	got := TelemetryVersions(recs)
	if strings.Join(got, ",") != "0.6.0,dev,0.5.0" {
		t.Errorf("versions %v", got)
	}
	if n := len(RecordsOfVersion(recs, "0.5.0")); n != 4 {
		t.Errorf("0.5.0 has %d records", n)
	}
	if rs := RecordsOfVersion(recs, "dev"); len(rs) != 2 || rs[0].RunID != "encode-3" {
		t.Errorf("dev records %+v", rs)
	}
	s := SummarizeVersion("0.5.0", RecordsOfVersion(recs, "0.5.0"))
	if s.Runs != 2 || s.Encoded != 2 || s.SourceBytes != 2000 || s.OutputBytes != 800 || s.Searched != 2 || s.SearchSec != 160 ||
		s.Checked != 2 || s.CheckShort != 1 || !s.Last.Equal(recs[3].When) {
		t.Errorf("0.5.0 summary %+v", s)
	}
}

// With more than one version, the page has a picker (the latest version
// first), a table comparing them, and a section per version plus all of
// them together; with one, it is the plain dashboard.
func TestDashboardPageVersions(t *testing.T) {
	recs := versionRecs(time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC))
	page := DashboardPage(recs, "/n", time.Now(), false)
	for _, want := range []string{
		"<select id='ver'>", "<option value='v0'>version 0.6.0 (latest)</option>", "<option value='v1'>version dev</option>",
		"<option value='v2'>version 0.5.0</option>", "<option value='all'>all versions together</option>",
		"Versions side by side", "40.0% of original", "50.0% of original", "1 of 2 checked",
		"<section class='ver' id='v0'>", "<section class='ver' id='v2'>", "<section class='ver' id='all'>",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(page, "location.reload()") || strings.Contains(page, "An encode is running") {
		t.Error("a finished page is marked live")
	}
	// Each version's section holds its own runs only.
	v2 := page[strings.Index(page, "<section class='ver' id='v2'>"):strings.Index(page, "<section class='ver' id='all'>")]
	if !strings.Contains(v2, "encode-1.mkv") || strings.Contains(v2, "encode-4.mkv") || strings.Contains(v2, "encode-3.mkv") {
		t.Error("version 0.5.0's section has other versions' files")
	}

	one := DashboardPage(RecordsOfVersion(recs, "0.5.0"), "/n", time.Now(), false)
	if strings.Contains(one, "<select") || strings.Contains(one, "Versions side by side") || !strings.Contains(one, "Where the time goes") {
		t.Error("one version should give the plain dashboard")
	}
	if empty := DashboardPage(nil, "/n", time.Now(), true); !strings.Contains(empty, "No telemetry yet") {
		t.Error("empty page lacks its note")
	}
}

// A version name can't break the page.
func TestDashboardPageEscapesVersions(t *testing.T) {
	recs := versionRecs(time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC))
	for i := range recs {
		if recs[i].Version == "0.6.0" {
			recs[i].Version = "<x>"
		}
	}
	page := DashboardPage(recs, "/n", time.Now(), false)
	if strings.Contains(page, "<x>") || !strings.Contains(page, "&lt;x&gt;") {
		t.Error("version not escaped")
	}
}
