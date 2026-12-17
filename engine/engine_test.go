package engine

import (
	"bytes"
	"context"
	"encoding/csv"
	"encoding/json"
	"errors"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func makeFile(t *testing.T, path string, size int) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, bytes.Repeat([]byte("x"), size), 0o644); err != nil {
		t.Fatal(err)
	}
}

func dirs(t *testing.T) (o, n, out string) {
	base := t.TempDir()
	o, n, out = filepath.Join(base, "original"), filepath.Join(base, "new"), filepath.Join(base, "output")
	os.Mkdir(o, 0o755)
	os.Mkdir(n, 0o755)
	return
}

func size(t *testing.T, p string) int64 {
	t.Helper()
	info, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return info.Size()
}

func snapshot(t *testing.T, root string) map[string]string {
	m := map[string]string{}
	filepath.WalkDir(root, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			b, _ := os.ReadFile(p)
			m[p] = string(b)
		}
		return nil
	})
	return m
}

func plan(t *testing.T, o, n, out string, opts Options) *Plan {
	t.Helper()
	p, err := BuildPlan(o, n, out, opts)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestDecide(t *testing.T) {
	cases := []struct {
		orig, new int64
		want      Status
	}{
		{1000, 500, KeepNew},       // big saving
		{1150, 1000, KeepOriginal}, // exactly 15% larger: keep original
		{1151, 1000, KeepNew},      // just over 15%
		{1100, 1000, KeepOriginal}, // 10% larger
		{900, 1000, KeepOriginal},  // new file is bigger
		{1000, 1000, KeepOriginal}, // same size
	}
	for _, c := range cases {
		if got := Decide(c.orig, c.new, 15); got != c.want {
			t.Errorf("Decide(%d, %d) = %s, want %s", c.orig, c.new, got, c.want)
		}
	}
	if Decide(1100, 1000, 5) != KeepNew || Decide(1100, 1000, 0) != KeepNew || Decide(1000, 1000, 0) != KeepOriginal {
		t.Error("custom threshold not applied")
	}
}

func TestPairsIgnoreExtensionAndCase(t *testing.T) {
	o, n, out := dirs(t)
	makeFile(t, filepath.Join(o, "Movie.mp4"), 1000)
	makeFile(t, filepath.Join(n, "movie.mkv"), 300)
	p := plan(t, o, n, out, DefaultOptions())
	if len(p.Decisions) != 1 {
		t.Fatalf("got %d decisions", len(p.Decisions))
	}
	d := p.Decisions[0]
	if d.Status != KeepNew || d.Dest != filepath.Join(out, "movie.mkv") {
		t.Errorf("got %s -> %s", d.Status, d.Dest)
	}
}

func TestMissingBothSides(t *testing.T) {
	o, n, out := dirs(t)
	makeFile(t, filepath.Join(o, "only_orig.mkv"), 10)
	makeFile(t, filepath.Join(n, "only_new.mkv"), 10)
	p := plan(t, o, n, out, DefaultOptions())
	got := map[string]Status{}
	for _, d := range p.Decisions {
		got[d.Name()] = d.Status
		if d.Dest != "" {
			t.Errorf("%s should not be copied", d.Name())
		}
	}
	if got["only_orig.mkv"] != MissingNew || got["only_new.mkv"] != MissingOriginal {
		t.Errorf("got %v", got)
	}
}

func TestIncludeMissing(t *testing.T) {
	o, n, out := dirs(t)
	makeFile(t, filepath.Join(o, "only_orig.mkv"), 10)
	opts := DefaultOptions()
	opts.IncludeMissing = true
	p := plan(t, o, n, out, opts)
	Execute(p, false, nil)
	if size(t, filepath.Join(out, "only_orig.mkv")) != 10 || p.Decisions[0].Status != MissingNew {
		t.Error("unmatched original not copied")
	}
}

// An original the encoder last skipped as not worth encoding (New's
// telemetry) is moved to Output without Include missing: it wins against
// the AV1 file the encoder predicted. One encoded since, changed since,
// only estimated, or that would win at a looser threshold is not.
func TestNotWorthEncodingMovesTheOriginal(t *testing.T) {
	o, n, out := dirs(t)
	for _, name := range []string{"skip.mp4", "later.mp4", "changed.mp4", "estimated.mp4", "close.mp4"} {
		makeFile(t, filepath.Join(o, "s", name), 1000)
	}
	file := func(kind, rel, status string, notWorth bool, src, pred int64) string {
		b, err := json.Marshal(TelemetryRecord{Kind: "file", RunKind: kind, File: &FileTelemetry{
			Rel: rel, Status: status, NotWorth: notWorth, SourceBytes: src, PredictedBytes: pred}})
		if err != nil {
			t.Fatal(err)
		}
		return string(b) + "\n"
	}
	log := file("encode", "s/skip.mp4", "skipped", true, 1000, 920) +
		file("encode", "s/later.mp4", "skipped", true, 1000, 920) +
		file("encode", "s/later.mp4", "failed", false, 1000, 0) +
		file("encode", "s/changed.mp4", "skipped", true, 900, 800) +
		file("estimate", "s/estimated.mp4", "skipped", true, 1000, 920) +
		file("encode", "s/close.mp4", "skipped", true, 1000, 800)
	if err := os.WriteFile(filepath.Join(n, TelemetryFile), []byte(log), 0o644); err != nil {
		t.Fatal(err)
	}
	p := plan(t, o, n, out, DefaultOptions()) // 15%: 1000 vs 800 wins (25%)
	Execute(p, false, nil)
	moved := map[string]bool{}
	for _, d := range p.Decisions {
		if d.Status != MissingNew {
			t.Errorf("%s: %s", d.Key, d.Status)
		}
		if d.Winner != nil {
			moved[d.Key] = true
		}
	}
	if len(moved) != 1 || !moved["s/skip"] {
		t.Fatalf("moved %v", moved)
	}
	if size(t, filepath.Join(out, "s", "skip.mp4")) != 1000 {
		t.Error("not in Output")
	}
	if d := p.Decisions[4]; !strings.Contains(d.Note, "Not worth encoding: AV1 predicted at about") || !strings.Contains(d.Note, "(92% of the original)") {
		t.Errorf("note %q", d.Note)
	}
	// At 5%, the 920-byte prediction would have won: not moved.
	o2, n2, out2 := dirs(t)
	makeFile(t, filepath.Join(o2, "s", "skip.mp4"), 1000)
	if err := os.WriteFile(filepath.Join(n2, TelemetryFile), []byte(log), 0o644); err != nil {
		t.Fatal(err)
	}
	opts := DefaultOptions()
	opts.ThresholdPercent = 5
	if d := plan(t, o2, n2, out2, opts).Decisions[0]; d.Winner != nil {
		t.Errorf("at 5%%: %s", d.Note)
	}
}

func TestSubfoldersMatchedAndPreserved(t *testing.T) {
	o, n, out := dirs(t)
	makeFile(t, filepath.Join(o, "Show", "S01", "e01.avi"), 1000)
	makeFile(t, filepath.Join(n, "Show", "S01", "e01.mkv"), 400)
	makeFile(t, filepath.Join(o, "Other", "e01.avi"), 1000) // same name, other folder: not paired
	p := plan(t, o, n, out, DefaultOptions())
	Execute(p, false, nil)
	if size(t, filepath.Join(out, "Show", "S01", "e01.mkv")) != 400 {
		t.Error("wrong output")
	}
	s := Summarize(p)
	if s.KeptNew != 1 || s.MissingNew != 1 {
		t.Errorf("summary %+v", s)
	}
}

func TestNonVideoIgnoredByDefault(t *testing.T) {
	o, n, out := dirs(t)
	makeFile(t, filepath.Join(o, "movie.mkv"), 1000)
	makeFile(t, filepath.Join(o, "movie.srt"), 5)
	makeFile(t, filepath.Join(o, "movie.nfo"), 5)
	makeFile(t, filepath.Join(o, ".hidden.mkv"), 5)
	makeFile(t, filepath.Join(n, "movie.mkv"), 100)
	p := plan(t, o, n, out, DefaultOptions())
	if len(p.Decisions) != 1 || p.Decisions[0].Status != KeepNew {
		t.Errorf("got %d decisions", len(p.Decisions))
	}
}

func TestExtensionsAndAllFiles(t *testing.T) {
	o, n, out := dirs(t)
	makeFile(t, filepath.Join(o, "doc.txt"), 1000)
	makeFile(t, filepath.Join(n, "doc.bin"), 10)
	if len(plan(t, o, n, out, DefaultOptions()).Decisions) != 0 {
		t.Error("non-video files should be ignored")
	}
	if p := plan(t, o, n, out, Options{ThresholdPercent: 15, Extensions: []string{"TXT", ".bin"}}); len(p.Decisions) != 1 {
		t.Error("--ext not applied")
	}
	if p := plan(t, o, n, out, Options{ThresholdPercent: 15, AllFiles: true}); len(p.Decisions) != 1 || p.Decisions[0].Status != KeepNew {
		t.Error("--all-files not applied")
	}
}

func TestAmbiguousNamesAreErrors(t *testing.T) {
	o, n, out := dirs(t)
	makeFile(t, filepath.Join(o, "movie.mkv"), 1000)
	makeFile(t, filepath.Join(o, "movie.mp4"), 1000)
	makeFile(t, filepath.Join(n, "movie.mkv"), 100)
	p := plan(t, o, n, out, DefaultOptions())
	Execute(p, false, nil)
	if len(p.Decisions) != 1 || p.Decisions[0].Status != Error || !strings.Contains(p.Decisions[0].Note, "Ambiguous") {
		t.Fatalf("got %+v", p.Decisions[0])
	}
	if _, err := os.Stat(out); err == nil {
		t.Error("nothing should be copied")
	}
}

func TestEmptyNewFileKeepsOriginal(t *testing.T) {
	o, n, out := dirs(t)
	makeFile(t, filepath.Join(o, "a.mkv"), 1000)
	makeFile(t, filepath.Join(n, "a.mkv"), 0)
	d := plan(t, o, n, out, DefaultOptions()).Decisions[0]
	if d.Status != KeepOriginal || !strings.Contains(d.Note, "empty") {
		t.Errorf("got %s %q", d.Status, d.Note)
	}
}

func TestMoveWinnersLeavesLosersAndDryRunMovesNothing(t *testing.T) {
	o, n, out := dirs(t)
	makeFile(t, filepath.Join(o, "a.mkv"), 1000)
	makeFile(t, filepath.Join(n, "a.mkv"), 100) // AV1 wins
	makeFile(t, filepath.Join(o, "b.mkv"), 1000)
	makeFile(t, filepath.Join(n, "b.mkv"), 990) // original wins
	beforeO, beforeN := snapshot(t, o), snapshot(t, n)

	p := plan(t, o, n, out, DefaultOptions())
	Execute(p, true, nil)
	for _, d := range p.Decisions {
		if d.Outcome != Planned {
			t.Errorf("dry run outcome %s", d.Outcome)
		}
	}
	if _, err := os.Stat(out); err == nil {
		t.Fatal("dry run created output")
	}
	if len(snapshot(t, o)) != len(beforeO) || len(snapshot(t, n)) != len(beforeN) {
		t.Fatal("dry run changed a source folder")
	}

	p = plan(t, o, n, out, DefaultOptions())
	Execute(p, false, nil)
	for _, d := range p.Decisions {
		if d.Outcome != Moved {
			t.Errorf("%s: outcome %s", d.Name(), d.Outcome)
		}
	}
	// Winners left their folders...
	for _, gone := range []string{filepath.Join(n, "a.mkv"), filepath.Join(o, "b.mkv")} {
		if _, err := os.Stat(gone); err == nil {
			t.Errorf("%s should have been moved", gone)
		}
	}
	// ...losers stayed exactly as they were.
	if snapshot(t, o)[filepath.Join(o, "a.mkv")] != beforeO[filepath.Join(o, "a.mkv")] ||
		snapshot(t, n)[filepath.Join(n, "b.mkv")] != beforeN[filepath.Join(n, "b.mkv")] {
		t.Error("losing copy changed")
	}
	if size(t, filepath.Join(out, "a.mkv")) != 100 || size(t, filepath.Join(out, "b.mkv")) != 1000 {
		t.Error("wrong files in Output")
	}
	entries, _ := os.ReadDir(out)
	if len(entries) != 2 {
		t.Errorf("leftover files in output: %v", entries)
	}
	if s := Summarize(p); s.Moved != 2 {
		t.Errorf("summary %+v", s)
	}
}

// crossDrive makes every rename fail, as it does between drives.
func crossDrive(t *testing.T) {
	orig := renameFile
	renameFile = func(string, string) error {
		return &os.LinkError{Op: "rename", Err: errors.New("invalid cross-device link")}
	}
	t.Cleanup(func() { renameFile = orig })
}

func TestMoveAcrossDrivesCopiesThenRemovesSource(t *testing.T) {
	crossDrive(t)
	o, n, out := dirs(t)
	makeFile(t, filepath.Join(o, "a.mkv"), 10<<20)
	makeFile(t, filepath.Join(n, "a.mkv"), 1<<20)
	when := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	os.Chtimes(filepath.Join(n, "a.mkv"), when, when)
	p := plan(t, o, n, out, DefaultOptions())
	Execute(p, false, nil)
	if p.Decisions[0].Outcome != Moved {
		t.Fatalf("outcome %s %q", p.Decisions[0].Outcome, p.Decisions[0].Note)
	}
	if _, err := os.Stat(filepath.Join(n, "a.mkv")); err == nil {
		t.Error("source not removed after copy")
	}
	info, err := os.Stat(filepath.Join(out, "a.mkv"))
	if err != nil || info.Size() != 1<<20 || !info.ModTime().Equal(when) {
		t.Errorf("copy wrong: %v", info)
	}
	if size(t, filepath.Join(o, "a.mkv")) != 10<<20 {
		t.Error("loser changed")
	}
}

func TestMoveAcrossDrivesKeepsSourceIfItCannotBeRemoved(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("needs Unix permissions as a normal user")
	}
	crossDrive(t)
	o, n, out := dirs(t)
	makeFile(t, filepath.Join(o, "a.mkv"), 1000)
	makeFile(t, filepath.Join(n, "a.mkv"), 100)
	os.Chmod(n, 0o555) // can't remove files from New
	t.Cleanup(func() { os.Chmod(n, 0o755) })
	p := plan(t, o, n, out, DefaultOptions())
	Execute(p, false, nil)
	d := p.Decisions[0]
	if d.Outcome != Copied || !strings.Contains(d.Note, "could not be removed") {
		t.Fatalf("outcome %s %q", d.Outcome, d.Note)
	}
	if size(t, filepath.Join(n, "a.mkv")) != 100 || size(t, filepath.Join(out, "a.mkv")) != 100 {
		t.Error("both copies should exist")
	}
}
func TestMoveKeepsModTime(t *testing.T) {
	o, n, out := dirs(t)
	makeFile(t, filepath.Join(o, "a.mkv"), 1000)
	makeFile(t, filepath.Join(n, "a.mkv"), 100)
	when := time.Date(2020, 1, 2, 3, 4, 5, 0, time.UTC)
	os.Chtimes(filepath.Join(n, "a.mkv"), when, when)
	Execute(plan(t, o, n, out, DefaultOptions()), false, nil)
	info, _ := os.Stat(filepath.Join(out, "a.mkv"))
	if !info.ModTime().Equal(when) {
		t.Errorf("mod time %v", info.ModTime())
	}
}

