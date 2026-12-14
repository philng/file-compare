package engine

import (
	"encoding/csv"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.Symlink(target, link); err != nil {
		t.Skip("symlinks not available here:", err)
	}
}

func warningFor(p *Plan, rel string) *Warning {
	for i := range p.Warnings {
		if p.Warnings[i].Rel == rel {
			return &p.Warnings[i]
		}
	}
	return nil
}

func TestSymlinksAreReportedNotSilentlySkipped(t *testing.T) {
	o, n, out := dirs(t)
	elsewhere := t.TempDir()
	makeFile(t, filepath.Join(elsewhere, "real.mkv"), 1000)
	makeFile(t, filepath.Join(elsewhere, "Season 1", "e01.mkv"), 1000)
	makeFile(t, filepath.Join(elsewhere, "subs.srt"), 10)

	makeFile(t, filepath.Join(o, "a.mkv"), 1000)
	makeFile(t, filepath.Join(n, "a.mkv"), 100)
	symlink(t, filepath.Join(elsewhere, "real.mkv"), filepath.Join(o, "linked.mkv"))
	symlink(t, filepath.Join(elsewhere, "Season 1"), filepath.Join(o, "Season 1"))
	symlink(t, filepath.Join(elsewhere, "gone.mkv"), filepath.Join(n, "broken.mkv"))
	symlink(t, filepath.Join(elsewhere, "subs.srt"), filepath.Join(o, "subs.srt")) // not a video: ignored quietly
	symlink(t, filepath.Join(elsewhere, "gone.srt"), filepath.Join(o, "gone.srt")) // not a video: ignored quietly

	p := plan(t, o, n, out, DefaultOptions())
	if len(p.Warnings) != 3 {
		t.Fatalf("want 3 warnings, got %+v", p.Warnings)
	}
	cases := map[string]string{
		"linked.mkv": "Symlinked file skipped",
		"Season 1":   "Symlinked folder not followed",
		"broken.mkv": "Broken symlink",
	}
	for rel, want := range cases {
		w := warningFor(p, rel)
		if w == nil || !strings.Contains(w.Message, want) {
			t.Errorf("%s: got %+v, want %q", rel, w, want)
		}
	}
	if w := warningFor(p, "broken.mkv"); w == nil || w.Folder != "New" || w.Path != filepath.Join(n, "broken.mkv") {
		t.Errorf("broken.mkv warning %+v", w)
	}
	if w := warningFor(p, "linked.mkv"); w == nil || w.Folder != "Original" {
		t.Errorf("linked.mkv warning %+v", w)
	}
	if s := Summarize(p); s.Warnings != 3 || s.Pairs != 1 {
		t.Errorf("summary %+v", s)
	}
}

func TestSymlinkedRootFolderIsScanned(t *testing.T) {
	o, n, out := dirs(t)
	makeFile(t, filepath.Join(o, "Show", "a.mkv"), 1000)
	makeFile(t, filepath.Join(n, "Show", "a.mkv"), 100)
	link := filepath.Join(t.TempDir(), "original-link")
	symlink(t, o, link)
	p := plan(t, link, n, out, DefaultOptions())
	if len(p.Decisions) != 1 || p.Decisions[0].Status != KeepNew || len(p.Warnings) != 0 {
		t.Fatalf("decisions %+v warnings %+v", p.Decisions, p.Warnings)
	}
	// Paths keep the folder the user chose.
	if got := p.Decisions[0].Original.Path; got != filepath.Join(link, "Show", "a.mkv") {
		t.Errorf("path %s", got)
	}
}

func TestUnreadableFolderIsReported(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("permission bits do not block reading on Windows")
	}
	if os.Geteuid() == 0 {
		t.Skip("root can read any folder")
	}
	o, n, out := dirs(t)
	makeFile(t, filepath.Join(o, "a.mkv"), 1000)
	makeFile(t, filepath.Join(n, "a.mkv"), 100)
	locked := filepath.Join(o, "Locked")
	makeFile(t, filepath.Join(locked, "b.mkv"), 1000)
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })

	p := plan(t, o, n, out, DefaultOptions())
	w := warningFor(p, "Locked")
	if w == nil || w.Folder != "Original" || !strings.Contains(w.Message, "could not be read") {
		t.Fatalf("warnings %+v", p.Warnings)
	}
	if len(p.Decisions) != 1 {
		t.Errorf("decisions %d", len(p.Decisions))
	}
}

func TestWarningsInReports(t *testing.T) {
	o, n, out := dirs(t)
	makeFile(t, filepath.Join(o, "a.mkv"), 1000)
	symlink(t, filepath.Join(o, "a.mkv"), filepath.Join(n, "a<b>.mkv"))
	p := plan(t, o, n, out, DefaultOptions())
	htmlPath, csvPath, err := WriteReports(p, t.TempDir(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	h, _ := os.ReadFile(htmlPath)
	if !strings.Contains(string(h), "Skipped while scanning (1)") || !strings.Contains(string(h), "a&lt;b&gt;.mkv") {
		t.Errorf("html missing warning section")
	}
	f, _ := os.Open(csvPath)
	defer f.Close()
	rows, _ := csv.NewReader(f).ReadAll()
	last := rows[len(rows)-1]
	if last[0] != "a<b>.mkv" || last[1] != "warning" || !strings.HasPrefix(last[len(last)-1], "New: Symlinked file") {
		t.Errorf("csv row %v", last)
	}
}
