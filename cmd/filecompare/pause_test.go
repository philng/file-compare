package main

import (
	"bytes"
	"path/filepath"
	"strings"
	"testing"

	"github.com/philng/file-compare/engine"
)

func TestPauseResumeCommands(t *testing.T) {
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	if code := run([]string{"pause"}, &stdout, &stderr); code != 2 || !strings.Contains(stderr.String(), "Usage: filecompare pause") {
		t.Errorf("no folder: %d %s", code, stderr.String())
	}
	if code := run([]string{"pause", filepath.Join(dir, "missing")}, &stdout, &stderr); code != 1 {
		t.Errorf("missing folder: %d", code)
	}
	stdout.Reset()
	if code := run([]string{"pause", dir}, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "Pausing once the file in progress is done") {
		t.Fatalf("pause: %d %s %s", code, stdout.String(), stderr.String())
	}
	if req, _ := engine.ReadPause(dir); req == nil || req.Mode != engine.PauseAfterFile || req.By != "command line" {
		t.Errorf("request %+v", req)
	}
	stderr.Reset()
	code := run([]string{"pause", dir, "--now"}, &stdout, &stderr)
	req, _ := engine.ReadPause(dir)
	if engine.PauseNowSupported {
		if code != 0 || req.Mode != engine.PauseNow {
			t.Errorf("--now: %d %+v %s", code, req, stderr.String())
		}
	} else if code != 2 || !strings.Contains(stderr.String(), "Windows") || req.Mode != engine.PauseAfterFile {
		t.Errorf("--now on Windows: %d %+v %s", code, req, stderr.String())
	}
	stdout.Reset()
	if code := run([]string{"resume", dir}, &stdout, &stderr); code != 0 || !strings.Contains(stdout.String(), "called off") {
		t.Errorf("resume: %d %s", code, stdout.String())
	}
	if req, _ := engine.ReadPause(dir); req != nil {
		t.Error("still asked to pause")
	}
	if code := run([]string{"resume", "--now", dir}, &stdout, &stderr); code != 2 {
		t.Errorf("resume --now: %d", code)
	}
}

func TestPauseText(t *testing.T) {
	for _, tc := range []struct {
		e    engine.EncodeEvent
		want string
	}{
		{engine.EncodeEvent{Kind: engine.EncodePauseRequest, Paused: true, Stage: "after-file", Note: "dashboard"}, "pausing once this file is done (asked from the dashboard)"},
		{engine.EncodeEvent{Kind: engine.EncodePauseRequest, Paused: true, Stage: "now"}, "pausing now"},
		{engine.EncodeEvent{Kind: engine.EncodePauseRequest}, "pause called off"},
		{engine.EncodeEvent{Kind: engine.EncodePaused, Why: "a.mkv"}, "paused after a.mkv at "},
		{engine.EncodeEvent{Kind: engine.EncodePaused, Stage: "encode"}, "paused in the encode at "},
		{engine.EncodeEvent{Kind: engine.EncodeResumed, Time: 90e9}, "resumed after a pause of "},
	} {
		if got := pauseText(tc.e); !strings.HasPrefix(got, tc.want) {
			t.Errorf("%+v: %q", tc.e, got)
		}
	}
}