func TestExistingOutputNeverOverwritten(t *testing.T) {
	o, n, out := dirs(t)
	makeFile(t, filepath.Join(o, "a.mkv"), 1000)
	makeFile(t, filepath.Join(n, "a.mkv"), 100)
	makeFile(t, filepath.Join(out, "a.mkv"), 7)
	p := plan(t, o, n, out, DefaultOptions())
	Execute(p, false, nil)
	if p.Decisions[0].Outcome != SkippedExists || size(t, filepath.Join(out, "a.mkv")) != 7 {
		t.Error("existing output overwritten")
	}
}

func TestRerunIsSafe(t *testing.T) {
	o, n, out := dirs(t)
	makeFile(t, filepath.Join(o, "a.mp4"), 1000)
	makeFile(t, filepath.Join(n, "a.mkv"), 100)
	makeFile(t, filepath.Join(o, "b.mkv"), 1000)
	makeFile(t, filepath.Join(n, "b.mkv"), 990)
	Execute(plan(t, o, n, out, DefaultOptions()), false, nil)
	before := snapshot(t, out)

	// Second run: each pair now has one side left, and its winner is in Output.
	p := plan(t, o, n, out, DefaultOptions())
	Execute(p, false, nil)
	s := Summarize(p)
	if s.AlreadyDone != 2 || s.MissingNew != 0 || s.MissingOriginal != 0 || s.Moved != 0 {
		t.Errorf("summary %+v", s)
	}
	for _, d := range p.Decisions {
		if !strings.Contains(d.Note, "earlier run") {
			t.Errorf("%s: note %q", d.Name(), d.Note)
		}
	}
	after := snapshot(t, out)
	if len(after) != len(before) {
		t.Error("second run changed Output")
	}
}

