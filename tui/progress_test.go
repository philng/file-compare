package tui

import (
	"strings"
	"testing"
	"time"

	"github.com/philng/file-compare/engine"
)

// While a file's quality is searched, the screen shows each CRF tried as
// a row of the search table, and the pick with its reason.
func TestEncodeRunningShowsSearchTable(t *testing.T) {
	f := setup(t)
	m := f.encodeModel(t)
	m.step, m.enc.total, m.enc.started = stepEncoding, 1, m.now()
	job := &engine.EncodeJob{Source: &engine.FileEntry{Rel: "film.mkv", Size: 1000 << 20}}
	for _, e := range []engine.EncodeEvent{
		{Kind: engine.EncodeJobStarted, Index: 1, Total: 1, Job: job},
		{Kind: engine.EncodeSearchStep, Index: 1, Total: 1, Job: job, CRF: 30, SVTSpeed: 4, VMAF: 94.1, LowVMAF: 91, Bytes: 410 << 20, Time: 42 * time.Minute, Ratio: 1.4},
		{Kind: engine.EncodeSearchDone, Index: 1, Total: 1, Job: job, CRF: 30, SVTSpeed: 4, VMAF: 93.8, LowVMAF: 90.5, Bytes: 410 << 20, Time: 42 * time.Minute, Ratio: 1.4,
			AllFrames: true, Stage: "highest CRF reaching VMAF 93, worst 5% ≥ 88"},
	} {
		var ok bool
		m, _, ok = m.updateEncode(encodeEventMsg{e})
		if !ok {
			t.Fatal("event not handled")
		}
	}
	s := screen(m)
	for _, want := range []string{"worst 5%", "time/run", " 30      4   94.10", "410.00 MB", "41%", "42m00s", "1.4×", "→  30", "highest CRF reaching VMAF 93"} {
		if !strings.Contains(s, want) {
			t.Errorf("missing %q:\n%s", want, s)
		}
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
	send(engine.EncodeEvent{Kind: engine.EncodeCheck, Index: 1, Total: 1, Job: job, CRF: 30, Stage: "every 5th frame", Percent: 40, Done: 0.9})
	if s := screen(m); !strings.Contains(s, "Checking quality on every 5th frame") || strings.Contains(s, "Encoding at CRF") {
		t.Errorf("quality check:\n%s", s)
	}
}

// A file short of the target in the quality check is called out on the
// done screen.
func TestEncodeDoneFlagsShortCheck(t *testing.T) {
	f := setup(t)
	m := f.encodeModel(t)
	job := &engine.EncodeJob{Source: &engine.FileEntry{Rel: "film.mkv", Size: 1000}, Status: engine.EncodeDone, CRF: 30, OutputSize: 400,
		CheckVMAF: 91.2, CheckLowVMAF: 86, CheckedEvery: 5, CheckShort: true}
	m.enc.plan = &engine.EncodePlan{Jobs: []*engine.EncodeJob{job}}
	m.step = stepEncodeDone
	s := screen(m)
	for _, want := range []string{"1 encoded but short of the target in the quality check", "checked on every 5th frame: VMAF 91.20, worst 5% 86.00, SHORT OF THE TARGET"} {
		if !strings.Contains(s, want) && !strings.Contains(m.encodeReportText(), want) {
			t.Errorf("missing %q:\n%s", want, s)
		}
	}
}

// The overall line counts the files skipped so far and those skipped
// before the run started.
func TestEncodeRunningCountsSkipped(t *testing.T) {
	f := setup(t)
	m := f.encodeModel(t)
	m.step, m.enc.total, m.enc.started, m.enc.skippedBefore = stepEncoding, 3, m.now(), 120
	job := &engine.EncodeJob{Source: &engine.FileEntry{Rel: "film.mkv", Size: 1000}}
	if s := screen(m); !strings.Contains(s, "3 files · 120 already done or skipped before starting") || strings.Contains(s, "· 0 skipped") {
		t.Errorf("before any file:\n%s", s)
	}
	m, _, _ = m.updateEncode(encodeEventMsg{engine.EncodeEvent{Kind: engine.EncodeJobStarted, Index: 1, Total: 3, Job: job}})
	job.Status = engine.EncodeSkipped
	m, _, _ = m.updateEncode(encodeEventMsg{engine.EncodeEvent{Kind: engine.EncodeJobFinished, Index: 1, Total: 3, Job: job}})
	if s := screen(m); !strings.Contains(s, "3 files · 1 skipped · 120 already done") {
		t.Errorf("after a skip:\n%s", s)
	}
}
