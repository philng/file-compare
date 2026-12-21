package engine

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"
)

// Pausing an encode. Whoever wants the run paused (the app's keys,
// `filecompare pause`, the dashboard served by `filecompare dashboard
// --serve`) writes PauseFile into New; deleting it resumes. The run polls
// it, so the asker can be another process. The run writes PausedFile
// while it is actually paused, for the askers to show. The run never
// writes PauseFile and the askers never write PausedFile, so neither can
// undo the other.
//
// PauseAfterFile waits for the file in progress to be done and holds the
// run before the next one. PauseNow (Linux and macOS: PauseNowSupported)
// freezes the full encode or the quality check where it is (SIGSTOP;
// nothing is redone); during a search, the sample being encoded or scored
// finishes first and the run holds before the next. Time spent paused is
// left out of every recorded time. On Windows a PauseNow request is
// treated as PauseAfterFile.

// PauseFile is the request to pause, in New.
const PauseFile = ".filecompare-pause"

// PausedFile is written by the run while it is paused, in New.
const PausedFile = ".filecompare-paused"

// PauseMode is when to pause.
type PauseMode string

const (
	// PauseAfterFile pauses once the file in progress is done.
	PauseAfterFile PauseMode = "after-file"
	// PauseNow pauses at once (a search's current sample finishes first).
	// Only where PauseNowSupported.
	PauseNow PauseMode = "now"
)

// ErrPauseNowUnsupported is RequestPause's answer to PauseNow on Windows.
var ErrPauseNowUnsupported = errors.New("pausing at once isn't available on Windows; pause after this file instead")

// PauseRequest is PauseFile's content.
type PauseRequest struct {
	Mode      PauseMode `json:"mode"`
	By        string    `json:"by,omitempty"` // "app", "dashboard" or "command line"
	Requested time.Time `json:"requested"`
}

// PauseState is PausedFile's content: the run is paused.
type PauseState struct {
	Mode  PauseMode `json:"mode"`
	By    string    `json:"by,omitempty"`
	Since time.Time `json:"since"`
	// Where is what it paused in: "between files", "search" (between a
	// search's ffmpeg runs), "encode" or "quality check".
	Where string `json:"where"`
	// After is the file it paused after, when it paused between files.
	After string `json:"after,omitempty"`
}