func TestExistingOutputBlocksMove(t *testing.T) {
	o, n, out := dirs(t)
	makeFile(t, filepath.Join(o, "a.mkv"), 1000)
	makeFile(t, filepath.Join(n, "a.mkv"), 100)
	makeFile(t, filepath.Join(out, "a.mkv"), 7)
	p := plan(t, o, n, out, DefaultOptions())
	Execute(p, false, nil)
	if p.Decisions[0].Outcome != SkippedExists || size(t, filepath.Join(n, "a.mkv")) != 100 {
		t.Error("source should stay when Output already has the name")
	}
}
func TestProgressCallback(t *testing.T) {
	o, n, out := dirs(t)
	makeFile(t, filepath.Join(o, "a.mkv"), 1000)
	makeFile(t, filepath.Join(n, "a.mkv"), 100)
	makeFile(t, filepath.Join(o, "b.mkv"), 1000)
	makeFile(t, filepath.Join(n, "b.mkv"), 100)
	var calls []int
	Execute(plan(t, o, n, out, DefaultOptions()), true, func(i, total int, d *Decision) {
		if total != 2 {
			t.Errorf("total %d", total)
		}
		calls = append(calls, i)
	})
	if len(calls) != 2 || calls[0] != 1 || calls[1] != 2 {
		t.Errorf("calls %v", calls)
	}
}

