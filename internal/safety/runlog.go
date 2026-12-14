package safety

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// LogExt is the run log's file extension. Each line is one JSON Record.
const LogExt = ".jsonl"

// Step states. A change to files is recorded as Started before anything is
// written and as Done or Abandoned when it ends. A step that copies records
// Copied, with the verified hash, once the copy is complete and checked and
// before anything is removed.
const (
	Started   = "started"
	Copied    = "copied"
	Done      = "done"
	Abandoned = "abandoned"
)

// Record kinds the log itself writes.
const (
	KindStart = "run"  // first line of every log
	KindStep  = "step" // a change to files, see Step
	KindEnd   = "end"  // last line of a log that was closed normally
)

// Record is one line of the run log.
type Record struct {
	Time time.Time `json:"time"`
	Kind string    `json:"kind"`           // "decide", "error", "vmaf", "step", ...
	File string    `json:"file,omitempty"` // the file it is about
	Msg  string    `json:"msg,omitempty"`  // for people
	// Step fields: Op ("move", "encode", ...) from Src to Dest. Together
	// they identify a step across its records.
	Op     string `json:"op,omitempty"`
	Src    string `json:"src,omitempty"`
	Dest   string `json:"dest,omitempty"`
	Size   int64  `json:"size,omitempty"`
	SHA256 string `json:"sha256,omitempty"`
	State  string `json:"state,omitempty"`
	// Data is any extra detail (sizes, scores, settings).
	Data any `json:"data,omitempty"`
}

func (r Record) stepKey() string { return r.Op + "\x00" + r.Src + "\x00" + r.Dest }

// RunLog is the single log of one run. It is at once
//   - the run log: one line per decision, score and error, to answer
//     "why did it keep that one?";
//   - the move log: every file moved, from where to where, so a run can be
//     undone by hand or by a tool;
//   - the crash journal: steps are flushed to disk before and after each
//     change, so a later run can finish or roll back what a crash left
//     half-done (see PendingSteps).
//
// All methods are safe on a nil *RunLog, which logs nothing.
type RunLog struct {
	mu   sync.Mutex
	f    *os.File
	path string
	now  func() time.Time
}

// OpenRunLog creates a new log in dir named prefix-YYYYMMDD-HHMMSS.jsonl
// (with -2, -3, ... added if that name is taken). data describes the run
// (folders, settings, version) and goes on the first line.
func OpenRunLog(dir, prefix string, when time.Time, data any) (*RunLog, error) {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	base := filepath.Join(dir, prefix+"-"+when.Format("20060102-150405"))
	for i := 1; ; i++ {
		p := base + LogExt
		if i > 1 {
			p = fmt.Sprintf("%s-%d%s", base, i, LogExt)
		}
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err == nil {
			l := &RunLog{f: f, path: p, now: time.Now}
			if err := l.write(Record{Kind: KindStart, Data: data}, true); err != nil {
				_ = f.Close()
				return nil, err
			}
			return l, nil
		}
		if !errors.Is(err, os.ErrExist) || i > 1000 {
			return nil, err
		}
	}
}

// Path is the log file, or "" for a nil log.
func (l *RunLog) Path() string {
	if l == nil {
		return ""
	}
	return l.path
}

func (l *RunLog) write(r Record, sync bool) error {
	if r.Time.IsZero() {
		r.Time = l.now().UTC()
	}
	b, err := json.Marshal(r)
	if err != nil {
		return err
	}
	if l.f == nil {
		return os.ErrClosed
	}
	if _, err := l.f.Write(append(b, '\n')); err != nil {
		return err
	}
	if sync {
		return l.f.Sync()
	}
	return nil
}

// Event logs one line: kind (e.g. "decide", "error", "vmaf"), the file it
// is about (may be empty), a message for people and optional data.
func (l *RunLog) Event(kind, file, msg string, data any) {
	if l == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	_ = l.write(Record{Kind: kind, File: file, Msg: msg, Data: data}, false)
}

// Step records a change to files (Kind is set to "step") and flushes it to
// disk before returning, so it survives a crash or power loss.
func (l *RunLog) Step(r Record) error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	r.Kind = KindStep
	return l.write(r, true)
}

// Close writes the closing line and closes the log.
func (l *RunLog) Close(msg string, data any) error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return nil
	}
	err := l.write(Record{Kind: KindEnd, Msg: msg, Data: data}, true)
	if cerr := l.f.Close(); err == nil {
		err = cerr
	}
	l.f = nil
	return err
}

// Pending is a step an earlier run started but did not finish.
type Pending struct {
	Record
	Log string // the log it came from
}

// PendingSteps looks through the run logs (files named prefix*.jsonl) in
// dirs for runs that never wrote their closing line, and returns their
// steps whose last state is Started or Copied. Lines cut short by a crash
// are ignored. Call MarkRecovered on each returned log once its steps have
// been dealt with.
func PendingSteps(prefix string, dirs ...string) ([]Pending, []string, error) {
	var out []Pending
	var logs []string
	seen := map[string]bool{}
	for _, dir := range dirs {
		matches, err := filepath.Glob(filepath.Join(dir, prefix+"*"+LogExt))
		if err != nil {
			return nil, nil, err
		}
		for _, p := range matches {
			if abs, err := filepath.Abs(p); err == nil {
				if seen[abs] {
					continue
				}
				seen[abs] = true
			}
			steps, ended, err := readSteps(p)
			if err != nil {
				return nil, nil, err
			}
			if ended {
				continue
			}
			logs = append(logs, p)
			for _, s := range steps {
				out = append(out, Pending{Record: s, Log: p})
			}
		}
	}
	return out, logs, nil
}

func readSteps(p string) (pending []Record, ended bool, err error) {
	f, err := os.Open(p)
	if err != nil {
		return nil, false, err
	}
	defer func() { _ = f.Close() }()
	last := map[string]Record{}
	var order []string
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64<<10), 16<<20)
	for sc.Scan() {
		var r Record
		if json.Unmarshal(sc.Bytes(), &r) != nil {
			continue
		}
		switch r.Kind {
		case KindEnd:
			ended = true
		case KindStep:
			k := r.stepKey()
			if _, ok := last[k]; !ok {
				order = append(order, k)
			}
			last[k] = r
		}
	}
	if err := sc.Err(); err != nil {
		return nil, false, err
	}
	if ended {
		return nil, true, nil
	}
	for _, k := range order {
		if r := last[k]; r.State == Started || r.State == Copied {
			pending = append(pending, r)
		}
	}
	return pending, false, nil
}

// MarkRecovered closes an interrupted run's log: it records how each of its
// pending steps ended and adds the closing line, so it is not picked up
// again.
func MarkRecovered(path string, resolved []Record, msg string) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	l := &RunLog{f: f, path: path, now: time.Now}
	// A crash may have cut the last line short; start on a fresh line.
	if _, err := f.WriteString("\n"); err != nil {
		_ = f.Close()
		return err
	}
	for _, r := range resolved {
		r.Kind, r.Time = KindStep, time.Time{}
		if err := l.write(r, false); err != nil {
			_ = f.Close()
			return err
		}
	}
	return l.Close(strings.TrimSpace(msg), nil)
}
