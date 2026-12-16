package engine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/philng/file-compare/internal/fakeff"
)

func TestBrokenEncodeIsDiscarded(t *testing.T) {
	for _, tc := range []struct {
		env, val, want string
	}{
		{fakeff.EnvOutDuration, "300", "length is 300.0s but the original is 600.0s"},
		{fakeff.EnvOutAudio, "0", "0 audio tracks, original has 1"},
	} {
		t.Run(tc.env, func(t *testing.T) {
			base := t.TempDir()
			o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
			makeFile(t, filepath.Join(o, "a.mkv"), 1000)
			opts, _ := fakeOptions(t, fixedCRF(30))
			t.Setenv(tc.env, tc.val)
			plan, _ := BuildEncodePlan(o, n, "", opts)
			if err := RunEncode(context.Background(), plan, EncodeRunOptions{}); err != nil {
				t.Fatal(err)
			}
			j := plan.Jobs[0]
			if j.Status != EncodeFailed || !strings.Contains(j.Note, tc.want) {
				t.Errorf("%s: %s", j.Status, j.Note)
			}
			entries, _ := os.ReadDir(n)
			for _, e := range entries {
				if e.Name() == TelemetryFile || e.Name() == DashboardFile { // the run's telemetry and its dashboard are kept
					continue
				}
				t.Errorf("left in New: %s", e.Name())
			}
		})
	}
	// Within tolerance (max of 2 s and 1%) passes.
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeFile(t, filepath.Join(o, "a.mkv"), 1000)
	opts, _ := fakeOptions(t, fixedCRF(30))
	t.Setenv(fakeff.EnvOutDuration, "595")
	plan, _ := BuildEncodePlan(o, n, "", opts)
	_ = RunEncode(context.Background(), plan, EncodeRunOptions{})
	if j := plan.Jobs[0]; j.Status != EncodeDone {
		t.Errorf("%s: %s", j.Status, j.Note)
	}
}

func TestDolbyVision(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeFile(t, filepath.Join(o, "a.mkv"), 1000)
	opts, _ := fakeOptions(t, fixedCRF(30))
	t.Setenv(fakeff.EnvTransfer, "smpte2084")
	t.Setenv(fakeff.EnvDovi, "5")
	plan, _ := BuildEncodePlan(o, n, "", opts)
	_ = RunEncode(context.Background(), plan, EncodeRunOptions{})
	if j := plan.Jobs[0]; j.Status != EncodeSkipped || !strings.Contains(j.Note, "profile 5") {
		t.Errorf("profile 5: %s %s", j.Status, j.Note)
	}

	t.Setenv(fakeff.EnvDovi, "8")
	plan, _ = BuildEncodePlan(o, n, "", opts)
	_ = RunEncode(context.Background(), plan, EncodeRunOptions{})
	if j := plan.Jobs[0]; j.Status != EncodeDone || !strings.Contains(j.Note, "Dolby Vision (profile 8) layer dropped") {
		t.Errorf("profile 8: %s %s", j.Status, j.Note)
	}
}

func TestHDR10MetadataPassedToEncoder(t *testing.T) {
	base := t.TempDir()
	o, n := filepath.Join(base, "o"), filepath.Join(base, "n")
	makeFile(t, filepath.Join(o, "a.mkv"), 1000)
	opts, cmds := fakeOptions(t, fixedCRF(30))
	t.Setenv(fakeff.EnvTransfer, "smpte2084")
	t.Setenv(fakeff.EnvMastering, "1")
	plan, _ := BuildEncodePlan(o, n, "", opts)
	if err := RunEncode(context.Background(), plan, EncodeRunOptions{}); err != nil {
		t.Fatal(err)
	}
	params := argValue(fullEncodes(cmds())[0], "-svtav1-params")
	for _, want := range []string{
		"mastering-display=G(0.2650,0.6900)B(0.1500,0.0600)R(0.6800,0.3200)WP(0.3127,0.3290)L(1000.0000,0.0050)",
		"content-light=1000,400",
	} {
		if !strings.Contains(params, want) {
			t.Errorf("missing %s in %s", want, params)
		}
	}
}
