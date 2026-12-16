package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/philng/file-compare/internal/fakeff"
)

func TestABTestCommand(t *testing.T) {
	base := t.TempDir()
	src := filepath.Join(base, "Movie.mkv")
	mk(t, src, 200000)
	ff, log := fakeFF(t)
	t.Setenv(fakeff.EnvDuration, "600")

	var stdout, stderr bytes.Buffer
	if code := run(append([]string{"ab-test", src, "-start", "1:30", "-length", "20", "-defaults"}, ff...), &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s\n%s", code, stderr.String(), stdout.String())
	}
	s := stdout.String()
	out := filepath.Join(base, "Movie-ab-test-1-30")
	for _, want := range []string{"Clip: " + src + " from 1:30, 0:20 long", "Base settings: target VMAF 93, speed 4, film grain 8",
		"[1/5] current: your current settings", "[4/5] higher-vmaf", "[5/5] tf-off-ac-bias", "Done: CRF", "vs base",
		"Original clip: " + filepath.Join(out, "0-original.mkv"),
		`video-compare "` + filepath.Join(out, "current.mkv") + `" "` + filepath.Join(out, "tf-off.mkv") + `"`} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q in:\n%s", want, s)
		}
	}
	for _, f := range []string{"0-original.mkv", "current.mkv", "tf-off.mkv", "ac-bias.mkv", "higher-vmaf.mkv", "tf-off-ac-bias.mkv", "ab-test.csv"} {
		if _, err := os.Stat(filepath.Join(out, f)); err != nil {
			t.Error(err)
		}
	}
	if !strings.Contains(log(), "-ss 90.000") {
		t.Error("clip not cut at 1:30")
	}

	// Chosen variants, speed and folder.
	stdout.Reset()
	out2 := filepath.Join(base, "two")
	if code := run(append([]string{"ab-test", "-start", "10", "-variants", "current,tf-off-ac-bias", "-speed", "6", "-out", out2, "-q", "-defaults", src}, ff...), &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if s := stdout.String(); strings.Contains(s, "[1/2]") || !strings.Contains(s, "tf-off-ac-bias") {
		t.Errorf("quiet output:\n%s", s)
	}
	if !strings.Contains(log(), "enable-tf=0:ac-bias=1.0") || !strings.Contains(log(), "-preset 6") {
		t.Error("variant or speed not passed to ffmpeg")
	}
}

func TestABTestCommandErrors(t *testing.T) {
	base := t.TempDir()
	src := filepath.Join(base, "m.mkv")
	mk(t, src, 1000)
	ff, _ := fakeFF(t)
	for _, c := range []struct {
		args []string
		want string
	}{
		{[]string{"ab-test", src}, "Usage"},
		{[]string{"ab-test", "-start", "x", src}, "-start"},
		{[]string{"ab-test", "-start", "5", "-length", "0", src}, "-length"},
		{[]string{"ab-test", "-start", "5", "-variants", "nope", src}, "unknown variant"},
		{[]string{"ab-test", "-start", "5", "-film-grain", "99", src}, "film grain"},
	} {
		var stdout, stderr bytes.Buffer
		if code := run(append(c.args, ff...), &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), c.want) {
			t.Errorf("%v: exit %d: %s", c.args, code, stderr.String())
		}
	}
	// Past the end of the video: the test can't run.
	t.Setenv(fakeff.EnvDuration, "60")
	var stdout, stderr bytes.Buffer
	if code := run(append([]string{"ab-test", "-start", "2:00", "-defaults", src}, ff...), &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "only 1:00 long") {
		t.Errorf("past the end: exit %d: %s", code, stderr.String())
	}
}
