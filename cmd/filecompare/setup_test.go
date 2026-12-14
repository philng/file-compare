package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/philng/file-compare/internal/fakeff"
	"github.com/philng/file-compare/internal/fftools"
)

// fakeBuild serves a zip holding the fake ffmpeg as ffmpeg and ffprobe,
// and points setup-ffmpeg at it.
func fakeBuild(t *testing.T) {
	t.Helper()
	exe, err := os.ReadFile(fakeFFmpeg)
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, name := range []string{"bin/" + fftools.Exe("ffmpeg"), "bin/" + fftools.Exe("ffprobe"), "LICENSE.txt"} {
		w, err := zw.Create("build/" + name)
		if err != nil {
			t.Fatal(err)
		}
		_, _ = w.Write(exe)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	data := buf.Bytes()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = w.Write(data) }))
	t.Cleanup(srv.Close)
	sum := sha256.Sum256(data)
	pinOverride = &fftools.Pin{Name: "test-build", Builder: "the tests", Archives: []fftools.Archive{
		{URL: srv.URL + "/test-build.zip", SHA256: hex.EncodeToString(sum[:]), Format: "zip"}}}
	t.Cleanup(func() { pinOverride = nil })
	t.Setenv(fftools.EnvDataDir, t.TempDir())
	t.Setenv(fakeff.EnvEnable, "1")
}

func TestSetupFFmpeg(t *testing.T) {
	fakeBuild(t)
	var stdout, stderr bytes.Buffer
	if code := run([]string{"setup-ffmpeg"}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s\n%s", code, stderr.String(), stdout.String())
	}
	if !strings.Contains(stdout.String(), "Installed and checked") || !strings.Contains(stdout.String(), "not on your PATH") {
		t.Errorf("output:\n%s", stdout.String())
	}
	tools, name, ok := fftools.Managed()
	if !ok || name != "test-build" {
		t.Fatalf("not installed: %q %v", name, ok)
	}

	stdout.Reset()
	if code := run([]string{"setup-ffmpeg", "--status"}, &stdout, &stderr); code != 0 {
		t.Fatalf("status exit %d:\n%s", code, stdout.String())
	}
	for _, want := range []string{"the copy installed by filecompare setup-ffmpeg", tools.FFmpeg, "ffmpeg version fakeff", "ready"} {
		if !strings.Contains(stdout.String(), want) {
			t.Errorf("status lacks %q:\n%s", want, stdout.String())
		}
	}

	stdout.Reset()
	if code := run([]string{"setup-ffmpeg"}, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "Already installed") {
		t.Errorf("second run exit %d:\n%s", code, stdout.String())
	}

	// An encode with no -ffmpeg uses it.
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	mk(t, filepath.Join(o, "a.mp4"), 100000)
	stdout.Reset()
	if code := run(append([]string{"encode", o, n}, tiny...), &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "Encoded:        1") {
		t.Errorf("encode exit %d: %s\n%s", code, stderr.String(), stdout.String())
	}

	stdout.Reset()
	if code := run([]string{"setup-ffmpeg", "--remove"}, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "ffmpeg on your PATH will be used") {
		t.Errorf("remove exit %d:\n%s", code, stdout.String())
	}
	if _, _, ok := fftools.Managed(); ok {
		t.Error("still installed after --remove")
	}
}

func TestSetupFFmpegRejectsBadBuilds(t *testing.T) {
	fakeBuild(t)
	good := *pinOverride

	pinOverride.Archives = []fftools.Archive{good.Archives[0]}
	pinOverride.Archives[0].SHA256 = strings.Repeat("0", 64)
	var stdout, stderr bytes.Buffer
	if code := run([]string{"setup-ffmpeg"}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "not the expected file") {
		t.Errorf("checksum: exit %d: %s", code, stderr.String())
	}

	*pinOverride = good
	t.Setenv(fakeff.EnvNoVMAF, "1")
	stderr.Reset()
	if code := run([]string{"setup-ffmpeg"}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "libvmaf") {
		t.Errorf("no VMAF: exit %d: %s", code, stderr.String())
	}
	if _, _, ok := fftools.Managed(); ok {
		t.Error("a build without VMAF was installed")
	}
}

func TestSetupFFmpegFromFile(t *testing.T) {
	fakeBuild(t)
	resp, err := http.Get(pinOverride.Archives[0].URL)
	if err != nil {
		t.Fatal(err)
	}
	archive := filepath.Join(t.TempDir(), "build.zip")
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(resp.Body)
	resp.Body.Close()
	if err := os.WriteFile(archive, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	pinOverride.Archives[0].URL = "http://127.0.0.1:1/unreachable.zip"
	var stdout, stderr bytes.Buffer
	if code := run([]string{"setup-ffmpeg", "--from", archive}, &stdout, &stderr); code != 0 {
		t.Fatalf("exit %d: %s", code, stderr.String())
	}
	if _, _, ok := fftools.Managed(); !ok {
		t.Error("not installed")
	}
}