func TestOutputMustBeSeparate(t *testing.T) {
	o, n, _ := dirs(t)
	for _, bad := range []string{o, n, filepath.Join(o, "sub"), filepath.Dir(o)} {
		if _, err := BuildPlan(o, n, bad, DefaultOptions()); err == nil {
			t.Errorf("output %s accepted", bad)
		}
	}
	if _, err := BuildPlan(o, o, filepath.Join(filepath.Dir(o), "x"), DefaultOptions()); err == nil {
		t.Error("same original and new accepted")
	}
	if _, err := BuildPlan(filepath.Join(o, "nope"), n, filepath.Join(filepath.Dir(o), "x"), DefaultOptions()); err == nil {
		t.Error("missing folder accepted")
	}
	if _, err := BuildPlan(o, n, filepath.Join(filepath.Dir(o), "x"), Options{ThresholdPercent: -1}); err == nil {
		t.Error("negative threshold accepted")
	}
}

func TestSummaryAndReports(t *testing.T) {
	o, n, out := dirs(t)
	makeFile(t, filepath.Join(o, "a.mkv"), 1000)
	makeFile(t, filepath.Join(n, "a.mkv"), 250) // 75% saved
	makeFile(t, filepath.Join(o, "b.mkv"), 1000)
	makeFile(t, filepath.Join(n, "b.mkv"), 900) // original kept
	makeFile(t, filepath.Join(o, "c.mkv"), 10)  // missing new
	makeFile(t, filepath.Join(n, "d.mkv"), 10)  // missing original
	p := plan(t, o, n, out, DefaultOptions())
	Execute(p, false, nil)
	s := Summarize(p)
	if s.Pairs != 2 || s.KeptNew != 1 || s.KeptOriginal != 1 || s.MissingNew != 1 || s.MissingOriginal != 1 {
		t.Errorf("summary %+v", s)
	}
	if s.OriginalBytes != 2000 || s.KeptBytes != 1250 || math.Abs(s.SavedPercent()-37.5) > 1e-9 {
		t.Errorf("bytes %+v %.2f", s, s.SavedPercent())
	}

	htmlPath, csvPath, err := WriteReports(p, filepath.Join(t.TempDir(), "reports"), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(filepath.Base(htmlPath), "filecompare-report") {
		t.Errorf("name %s", htmlPath)
	}
	text, _ := os.ReadFile(htmlPath)
	for _, want := range []string{"Originals kept", "Missing from New", "37.5%"} {
		if !strings.Contains(string(text), want) {
			t.Errorf("html missing %q", want)
		}
	}
	f, _ := os.Open(csvPath)
	defer f.Close()
	rows, err := csv.NewReader(f).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	byFile := map[string]map[string]string{}
	for _, r := range rows[1:] {
		m := map[string]string{}
		for i, c := range rows[0] {
			m[c] = r[i]
		}
		byFile[m["file"]] = m
	}
	if byFile["a.mkv"]["saved_percent"] != "75.0" || byFile["b.mkv"]["kept"] != "original" || byFile["c.mkv"]["status"] != "missing_new" {
		t.Errorf("csv %v", byFile)
	}
}

func TestHTMLEscapesNames(t *testing.T) {
	// Built in memory: '<' and '>' are not allowed in Windows filenames.
	e := &FileEntry{Path: "a&<b>.mkv", Rel: "a&<b>.mkv", Size: 10}
	p := &Plan{Decisions: []*Decision{{Key: "a&<b>", Original: e, Status: MissingNew, Outcome: NotMoved}}}
	if h := RenderHTML(p, time.Now()); strings.Contains(h, "a&<b>") || !strings.Contains(h, "a&amp;&lt;b&gt;") {
		t.Error("filename not escaped")
	}
}

func TestHumanSize(t *testing.T) {
	for in, want := range map[int64]string{0: "0 B", 1023: "1023 B", 1536: "1.50 KB", 5 << 30: "5.00 GB", -2048: "-2.00 KB"} {
		if got := HumanSize(in); got != want {
			t.Errorf("HumanSize(%d) = %s, want %s", in, got, want)
		}
	}
}

func TestOutputInsideSourceViaSymlink(t *testing.T) {
	real := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(real, link); err != nil {
		t.Skip("symlinks not available:", err)
	}
	o, n := filepath.Join(real, "original"), filepath.Join(real, "new")
	os.Mkdir(o, 0o755)
	os.Mkdir(n, 0o755)
	// Original given by its real path, Output (not yet created) through the link.
	if _, err := BuildPlan(o, n, filepath.Join(link, "original", "sub"), DefaultOptions()); err == nil {
		t.Error("output inside original via symlink accepted")
	}
}

func TestRunEvents(t *testing.T) {
	crossDrive(t) // so the 10 MiB file is copied in chunks
	o, n, out := dirs(t)
	makeFile(t, filepath.Join(o, "a.mkv"), 10<<20)
	makeFile(t, filepath.Join(n, "a.mkv"), 9<<20) // original kept, 10 MiB copied in chunks
	makeFile(t, filepath.Join(o, "b.mkv"), 1000)
	makeFile(t, filepath.Join(n, "b.mkv"), 100)
	p := plan(t, o, n, out, DefaultOptions())
	var events []Event
	if err := Run(context.Background(), p, RunOptions{OnEvent: func(e Event) { events = append(events, e) }}); err != nil {
		t.Fatal(err)
	}
	var starts, bytesEv, finishes int
	var lastRun int64
	for _, e := range events {
		switch e.Kind {
		case FileStarted:
			starts++
		case BytesCopied:
			bytesEv++
		case FileFinished:
			finishes++
		}
		if e.RunDone < lastRun {
			t.Errorf("RunDone went backwards: %d < %d", e.RunDone, lastRun)
		}
		lastRun = e.RunDone
		if e.Total != 2 || e.RunTotal != 10<<20+100 {
			t.Errorf("totals %d %d", e.Total, e.RunTotal)
		}
	}
	if starts != 2 || finishes != 2 || bytesEv < 3 {
		t.Errorf("starts %d bytes %d finishes %d", starts, bytesEv, finishes)
	}
	if last := events[len(events)-1]; last.Kind != FileFinished || last.RunDone != last.RunTotal {
		t.Errorf("last event %+v", last)
	}
}

func TestRunCancelledBeforeStart(t *testing.T) {
	o, n, out := dirs(t)
	makeFile(t, filepath.Join(o, "a.mkv"), 1000)
	makeFile(t, filepath.Join(n, "a.mkv"), 100)
	p := plan(t, o, n, out, DefaultOptions())
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := Run(ctx, p, RunOptions{}); err == nil {
		t.Error("expected error")
	}
	if p.Decisions[0].Outcome != Cancelled || Summarize(p).Cancelled != 1 {
		t.Errorf("outcome %s", p.Decisions[0].Outcome)
	}
	if _, err := os.Stat(out); err == nil {
		t.Error("output created")
	}
}

func TestRunCancelledMidCopyLeavesNoPartialFile(t *testing.T) {
	crossDrive(t)
	o, n, out := dirs(t)
	makeFile(t, filepath.Join(o, "a.mkv"), 20<<20)
	makeFile(t, filepath.Join(n, "a.mkv"), 1<<20)
	makeFile(t, filepath.Join(o, "b.mkv"), 20<<20)
	makeFile(t, filepath.Join(n, "b.mkv"), 1<<20)
	p := plan(t, o, n, out, DefaultOptions())
	// Make a.mkv a large copy so it is cancelled part way through.
	p.Decisions[0].Winner = p.Decisions[0].Original
	ctx, cancel := context.WithCancel(context.Background())
	err := Run(ctx, p, RunOptions{OnEvent: func(e Event) {
		if e.Kind == BytesCopied {
			cancel()
		}
	}})
	if err == nil {
		t.Fatal("expected cancellation error")
	}
	for _, d := range p.Decisions {
		if d.Outcome != Cancelled {
			t.Errorf("%s: %s", d.Name(), d.Outcome)
		}
	}
	entries, _ := os.ReadDir(out)
	if len(entries) != 0 {
		t.Errorf("left files behind: %v", entries)
	}
	// Sources are untouched when a move is cancelled.
	if size(t, filepath.Join(o, "a.mkv")) != 20<<20 || size(t, filepath.Join(n, "b.mkv")) != 1<<20 {
		t.Error("source changed after cancel")
	}
}

func TestCompressionPercent(t *testing.T) {
	o, n, out := dirs(t)
	makeFile(t, filepath.Join(o, "a.mkv"), 1000)
	makeFile(t, filepath.Join(n, "a.mkv"), 250) // 75% smaller, AV1 kept
	makeFile(t, filepath.Join(o, "b.mkv"), 1000)
	makeFile(t, filepath.Join(n, "b.mkv"), 950) // 5% smaller, original kept
	makeFile(t, filepath.Join(o, "c.mkv"), 1000)
	makeFile(t, filepath.Join(n, "c.mkv"), 1100) // AV1 10% bigger
	makeFile(t, filepath.Join(o, "d.mkv"), 10)   // no AV1
	p := plan(t, o, n, out, DefaultOptions())
	want := map[string]float64{"a.mkv": 75, "b.mkv": 5, "c.mkv": -10}
	for _, d := range p.Decisions {
		c, ok := d.CompressionPercent()
		if w, has := want[d.Name()]; has {
			if !ok || math.Abs(c-w) > 1e-9 {
				t.Errorf("%s: compression %.2f, want %.2f", d.Name(), c, w)
			}
		} else if ok {
			t.Errorf("%s: compression without an AV1 file", d.Name())
		}
	}
	// Compression is about the AV1 files; saving is about what is kept.
	s := Summarize(p)
	if math.Abs(s.CompressionPercent()-(3000-2300)/3000.0*100) > 1e-9 {
		t.Errorf("overall compression %.2f", s.CompressionPercent())
	}
	if math.Abs(s.SavedPercent()-25) > 1e-9 {
		t.Errorf("overall saved %.2f", s.SavedPercent())
	}

	htmlPath, csvPath, err := WriteReports(p, t.TempDir(), time.Now())
	if err != nil {
		t.Fatal(err)
	}
	h, _ := os.ReadFile(htmlPath)
	if !strings.Contains(string(h), "AV1 compression") || !strings.Contains(string(h), "75.0%") {
		t.Error("html missing compression")
	}
	f, _ := os.Open(csvPath)
	defer f.Close()
	rows, _ := csv.NewReader(f).ReadAll()
	col := -1
	for i, c := range rows[0] {
		if c == "compression_percent" {
			col = i
		}
	}
	if col < 0 || rows[3][0] != "c.mkv" || rows[3][col] != "-10.0" {
		t.Errorf("csv compression column: %v", rows)
	}
}

func TestHTMLReportUsesSharedDarkTheme(t *testing.T) {
	o, n, out := dirs(t)
	makeFile(t, filepath.Join(o, "a.mkv"), 100)
	makeFile(t, filepath.Join(n, "a.mkv"), 10)
	h := RenderHTML(plan(t, o, n, out, DefaultOptions()), time.Now())
	if !strings.HasPrefix(h, HTMLHead("filecompare report")) {
		t.Error("report does not start with the shared head")
	}
	for _, want := range []string{"color-scheme:dark", "background:#0d1117"} {
		if !strings.Contains(ReportCSS, want) {
			t.Errorf("theme lacks %q", want)
		}
	}
	if strings.Contains(ReportCSS, "prefers-color-scheme") || strings.Contains(ReportCSS, "background:#fff}") {
		t.Error("theme should be dark always, not follow the system")
	}
	if !strings.Contains(HTMLHead("a<b"), "<title>a&lt;b</title>") {
		t.Error("title not escaped")
	}
}
