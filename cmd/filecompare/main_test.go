package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/philng/file-compare/tui"
)

func mk(t *testing.T, p string, n int) {
	t.Helper()
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, bytes.Repeat([]byte("x"), n), 0o644); err != nil {
		t.Fatal(err)
	}
}

func hasPrefix(dir, prefix, ext string) bool {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), prefix) && filepath.Ext(e.Name()) == ext {
			return true
		}
	}
	return false
}

func TestDryRunThenRealRun(t *testing.T) {
	base := t.TempDir()
	o, n, out := filepath.Join(base, "o"), filepath.Join(base, "n"), filepath.Join(base, "out")
	mk(t, filepath.Join(o, "a.mkv"), 1000)
	mk(t, filepath.Join(n, "a.mkv"), 100)

	var stdout, stderr bytes.Buffer
	if code := run([]string{o, n, out, "--dry-run"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if !strings.Contains(stdout.String(), "DRY RUN") || !strings.Contains(stdout.String(), "Would move:             1") ||
		!strings.Contains(stdout.String(), "(compression 90.0%)") || !strings.Contains(stdout.String(), "AV1 compression:        90.0%") {
		t.Errorf("output: %s", stdout.String())
	}
	if _, err := os.Stat(filepath.Join(out, "a.mkv")); err == nil {
		t.Fatal("dry run copied a file")
	}
	if !hasPrefix(out, "filecompare-dryrun", ".html") || !hasPrefix(out, "filecompare-dryrun", ".csv") || !hasPrefix(out, "filecompare-dryrun", ".jsonl") {
		t.Error("dry-run report or log missing")
	}
	if !strings.Contains(stdout.String(), "Space needed in Output:") || !strings.Contains(stdout.String(), "Log:") {
		t.Errorf("no space or log line: %s", stdout.String())
	}

	stdout.Reset()
	if code := run([]string{"-q", o, n, out}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	info, err := os.Stat(filepath.Join(out, "a.mkv"))
	if err != nil || info.Size() != 100 {
		t.Fatal("file not copied")
	}
	if !hasPrefix(out, "filecompare-report", ".html") || !hasPrefix(out, "filecompare-report", ".jsonl") {
		t.Error("report or log missing")
	}
	if _, err := os.Stat(filepath.Join(out, ".filecompare.lock")); !os.IsNotExist(err) {
		t.Error("lock left behind")
	}
}

func TestLockedFolderFailsRun(t *testing.T) {
	base := t.TempDir()
	o, n, out := filepath.Join(base, "o"), filepath.Join(base, "n"), filepath.Join(base, "out")
	mk(t, filepath.Join(o, "a.mkv"), 1000)
	mk(t, filepath.Join(n, "a.mkv"), 100)
	host, _ := os.Hostname()
	mk(t, filepath.Join(out, ".filecompare.lock"), 0)
	os.WriteFile(filepath.Join(out, ".filecompare.lock"),
		[]byte(`{"pid":1,"host":"`+host+`-elsewhere","started":"2026-12-14T00:00:00Z","what":"filecompare encode"}`), 0o644)
	var stdout, stderr bytes.Buffer
	if code := run([]string{o, n, out}, &stdout, &stderr); code != 1 {
		t.Fatalf("exit %d", code)
	}
	if !strings.Contains(stderr.String(), "in use by another filecompare run") {
		t.Errorf("stderr: %s", stderr.String())
	}
	if _, err := os.Stat(filepath.Join(n, "a.mkv")); err != nil {
		t.Error("file moved despite the lock")
	}
}

func TestExitCodes(t *testing.T) {
	base := t.TempDir()
	o, n, out := filepath.Join(base, "o"), filepath.Join(base, "n"), filepath.Join(base, "out")
	os.MkdirAll(n, 0o755)
	mk(t, filepath.Join(o, "x.mkv"), 1)
	var buf bytes.Buffer
	if code := run([]string{o, n}, &buf, &buf); code != 2 {
		t.Errorf("missing arg: exit %d", code)
	}
	if code := run([]string{o, n, o}, &buf, &buf); code != 2 {
		t.Errorf("output == original: exit %d", code)
	}
	mk(t, filepath.Join(o, "x.mp4"), 1) // ambiguous
	if code := run([]string{"-q", o, n, out}, &buf, &buf); code != 1 {
		t.Errorf("ambiguous: exit %d", code)
	}
}

func TestFlagsAfterFolders(t *testing.T) {
	base := t.TempDir()
	o, n, out := filepath.Join(base, "o"), filepath.Join(base, "n"), filepath.Join(base, "out")
	mk(t, filepath.Join(o, "doc.txt"), 1000)
	mk(t, filepath.Join(n, "doc.bin"), 950)
	var buf bytes.Buffer
	if code := run([]string{o, n, out, "--ext", "txt,bin", "--threshold", "1", "-q"}, &buf, &buf); code != 0 {
		t.Fatalf("exit %d: %s", code, buf.String())
	}
	if _, err := os.Stat(filepath.Join(out, "doc.bin")); err != nil {
		t.Error("new file should win with 1% threshold")
	}
}

func TestNoArgsOpensTUIOnlyInTerminal(t *testing.T) {
	origInteractive, origStart := interactive, startTUI
	defer func() { interactive, startTUI = origInteractive, origStart }()
	var got *tui.Config
	startTUI = func(cfg tui.Config) error { got = &cfg; return nil }
	var buf bytes.Buffer

	interactive = func() bool { return false }
	if code := run(nil, &buf, &buf); code != 2 || got != nil {
		t.Errorf("non-terminal: exit %d, tui started %v", code, got != nil)
	}

	interactive = func() bool { return true }
	if code := run([]string{"--threshold", "0", "--include-missing"}, &buf, &buf); code != 0 || got == nil {
		t.Fatalf("exit %d", code)
	}
	if !got.ThresholdSet || got.Options.ThresholdPercent != 0 || !got.Options.IncludeMissing {
		t.Errorf("config %+v", got)
	}
	got = nil
	run(nil, &buf, &buf)
	if got == nil || got.ThresholdSet {
		t.Error("threshold should not count as set when not given")
	}
}

func TestWarningsPrintedEvenWhenQuiet(t *testing.T) {
	base := t.TempDir()
	o, n, out := filepath.Join(base, "o"), filepath.Join(base, "n"), filepath.Join(base, "out")
	mk(t, filepath.Join(o, "a.mkv"), 1000)
	os.MkdirAll(n, 0o755)
	if err := os.Symlink(filepath.Join(o, "a.mkv"), filepath.Join(n, "a.mkv")); err != nil {
		t.Skip(err)
	}
	var buf bytes.Buffer
	if code := run([]string{"-q", "-n", o, n, out}, &buf, &buf); code != 0 {
		t.Fatalf("exit %d", code)
	}
	s := buf.String()
	if !strings.Contains(s, "Warning (New)") || !strings.Contains(s, "Skipped (warnings):     1") {
		t.Errorf("output:\n%s", s)
	}
}

func TestVersion(t *testing.T) {
	orig := version
	defer func() { version = orig }()
	var buf bytes.Buffer
	version = "1.2.3"
	if code := run([]string{"--version"}, &buf, &buf); code != 0 || buf.String() != "filecompare 1.2.3\n" {
		t.Errorf("exit %d output %q", code, buf.String())
	}
	version = ""
	if currentVersion() == "" {
		t.Error("empty version")
	}
}