// RequestPause asks the encode running into newRoot to pause. by says who
// asked.
func RequestPause(newRoot string, mode PauseMode, by string) error {
	switch mode {
	case PauseAfterFile:
	case PauseNow:
		if !PauseNowSupported {
			return ErrPauseNowUnsupported
		}
	default:
		return errors.New("unknown pause mode " + string(mode))
	}
	b, _ := json.Marshal(PauseRequest{Mode: mode, By: by, Requested: time.Now()})
	path := filepath.Join(newRoot, PauseFile)
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// ResumePause lets the encode running into newRoot carry on, or calls off
// a pause still waiting for its file to be done.
func ResumePause(newRoot string) error {
	if err := os.Remove(filepath.Join(newRoot, PauseFile)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// ReadPause is newRoot's pause request and the run's pause state; nil
// for either that isn't there. A damaged or unknown request is a pause
// after the file.
func ReadPause(newRoot string) (*PauseRequest, *PauseState) {
	var req *PauseRequest
	if b, err := os.ReadFile(filepath.Join(newRoot, PauseFile)); err == nil {
		var r PauseRequest
		_ = json.Unmarshal(b, &r)
		if r.Mode != PauseNow || !PauseNowSupported {
			r.Mode = PauseAfterFile
		}
		req = &r
	}
	var st *PauseState
	if b, err := os.ReadFile(filepath.Join(newRoot, PausedFile)); err == nil {
		var s PauseState
		if json.Unmarshal(b, &s) == nil {
			st = &s
		}
	}
	return req, st
}

// pausePoll is how often a run reads PauseFile while it is paused or an
// ffmpeg it could freeze is running.
var pausePoll = 500 * time.Millisecond

type span struct{ from, to time.Time }

// pauseGate is a run's side of pausing. It is used from the run's
// goroutine and from the watcher of a freezable ffmpeg run.
type pauseGate struct {
	root string
	emit func(EncodeEvent) // safe to call from any goroutine

	mu       sync.Mutex
	mode     PauseMode // asked for, as last read ("" none)
	by       string
	lastRead time.Time
	pausedAt time.Time // zero while going
	spans    []span
}

// startPause starts a run's pausing. A request or state left from before
// the run (another run's, or a crash) is removed: a pause only applies to
// the run that is going.
func startPause(newRoot string, emit func(EncodeEvent)) *pauseGate {
	_ = os.Remove(filepath.Join(newRoot, PauseFile))
	_ = os.Remove(filepath.Join(newRoot, PausedFile))
	return &pauseGate{root: newRoot, emit: emit}
}

// close removes both files at the end of the run.
func (g *pauseGate) close() {
	if g == nil {
		return
	}
	g.end()
	_ = os.Remove(filepath.Join(g.root, PauseFile))
	_ = os.Remove(filepath.Join(g.root, PausedFile))
}

// read reads PauseFile and tells the front end when the request changes
// (EncodePauseRequest), so it can show a pause is coming.
func (g *pauseGate) read() PauseMode {
	req, _ := ReadPause(g.root)
	var mode PauseMode
	var by string
	if req != nil {
		mode, by = req.Mode, req.By
	}
	g.mu.Lock()
	g.lastRead = time.Now()
	changed := mode != g.mode
	g.mode, g.by = mode, by
	g.mu.Unlock()
	if changed {
		g.emit(EncodeEvent{Kind: EncodePauseRequest, Paused: mode != "", Stage: string(mode), Note: by})
	}
	return mode
}

// poll reads PauseFile at most once a second while a file runs.
func (g *pauseGate) poll() {
	if g == nil {
		return
	}
	g.mu.Lock()
	due := time.Since(g.lastRead) >= time.Second
	g.mu.Unlock()
	if due {
		g.read()
	}
}

// begin marks the run paused.
func (g *pauseGate) begin(where, after string) {
	g.mu.Lock()
	if !g.pausedAt.IsZero() {
		g.mu.Unlock()
		return
	}
	g.pausedAt = time.Now()
	st := PauseState{Mode: g.mode, By: g.by, Since: g.pausedAt, Where: where, After: after}
	g.mu.Unlock()
	if b, err := json.Marshal(st); err == nil {
		_ = os.WriteFile(filepath.Join(g.root, PausedFile), b, 0o644)
	}
	g.emit(EncodeEvent{Kind: EncodePaused, Paused: true, Stage: where, Why: after, Note: st.By})
}

// end marks the run going again.
func (g *pauseGate) end() {
	g.mu.Lock()
	if g.pausedAt.IsZero() {
		g.mu.Unlock()
		return
	}
	s := span{g.pausedAt, time.Now()}
	g.spans = append(g.spans, s)
	g.pausedAt = time.Time{}
	g.mu.Unlock()
	_ = os.Remove(filepath.Join(g.root, PausedFile))
	g.emit(EncodeEvent{Kind: EncodeResumed, Time: s.to.Sub(s.from)})
}

// wait holds the run while a pause applies here: a PauseAfterFile only
// between files (after names the file just done), a PauseNow anywhere
// (where says what the run is in). It returns ctx's error if the run is
// stopped while paused.
func (g *pauseGate) wait(ctx context.Context, where, after string) error {
	if g == nil {
		return nil
	}
	between := where == "between files"
	applies := func(m PauseMode) bool { return m == PauseNow || (m == PauseAfterFile && between) }
	if !applies(g.read()) {
		return nil
	}
	defer g.end()
	t := time.NewTicker(pausePoll)
	defer t.Stop()
	for {
		// Read again: whoever was told of the request may have called it
		// off already.
		if !applies(g.read()) {
			return nil
		}
		g.begin(where, after)
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-t.C:
		}
	}
}

// watch freezes p while a PauseNow applies, until stop is closed; where
// names what p is doing.
func (g *pauseGate) watch(p processHandle, where string, stop <-chan struct{}) {
	t := time.NewTicker(pausePoll)
	defer t.Stop()
	frozen := false
	defer func() {
		if frozen {
			g.end()
		}
	}()
	for {
		m := g.read()
		switch {
		case m == PauseNow && !frozen:
			if suspendProcess(p) == nil {
				frozen = true
				g.begin(where, "")
			}
		case m != PauseNow && frozen:
			// Say it has resumed before ffmpeg carries on, so no progress
			// from after the pause can come before the resume. (Resuming
			// first let the progress reader win that race now and then.)
			// A process that can't be resumed has ended; the run sees that.
			frozen = false
			g.end()
			_ = resumeProcess(p)
		}
		select {
		case <-stop:
			return
		case <-t.C:
		}
	}
}

// pausedBetween is how much of a to b the run spent paused.
func (g *pauseGate) pausedBetween(a, b time.Time) time.Duration {
	if g == nil {
		return 0
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	spans := g.spans
	if !g.pausedAt.IsZero() {
		spans = append(spans[:len(spans):len(spans)], span{g.pausedAt, b})
	}
	var d time.Duration
	for _, s := range spans {
		from, to := s.from, s.to
		if from.Before(a) {
			from = a
		}
		if to.After(b) {
			to = b
		}
		if to.After(from) {
			d += to.Sub(from)
		}
	}
	return d
}

// total is all the time paused so far.
func (g *pauseGate) total() time.Duration {
	return g.pausedBetween(time.Time{}, time.Now())
}

type gateKey struct{}
type freezeKey struct{}

// withPause carries g to the ffmpeg runs and timers under ctx.
func withPause(ctx context.Context, g *pauseGate) context.Context {
	return context.WithValue(ctx, gateKey{}, g)
}

func pauseOf(ctx context.Context) *pauseGate {
	if ctx == nil {
		return nil
	}
	g, _ := ctx.Value(gateKey{}).(*pauseGate)
	return g
}

// freezable marks the ffmpeg runs under ctx as ones a PauseNow freezes
// where they are (the full encode and the quality check); where names
// them for the pause state.
func freezable(ctx context.Context, where string) context.Context {
	return context.WithValue(ctx, freezeKey{}, where)
}

// since is time.Since(start) less the time the run was paused.
func since(ctx context.Context, start time.Time) time.Duration {
	now := time.Now()
	return max(0, now.Sub(start)-pauseOf(ctx).pausedBetween(start, now))
}

// PausedNotice is the desktop notification for a pause: e is the
// EncodePaused event, cur the file in progress.
func PausedNotice(e EncodeEvent, cur *EncodeJob) (title, body string) {
	title = "filecompare paused"
	switch {
	case e.Why != "":
		body = "Finished " + e.Why + " and paused before the next file."
	case cur != nil:
		body = "Paused during " + cur.Name() + " (" + e.Stage + ")."
	default:
		body = "Paused."
	}
	return title, body + " Resume in the app, from the dashboard or with filecompare resume."
}
