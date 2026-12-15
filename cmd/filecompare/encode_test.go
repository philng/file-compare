package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/philng/file-compare/internal/fakeff"
	"github.com/philng/file-compare/internal/fftools"
)

// fakeFFmpeg is the fake ffmpeg/ffprobe (see internal/fakeff), built once.
var fakeFFmpeg string

func TestMain(m *testing.M) {
	os.Exit(fakeff.MainWithBuild(m.Run, &fakeFFmpeg))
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
var tiny = []string{"-min-size-mb", "0", "-lean-bpp", "0"}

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

	stdout.Reset()
	if code := run(append(append([]string{"encode", o, n, out}, tiny...), ff...), &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s\n%s", code, stderr.String(), stdout.String())
	}
	s := stdout.String()
	for _, want := range []string{"target VMAF 93", "CRF 30: VMAF 93.00 (worst 5%: 91.00)", "Encoded: CRF 30 (search), VMAF 93.0", "Encoded:        1", "Skipped:        1"} {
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
}

func TestEncodeToggleAndPresets(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want []string
		not  []string
	}{
		{"fixed crf turns search off", []string{"-crf", "27"}, []string{"-crf 27", "film-grain=8", "-preset 4"}, []string{"libvmaf"}},
		{"target 0 uses preset crf", []string{"-target-vmaf", "0"}, []string{"-crf 30"}, []string{"libvmaf"}},
		{"small preset", []string{"-preset", "small", "-crf", "30"}, []string{"-preset 4", "film-grain=8"}, []string{"libvmaf"}},
		{"override speed and grain", []string{"-preset", "small", "-speed", "8", "-film-grain", "0", "-crf", "30"}, []string{"-preset 8", "enable-variance-boost=1 "}, []string{"film-grain"}},
		{"search", nil, []string{"libvmaf", "-preset 4"}, nil},
		{"speed 6", []string{"-speed", "6", "-crf", "30"}, []string{"-preset 6"}, nil},
		{"keep real grain", []string{"-film-grain", "keep", "-crf", "30"}, []string{"enable-tf=0"}, []string{"film-grain="}},
		{"batch off", []string{"-batch=false"}, []string{"libvmaf"}, nil},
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

func TestComparePresetsCommand(t *testing.T) {
	base := t.TempDir()
	f := filepath.Join(base, "film.mkv")
	mk(t, f, 600000)
	ff, _ := fakeFF(t)
	var stdout, stderr bytes.Buffer
	if code := run(append([]string{"compare-presets", f, "-clips", filepath.Join(base, "clips")}, ff...), &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	s := stdout.String()
	for _, want := range []string{"File", "small", "strict", "VMAF", "Est. size", "Est. time", "vs small", "Total (1 files)", "Clips to watch"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
	// -presets chooses which to compare.
	stdout.Reset()
	if code := run(append([]string{"compare-presets", f, "-presets", "strict", "-clips", ""}, ff...), &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if s := stdout.String(); !strings.Contains(s, "strict") || strings.Contains(s, "small") {
		t.Errorf("-presets strict:\n%s", s)
	}
	for _, args := range [][]string{{"compare-presets"}, {"compare-presets", base, f}, {"compare-presets", filepath.Join(base, "nope.mkv")},
		{"compare-presets", "-presets", "small,tiny", f}, {"compare-presets", "-presets", "fast", f}, {"encode", "-preset", "fast", f, base}} {
		if code := run(args, &stdout, &stderr); code != 2 {
			t.Errorf("%v: exit %d", args, code)
		}
	}
}

func TestEncodeSkipsFilesThatWouldLose(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	mk(t, filepath.Join(o, "a.mkv"), 100000)
	ff, _ := fakeFF(t)
	t.Setenv(fakeff.EnvVMAFBase, "101") // VMAF 93 at CRF 16: 88% of the original, a 13.6% margin

	var stdout, stderr bytes.Buffer
	if code := run(append(append([]string{"encode", o, n}, tiny...), ff...), &stdout, &stderr); code != 0 {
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

func TestComparePresetsOnAFolder(t *testing.T) {
	base := t.TempDir()
	o := filepath.Join(base, "original")
	mk(t, filepath.Join(o, "show", "e1.mkv"), 100000)
	mk(t, filepath.Join(o, "show", "e2.mkv"), 101000)
	mk(t, filepath.Join(o, "show", "e3.mkv"), 102000)
	mk(t, filepath.Join(o, "film.mkv"), 900000)
	ff, log := fakeFF(t)
	var stdout, stderr bytes.Buffer
	if code := run(append([]string{"compare-presets", o, "-clips", ""}, ff...), &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s\n%s", code, stderr.String(), stdout.String())
	}
	s := stdout.String()
	for _, want := range []string{"2 batch group(s):", "3 files", "testing show/e2.mkv", "testing film.mkv",
		"Running each preset on samples of 2 file(s)", "Whole folder (" + o + ")", "4 files, 1.15 MB -> about"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
	for _, line := range strings.Split(log(), "\n") {
		if strings.Contains(line, " -ss ") && (strings.Contains(line, "show/e1.mkv") || strings.Contains(line, "show/e3.mkv")) {
			t.Errorf("tested a file that wasn't picked: %s", line)
		}
	}

	stdout.Reset()
	if code := run(append([]string{"compare-presets", o, "-clips", "", "-per-group", "2"}, ff...), &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if s := stdout.String(); !strings.Contains(s, "testing show/e1.mkv, show/e3.mkv") || !strings.Contains(s, "samples of 3 file(s)") {
		t.Errorf("two per group:\n%s", s)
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
	if code := run([]string{"compare-presets", "-ffmpeg", missing, "-ffprobe", missing, filepath.Join(o, "a.mp4")}, &stdout, &stderr); code != 1 {
		t.Fatalf("compare-presets exit %d: %s", code, stderr.String())
	}
	if !strings.Contains(stderr.String(), "needs an ffmpeg") {
		t.Errorf("compare-presets gives no hint:\n%s", stderr.String())
	}
}
