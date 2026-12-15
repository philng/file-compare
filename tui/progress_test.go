package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/philng/file-compare/engine"
)

// While presets are compared, the screen shows each CRF tried, what is
// running now with its own bar, and the time left once it can tell.
func TestComparePresetsRunningShowsSteps(t *testing.T) {
	f := setup(t)
	m := f.encodeModel(t)
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	m.cfg.Now = func() time.Time { return now }
	m.step = stepPresetsRunning
	m.pre.all, m.pre.started = 2, now
	m, _ = m.updatePresets(presetsMsg{started: "/x/film.mkv"})
	m, _ = m.updatePresets(presetsMsg{progress: &engine.PresetProgress{File: "/x/film.mkv", Preset: engine.PresetSmall, Tried: true, CRF: 30, VMAF: 96.1, SizePercent: 41, Done: 0.1}})
	m, _ = m.updatePresets(presetsMsg{progress: &engine.PresetProgress{File: "/x/film.mkv", Preset: engine.PresetSmall, Stage: "CRF 33: encoding sample 2 of 4", CRF: 33, Percent: 40, Done: 0.25}})
	now = now.Add(5 * time.Minute) // a quarter of the first of two files
	s := screen(m)
	for _, want := range []string{"small: tried CRF 30: VMAF 96.10, about 41% of original", "small · CRF 33: encoding sample 2 of 4", "about 35 min left"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q:\n%s", want, s)
		}
	}
	// A finished preset shows its estimates as soon as it's done.
	m, _ = m.updatePresets(presetsMsg{result: &engine.PresetResult{File: "/x/film.mkv", Preset: engine.PresetSmall, CRF: 33, VMAF: 95.1,
		FileBytes: 1000, Duration: 600, SampleSeconds: 60, SampleBytes: 100, Bytes: 40, SearchTime: time.Minute, SampleEncodeTime: 10 * time.Second}})
	if s := screen(m); !strings.Contains(s, "film.mkv · small: CRF 33, VMAF 95.10, about") || !strings.Contains(s, "about 2m40s to encode") {
		t.Errorf("finished line:\n%s", s)
	}
	// A new file starts its list afresh; the overall bar never goes back.
	m, _ = m.updatePresets(presetsMsg{started: "/x/show.mkv"})
	if len(m.pre.tried) != 0 || m.pre.fileDone != 0 || m.pre.tested != 2 {
		t.Errorf("%+v", m.pre)
	}
}

func TestEncodeRunningShowsSearchStage(t *testing.T) {
	f := setup(t)
	m := f.encodeModel(t)
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	m.cfg.Now = func() time.Time { return now }
	m.step, m.enc.total, m.enc.started = stepEncoding, 1, now
	job := &engine.EncodeJob{Source: &engine.FileEntry{Rel: "film.mkv", Size: 1000}}
	send := func(e engine.EncodeEvent) {
		var ok bool
		m, _, ok = m.updateEncode(encodeEventMsg{e})
		if !ok {
			t.Fatal("event not handled")
		}
	}
	send(engine.EncodeEvent{Kind: engine.EncodeJobStarted, Index: 1, Total: 1, Job: job})
	send(engine.EncodeEvent{Kind: engine.EncodeStage, Index: 1, Total: 1, Job: job, CRF: 30, Stage: "scoring VMAF of sample 1 of 4", Percent: 50, Done: 0.1})
	now = now.Add(time.Minute)
	s := screen(m)
	for _, want := range []string{"Choosing quality: trying CRF 30, scoring VMAF of sample 1 of 4", "about 9 min left"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q:\n%s", want, s)
		}
	}
	send(engine.EncodeEvent{Kind: engine.EncodeProgress, Index: 1, Total: 1, Job: job, CRF: 30, Percent: 50, Done: 0.6})
	if s := screen(m); !strings.Contains(s, "Encoding at CRF 30") || strings.Contains(s, "Choosing quality") {
		t.Errorf("full encode:\n%s", s)
	}
}
