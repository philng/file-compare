package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/philng/file-compare/engine"
	"github.com/philng/file-compare/internal/fakeff"
	"github.com/philng/file-compare/internal/fftools"
	"github.com/philng/file-compare/internal/settings"
)

// fakeFFmpeg is the fake ffmpeg/ffprobe (see internal/fakeff), built once.
var fakeFFmpeg string

func TestMain(m *testing.M) {
	// Keep the app's saved settings of whoever runs the tests out of them.
	dir, err := os.MkdirTemp("", "filecompare-config-")
	if err != nil {
		panic(err)
	}
	os.Setenv("FILECOMPARE_CONFIG_DIR", dir)
	code := fakeff.MainWithBuild(m.Run, &fakeFFmpeg)
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

func fakeFF(t *testing.T) (args []string, log func() string) {
	t.Helper()
	exe := fakeFFmpeg
	logPath := filepath.Join(t.TempDir(), "ff.log")
	t.Setenv(fakeff.EnvEnable, "1")
	t.Setenv(fakeff.EnvLog, logPath)
	return []string{"-ffmpeg", exe, "-ffprobe", exe}, func() string {
		b, _ := os.ReadFile(logPath)
		return strings.ReplaceAll(string(b), "\x1f", " ")
	}
}

// tiny turns off the skips for small and lean files, as the test files
// are tiny.
// tiny also keeps the scores the fake gives around the target itself and
// the 4 samples most tests count; the margin and the defaults have their
// own tests.
var tiny = []string{"-min-size-mb", "0", "-lean-bpp", "0", "-search-aim", "0", "-samples", "4"}

func TestEncodeCommand(t *testing.T) {
	base := t.TempDir()
	o, n, out := filepath.Join(base, "o"), filepath.Join(base, "n"), filepath.Join(base, "out")
	mk(t, filepath.Join(o, "a.mp4"), 100000)
	mk(t, filepath.Join(o, "done.mkv"), 1000)
	mk(t, filepath.Join(out, "done.mkv"), 500)
	ff, log := fakeFF(t)
	t.Setenv(fakeff.EnvVMAFBase, "108") // VMAF 93 at CRF 30

	var stdout, stderr bytes.Buffer
	if code := run(append(append([]string{"encode", o, n, out, "-n"}, tiny...), ff...), &stdout, &stderr); code != 0 {
		t.Fatalf("dry run exit %d: %s", code, stderr.String())
	}
	if s := stdout.String(); !strings.Contains(s, "Would encode") || !strings.Contains(s, "Would encode:   1") || !strings.Contains(s, "Already done") {
		t.Errorf("dry run output: %s", s)
	}
	if log() != "" {
		t.Error("dry run ran ffmpeg")
	}
	if r, _ := filepath.Glob(filepath.Join(n, "filecompare-encode-*")); len(r) != 0 || strings.Contains(stdout.String(), "Report:") {
		t.Errorf("dry run wrote a report: %v", r)
	}
	if _, err := os.Stat(filepath.Join(n, engine.DashboardFile)); err == nil || strings.Contains(stdout.String(), "Dashboard:") {
		t.Error("dry run wrote the dashboard")
	}

	stdout.Reset()
	if code := run(append(append([]string{"encode", o, n, out}, tiny...), ff...), &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s\n%s", code, stderr.String(), stdout.String())
	}
	s := stdout.String()
	for _, want := range []string{"target VMAF 93", "CRF  speed    VMAF  worst 5%", " 30      4   93.00     91.00", "→  30      4   93.00", "Encoded: CRF 30 (search), VMAF 93.0", "checked on every 11th frame: VMAF 93.00, worst 5% 91.00", "Encoded:        1", "Skipped:        1"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
	if _, err := os.Stat(filepath.Join(n, "a.mkv")); err != nil {
		t.Error("not encoded")
	}
	reports, _ := filepath.Glob(filepath.Join(n, "filecompare-encode-*"))
	if len(reports) != 3 || !strings.Contains(s, "Report:         "+filepath.Join(n, "filecompare-encode-")) ||
		!strings.Contains(s, "Log:            "+filepath.Join(n, "filecompare-encode-")) {
		t.Errorf("reports %v in:\n%s", reports, s)
	}
	// The run's telemetry is recorded and the dashboard rebuilt from it.
	dash := filepath.Join(n, engine.DashboardFile)
	if !strings.Contains(s, "Dashboard:      "+dash) {
		t.Errorf("no dashboard line in:\n%s", s)
	}
	// Before the files, it says how to watch the run live.
	if live := "Live dashboard: filecompare dashboard --serve " + engine.ShellArg(n) + "\n"; !strings.Contains(s, live) || strings.Index(s, live) > strings.Index(s, "Encoded:") {
		t.Errorf("no live dashboard line before the summary in:\n%s", s)
	}
	page, err := os.ReadFile(dash)
	if err != nil || !strings.Contains(string(page), "Where the time goes") {
		t.Errorf("dashboard: %v", err)
	}
	if recs, err := engine.ReadTelemetry(n); err != nil || len(recs) == 0 {
		t.Errorf("telemetry: %d records, %v", len(recs), err)
	}
}

func TestDashboardCommand(t *testing.T) {
	var stdout, stderr bytes.Buffer
	if code := run([]string{"dashboard"}, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "Usage: filecompare dashboard [--serve [--addr HOST:PORT] [--allow-control]] NEW") {
		t.Errorf("no folder: exit %d, %s", code, stderr.String())
	}
	dir := t.TempDir()
	stderr.Reset()
	if code := run([]string{"dashboard", filepath.Join(dir, "missing")}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "is not a folder") {
		t.Errorf("missing folder: exit %d, %s", code, stderr.String())
	}
	if code := run([]string{"dashboard", dir}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	path := filepath.Join(dir, engine.DashboardFile)
	if !strings.Contains(stdout.String(), "Dashboard: "+path) {
		t.Errorf("output %q", stdout.String())
	}
	if b, err := os.ReadFile(path); err != nil || !strings.Contains(string(b), "No telemetry yet") {
		t.Errorf("dashboard: %v", err)
	}
}

func TestEncodeToggleAndPresets(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want []string
		not  []string
	}{
		{"fixed crf turns search off", []string{"-crf", "27"}, []string{"-crf 27", "enable-variance-boost=1:film-grain=8", "-preset 4"}, []string{"libvmaf", "enable-tf"}},
		{"target 0 uses preset crf", []string{"-target-vmaf", "0"}, []string{"-crf 30"}, []string{"libvmaf"}},
		{"small preset", []string{"-preset", "small", "-crf", "30"}, []string{"-preset 4", "film-grain=8"}, []string{"libvmaf"}},
		{"override speed and grain", []string{"-preset", "small", "-speed", "8", "-film-grain", "0", "-crf", "30"}, []string{"-preset 8", "enable-variance-boost=1 "}, []string{"film-grain", "enable-tf"}},
		{"search", nil, []string{"libvmaf", "-preset 4"}, nil},
		{"speed 6", []string{"-speed", "6", "-crf", "30"}, []string{"-preset 6"}, nil},
		{"keep real grain", []string{"-film-grain", "keep", "-crf", "30"}, []string{"enable-tf=0"}, []string{"film-grain="}},
		{"batch off", []string{"-batch=false"}, []string{"libvmaf"}, nil},
		{"temporal filtering off", []string{"-temporal-filter=false", "-crf", "30"}, []string{"enable-variance-boost=1:enable-tf=0:film-grain=8"}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			base := t.TempDir()
			o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
			mk(t, filepath.Join(o, "a.mkv"), 100000)
			ff, log := fakeFF(t)
			var stdout, stderr bytes.Buffer
			args := append(append(append([]string{"encode", "-q"}, tiny...), tc.args...), append(ff, o, n)...)
			if code := run(args, &stdout, &stderr); code != 0 {
				t.Fatalf("exit %d: %s", code, stderr.String())
			}
			l := log()
			for _, w := range tc.want {
				if !strings.Contains(l, w) {
					t.Errorf("missing %q", w)
				}
			}
			for _, w := range tc.not {
				if strings.Contains(l, w) {
					t.Errorf("unexpected %q", w)
				}
			}
		})
	}
}

func TestEncodeBadArgs(t *testing.T) {
	base := t.TempDir()
	o := filepath.Join(base, "o")
	mk(t, filepath.Join(o, "a.mkv"), 10)
	for _, args := range [][]string{
		{"encode", o},
		{"encode", "-crf", "25", "-target-vmaf", "95", o, filepath.Join(base, "n")},
		{"encode", "-preset", "tiny", o, filepath.Join(base, "n")},
		{"encode", "-film-grain", "lots", o, filepath.Join(base, "n")},
		{"encode", o, o},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(args, &stdout, &stderr); code != 2 {
			t.Errorf("%v: exit %d", args, code)
		}
	}
}

func TestEncodeFailureExitCode(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	mk(t, filepath.Join(o, "a.mkv"), 1000)
	ff, _ := fakeFF(t)
	t.Setenv(fakeff.EnvFail, "1")
	var stdout, stderr bytes.Buffer
	if code := run(append(append([]string{"encode", "-crf", "30", o, n}, tiny...), ff...), &stdout, &stderr); code != 1 {
		t.Errorf("exit %d", code)
	}
	if !strings.Contains(stdout.String(), "Failed: ffmpeg failed") {
		t.Errorf("output: %s", stdout.String())
	}
	t.Setenv(fakeff.EnvFail, "")
	t.Setenv(fakeff.EnvNoSVT, "1")
	stdout.Reset()
	if code := run(append(append([]string{"encode", "-crf", "30", o, n}, tiny...), ff...), &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "libsvtav1") {
		t.Errorf("exit %d: %s", code, stderr.String())
	}
}

// compare-presets and the fast preset are gone, with a hint.
func TestRemovedCommandsAndPresets(t *testing.T) {
	base := t.TempDir()
	var stdout, stderr bytes.Buffer
	for _, args := range [][]string{{"compare-presets", base}, {"encode", "-preset", "fast", base, base},
		{"encode", "-max-vmaf-drop", "1", base, base}, {"encode", "-knee-percent", "5", base, base}} {
		stderr.Reset()
		if code := run(args, &stdout, &stderr); code != 2 {
			t.Errorf("%v: exit %d", args, code)
		}
	}
	if code := run([]string{"encode", "-preset", "fast", base, base}, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "removed") {
		t.Errorf("fast: %d %s", code, stderr.String())
	}
}

func TestEncodeSkipsFilesThatWouldLose(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	mk(t, filepath.Join(o, "a.mkv"), 100000)
	ff, _ := fakeFF(t)
	t.Setenv(fakeff.EnvVMAFBase, "101") // VMAF 93 at CRF 16: 88% of the original, a 13.6% margin

	// Close enough off: coming down from the 1080p start (37), it would
	// stop at 15 (VMAF 93.5), and this is about the size at 16.
	var stdout, stderr bytes.Buffer
	if code := run(append(append([]string{"encode", "-close-enough-vmaf", "0", o, n}, tiny...), ff...), &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	s := stdout.String()
	for _, want := range []string{"re-checking CRF 16 with 3 more samples", "Skipped: Not worth encoding", "15% threshold", "Skipped:        1  (1 not worth encoding)"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}

	// A lower threshold, or -always-encode, encodes it.
	for _, extra := range [][]string{{"-threshold", "10"}, {"-always-encode"}} {
		_ = os.RemoveAll(n)
		stdout.Reset()
		if code := run(append(append(append([]string{"encode", o, n}, tiny...), extra...), ff...), &stdout, &stderr); code != 0 {
			t.Fatalf("%v: exit %d: %s", extra, code, stderr.String())
		}
		if s := stdout.String(); !strings.Contains(s, "Encoded:        1") || strings.Contains(s, "re-checking") {
			t.Errorf("%v:\n%s", extra, s)
		}
	}
}

// -estimate tests one file per batch group in the dry run and scales it
// to the folder; -clips also saves clips to watch.
func TestEncodeEstimate(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "original"), filepath.Join(base, "new")
	mk(t, filepath.Join(o, "show", "e1.mkv"), 100000)
	mk(t, filepath.Join(o, "show", "e2.mkv"), 101000)
	mk(t, filepath.Join(o, "show", "e3.mkv"), 102000)
	mk(t, filepath.Join(o, "film.mkv"), 900000)
	ff, log := fakeFF(t)
	t.Setenv(fakeff.EnvVMAFBase, "108") // VMAF 93 at CRF 30
	var stdout, stderr bytes.Buffer
	if code := run(append(append([]string{"encode", o, n, "-estimate"}, tiny...), ff...), &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s\n%s", code, stderr.String(), stdout.String())
	}
	s := stdout.String()
	for _, want := range []string{"DRY RUN", "[1/2] film.mkv", "[2/2] show/e2.mkv", "CRF  speed    VMAF  worst 5%", "→  30      4   93.00",
		"Would encode",
		"Estimate for the whole folder, from 2 tested file(s)", "Encode  4 files  1.15 MB -> about", "of encoding", "time/run  file", "  show/e2.mkv",
		"Per file: estimated encoding time and AV1 size"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
	// Every file to encode has its own estimated time, not only the
	// tested ones.
	perFile := regexp.MustCompile(`(?m)^  +(<1 min|~[0-9hm ]+(min|m))  +[0-9.]+ [KMG]?B  +[0-9.]+ [KMG]?B  (\S+\.mkv)$`)
	var files []string
	for _, m := range perFile.FindAllStringSubmatch(s, -1) {
		files = append(files, m[3])
	}
	if strings.Join(files, " ") != "film.mkv show/e1.mkv show/e2.mkv show/e3.mkv" {
		t.Errorf("per-file times for %q in:\n%s", files, s)
	}
	for _, line := range strings.Split(log(), "\n") {
		if strings.Contains(line, "-map_chapters") {
			t.Errorf("estimate encoded a file: %s", line)
		}
		if strings.Contains(line, " -ss ") && (strings.Contains(line, filepath.Join("show", "e1.mkv")) || strings.Contains(line, filepath.Join("show", "e3.mkv"))) {
			t.Errorf("tested a file that wasn't picked: %s", line)
		}
	}
	if strings.Contains(s, "Clips to watch") {
		t.Error("clips saved without -clips")
	}

	stdout.Reset()
	if code := run(append(append([]string{"encode", o, n, "-clips"}, tiny...), ff...), &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if s := stdout.String(); !strings.Contains(s, "Clips to watch (4): "+filepath.Join(n, "filecompare-clips")) {
		t.Errorf("-clips:\n%s", s)
	}
	if c, _ := filepath.Glob(filepath.Join(n, "filecompare-clips", "*-av1.mkv")); len(c) != 2 {
		t.Errorf("clips %v", c)
	}
}

// copyExe copies src to dst with mode 0755.
func copyExe(t *testing.T, src, dst string) {
	t.Helper()
	b, err := os.ReadFile(src)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(dst, b, 0o755); err != nil {
		t.Fatal(err)
	}
}

func TestEncodeUsesInstalledFFmpeg(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	mk(t, filepath.Join(o, "a.mp4"), 100000)
	_, log := fakeFF(t) // turns the fake on; no -ffmpeg flags given
	data := filepath.Join(base, "data")
	t.Setenv(fftools.EnvDataDir, data)
	dir := filepath.Join(data, "ffmpeg", "test-build")
	copyExe(t, fakeFFmpeg, filepath.Join(dir, fftools.Exe("ffmpeg")))
	copyExe(t, fakeFFmpeg, filepath.Join(dir, fftools.Exe("ffprobe")))
	if err := os.WriteFile(filepath.Join(data, "ffmpeg", "installed"), []byte("test-build"), 0o644); err != nil {
		t.Fatal(err)
	}
	var stdout, stderr bytes.Buffer
	if code := run(append([]string{"encode", o, n}, tiny...), &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s\n%s", code, stderr.String(), stdout.String())
	}
	if !strings.Contains(stdout.String(), "Encoded:        1") || log() == "" {
		t.Errorf("installed ffmpeg not used:\n%s", stdout.String())
	}
}

func TestEncodeExplainsMissingFFmpeg(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	mk(t, filepath.Join(o, "a.mp4"), 100000)
	missing := filepath.Join(base, "no-ffmpeg")
	var stdout, stderr bytes.Buffer
	if code := run([]string{"encode", o, n, "-ffmpeg", missing, "-ffprobe", missing}, &stdout, &stderr); code != 1 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	for _, want := range []string{"ffprobe not found", "Used the ffmpeg you chose.", "needs an ffmpeg"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("missing %q in:\n%s", want, stderr.String())
		}
	}

	stderr.Reset()
	if code := run([]string{"encode", "-estimate", o, n, "-ffmpeg", missing, "-ffprobe", missing}, &stdout, &stderr); code != 1 {
		t.Fatalf("estimate exit %d: %s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "needs an ffmpeg") {
		t.Errorf("estimate gives no hint:\n%s", stderr.String())
	}
}

// On a terminal the search table and the estimate are coloured, unless
// NO_COLOR is set; piped output stays plain.
func TestEstimateColours(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	mk(t, filepath.Join(o, "a.mkv"), 100000)
	ff, _ := fakeFF(t)
	orig, origColor := interactive, enableColor
	defer func() { interactive, enableColor = orig, origColor }()
	// The tests' output is never a console; on Windows it would refuse
	// colours, so stand in for one that takes them.
	enableColor = func() bool { return true }
	for _, tc := range []struct {
		terminal bool
		noColor  string
		want     bool
	}{{false, "", false}, {true, "", true}, {true, "1", false}} {
		interactive = func() bool { return tc.terminal }
		t.Setenv("NO_COLOR", tc.noColor)
		_ = os.RemoveAll(n)
		var stdout, stderr bytes.Buffer
		if code := run(append(append([]string{"encode", o, n, "-estimate"}, tiny...), ff...), &stdout, &stderr); code != 0 {
			t.Fatalf("exit %d: %s", code, stderr.String())
		}
		if got := strings.Contains(stdout.String(), "\x1b["+"1m"); got != tc.want {
			t.Errorf("terminal %v, NO_COLOR %q: coloured %v", tc.terminal, tc.noColor, got)
		}
	}
}

// Encodes and estimates log each file's search table and result to a
// search log beside the reports; the run log has each search's pick.
func TestSearchLog(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	mk(t, filepath.Join(o, "a.mkv"), 100000)
	ff, _ := fakeFF(t)
	t.Setenv(fakeff.EnvVMAFBase, "108") // VMAF 93 at CRF 30
	for _, args := range [][]string{{"-estimate"}, nil} {
		var stdout, stderr bytes.Buffer
		if code := run(append(append(append([]string{"encode", o, n}, args...), tiny...), ff...), &stdout, &stderr); code != 0 {
			t.Fatalf("%v: exit %d: %s", args, code, stderr.String())
		}
		logs, _ := filepath.Glob(filepath.Join(n, "filecompare-search-*.log"))
		if len(logs) == 0 || !strings.Contains(stdout.String(), "Search log:     "+logs[len(logs)-1]) {
			t.Fatalf("%v: logs %v in:\n%s", args, logs, stdout.String())
		}
		b, _ := os.ReadFile(logs[len(logs)-1])
		what := map[bool]string{true: "Estimate searches", false: "Encode searches"}[args != nil]
		result := map[bool]string{true: "Would encode: CRF 30 (search), speed 4, VMAF 93.00, about", false: "Encoded: CRF 30 (search), speed 4"}[args != nil]
		for _, want := range []string{what, "[1/1] a.mkv", "CRF  speed    VMAF  worst 5%", "✓ pass", "→  30      4   93.00", result} {
			if !strings.Contains(string(b), want) {
				t.Errorf("%v: log lacks %q:\n%s", args, want, b)
			}
		}
		if args != nil {
			_ = os.Remove(filepath.Join(n, engine.CacheFile)) // search again in the encode
			time.Sleep(1100 * time.Millisecond)               // a new log name
		}
	}
	jsonl, _ := filepath.Glob(filepath.Join(n, "filecompare-encode-*.jsonl"))
	if b, _ := os.ReadFile(jsonl[0]); !strings.Contains(string(b), `"search"`) || !strings.Contains(string(b), "Picked CRF 30 at speed 4") {
		t.Errorf("run log:\n%s", b)
	}
	// Comparisons ignore the search logs.
	if !engine.IsReportFile("filecompare-search-20261215-010203.log") {
		t.Error("search log not ignored")
	}
}

// The quality check of finished encodes: a file that falls short is
// redone at a lower CRF, flagged in the summary when no redo helps, and
// the check is turned off with -check-every 0.
func TestEncodeQualityCheck(t *testing.T) {
	for _, tc := range []struct {
		args       []string
		drop       string
		want, lack []string
	}{
		{nil, "2", []string{"↳ CRF 30 fell short on the whole file (VMAF 91.00", "Redo 1: CRF 30 scored VMAF 91.00", "Redone:         1"}, []string{"SHORT OF THE TARGET", "Short in check"}},
		{nil, "40", []string{"checked on every 11th frame: VMAF 53.00", "SHORT OF THE TARGET", "Short in check: 1"}, []string{"Redone:"}},
		{[]string{"-check-every", "0"}, "2", nil, []string{"checked on", "Short in check"}},
		{[]string{"-check-every", "1"}, "0", []string{"checked on every frame: VMAF 93.00"}, []string{"Short in check"}},
	} {
		base := t.TempDir()
		o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
		mk(t, filepath.Join(o, "a.mkv"), 100000)
		ff, _ := fakeFF(t)
		t.Setenv(fakeff.EnvVMAFBase, "108") // VMAF 93 at CRF 30
		t.Setenv(fakeff.EnvFullVMAFDrop, tc.drop)
		var stdout, stderr bytes.Buffer
		if code := run(append(append(append([]string{"encode", o, n}, tc.args...), tiny...), ff...), &stdout, &stderr); code != 0 {
			t.Fatalf("%v: exit %d: %s", tc.args, code, stderr.String())
		}
		s := stdout.String()
		for _, w := range tc.want {
			if !strings.Contains(s, w) {
				t.Errorf("%v: missing %q in:\n%s", tc.args, w, s)
			}
		}
		for _, w := range tc.lack {
			if strings.Contains(s, w) {
				t.Errorf("%v: unexpected %q in:\n%s", tc.args, w, s)
			}
		}
	}
}

// -check-v1 has the quality check score VMAF v1 too; it doesn't otherwise.
func TestEncodeCheckV1(t *testing.T) {
	for _, on := range []bool{false, true} {
		base := t.TempDir()
		o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
		mk(t, filepath.Join(o, "a.mkv"), 100000)
		ff, _ := fakeFF(t)
		args := append(append([]string{"encode", o, n, fmt.Sprintf("-check-v1=%v", on)}, tiny...), ff...)
		var stdout, stderr bytes.Buffer
		if code := run(args, &stdout, &stderr); code != 0 {
			t.Fatalf("exit %d: %s", code, stderr.String())
		}
		log, err := os.ReadFile(filepath.Join(n, engine.TelemetryFile))
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(string(log), "check_vmaf_v1"); got != on {
			t.Errorf("-check-v1=%v: v1 recorded %v", on, got)
		}
	}
}

// saveSettings saves the app's settings for one test.
func saveSettings(t *testing.T, v settings.Settings) {
	t.Helper()
	t.Setenv("FILECOMPARE_CONFIG_DIR", t.TempDir())
	if err := settings.DefaultStore().Save(v); err != nil {
		t.Fatal(err)
	}
}

// The command line starts from the settings saved in the app; flags
// override them and -defaults ignores them.
func TestEncodeUsesSavedSettings(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	mk(t, filepath.Join(o, "a.mkv"), 100000)
	ff, _ := fakeFF(t)
	var v settings.Settings
	tuned := engine.DefaultEncodeOptions()
	tuned.TargetVMAF, tuned.FilmGrain, tuned.CheckEvery, tuned.ThresholdPercent = 94.5, 12, 3, 20
	v.SetEncode(engine.PresetSmall, tuned)
	v.ThresholdPercent = 20
	saveSettings(t, v)
	for _, tc := range []struct {
		args       []string
		want, lack []string
	}{
		{nil, []string{"target VMAF 94.5", "film grain 12", "every 3rd frame", "Using the settings saved in the app"}, nil},
		{[]string{"-film-grain", "4"}, []string{"target VMAF 94.5", "film grain 4"}, nil},
		{[]string{"-defaults"}, []string{"target VMAF 93,", "film grain 8"}, []string{"Using the settings saved"}},
		{[]string{"-preset", "strict"}, []string{"target VMAF 94,", "film grain 8"}, nil},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(append(append(append([]string{"encode", o, n, "-n"}, tc.args...), tiny...), ff...), &stdout, &stderr); code != 0 {
			t.Fatalf("%v: exit %d: %s", tc.args, code, stderr.String())
		}
		s := stdout.String()
		for _, w := range tc.want {
			if !strings.Contains(s, w) {
				t.Errorf("%v: missing %q in:\n%s", tc.args, w, s)
			}
		}
		for _, w := range tc.lack {
			if strings.Contains(s, w) {
				t.Errorf("%v: unexpected %q in:\n%s", tc.args, w, s)
			}
		}
	}
}

// Comparing uses the saved threshold and include-missing too.
func TestCompareUsesSavedSettings(t *testing.T) {
	base := t.TempDir()
	o, n, out := filepath.Join(base, "o"), filepath.Join(base, "n"), filepath.Join(base, "out")
	mk(t, filepath.Join(o, "a.mkv"), 1000)
	mk(t, filepath.Join(n, "a.mkv"), 950) // the original is 5.3% larger
	saveSettings(t, settings.Settings{ThresholdPercent: 5})
	var stdout, stderr bytes.Buffer
	if code := run([]string{o, n, out, "-n"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if s := stdout.String(); !strings.Contains(s, "within 5% of the AV1 size") || !strings.Contains(s, "Using the settings saved") ||
		!strings.Contains(s, "Would move:             1") {
		t.Errorf("saved threshold not used:\n%s", s)
	}
	stdout.Reset()
	if code := run([]string{o, n, out, "-n", "-threshold", "15"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if s := stdout.String(); strings.Contains(s, "Using the settings saved") {
		t.Errorf("flag didn't override:\n%s", s)
	}
}

// Samples are capped at a share of the running time; -max-sample-share
// changes it, 0 turns it off.
func TestEncodeMaxSampleShare(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{nil, "-t 10.000"}, // 2 × 10 s by default: under the cap
		// With 4 × 20 s, the fake's 10 minutes: 12% is 4 × 18 s.
		{[]string{"-samples", "4", "-sample-seconds", "20"}, "-t 18.000"},
		{[]string{"-samples", "4", "-sample-seconds", "20", "-max-sample-share", "0"}, "-t 20.000"},
		{[]string{"-samples", "4", "-sample-seconds", "20", "-max-sample-share", "0.1"}, "-t 15.000"},
	} {
		base := t.TempDir()
		o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
		mk(t, filepath.Join(o, "a.mp4"), 100000)
		ff, log := fakeFF(t)
		var stdout, stderr bytes.Buffer
		args := append(append(append([]string{"encode", o, n}, tiny...), ff...), tc.args...)
		if code := run(args, &stdout, &stderr); code != 0 {
			t.Fatalf("%v: exit %d: %s", tc.args, code, stderr.String())
		}
		if l := log(); !strings.Contains(l, tc.want) {
			t.Errorf("%v: no %q in the ffmpeg runs", tc.args, tc.want)
		}
	}
	var stdout, stderr bytes.Buffer
	if code := run([]string{"encode", "-max-sample-share", "2", t.TempDir(), t.TempDir()}, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "share of the running time") {
		t.Errorf("share 2: exit %d, %s", code, stderr.String())
	}
}

// -only encodes just the files it names, also through the queue.
func TestEncodeOnly(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	for _, f := range []string{"a.mp4", "b, c.mp4", "d.mp4"} {
		mk(t, filepath.Join(o, f), 100000)
	}
	ff, _ := fakeFF(t)
	args := func(cmd ...string) []string {
		return append(append(append(cmd, o, n, "--only", "a.mp4", "--only", "b, c.mp4", "--only", "typo*"), tiny...), ff...)
	}
	var stdout, stderr bytes.Buffer
	if code := run(append(args("encode"), "-n"), &stdout, &stderr); code != 0 {
		t.Fatalf("dry run exit %d: %s", code, stderr.String())
	}
	if s := stdout.String(); !strings.Contains(s, "Would encode:   2") || strings.Contains(s, "d.mp4") || !strings.Contains(s, "typo*  No video in Original matches") {
		t.Errorf("dry run:\n%s", s)
	}
	if code := run(args("encode"), &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	for f, want := range map[string]bool{"a.mkv": true, "b, c.mkv": true, "d.mkv": false} {
		if _, err := os.Stat(filepath.Join(n, f)); (err == nil) != want {
			t.Errorf("%s encoded: %v", f, err == nil)
		}
	}
	if code := run([]string{"encode", o, n, "--only", "typo"}, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "typo") {
		t.Errorf("nothing picked: exit %d, %s", code, stderr.String())
	}

	t.Setenv("FILECOMPARE_CONFIG_DIR", t.TempDir())
	stdout.Reset()
	if code := run(args("queue", "add"), &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "only 3 picks: a.mp4, b, c.mp4, typo*") {
		t.Errorf("queue add: exit %d\n%s%s", code, stdout.String(), stderr.String())
	}
}
