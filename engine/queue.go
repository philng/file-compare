package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"

	"github.com/philng/file-compare/internal/safety"
)

// The encoding queue: whole folders (an Original, its New and optionally
// Output) waiting to be encoded one after another, each with the settings
// it was added with. It lives in one JSON file (QueueFileName) in
// filecompare's own settings folder, so it survives quitting, a reboot or
// a dropped SSH connection, and every front end (the app, `filecompare
// queue`, the served dashboard) can add to it while it runs.
//
// One runner at a time works through it: whoever runs it holds the queue
// folder's lock (safety.Lock, "filecompare queue"), claims the first
// waiting folder, encodes it with RunEncode as any encode would, and marks
// it finished. A folder that is stopped (Ctrl+C, the app's stop key) goes
// back to waiting at its place, and the next run carries on with it where
// it left off, as a rerun of an encode does. A runner that died (a crash,
// a reboot) leaves its folder marked running; whoever reads the queue next
// sees the lock is gone and puts it back to waiting.
//
// Every change is a read-modify-write of the file under a short lock of
// its own (QueueFileName + ".lock"), so two processes adding at once can't
// lose either addition.

// QueueFileName is the queue's file, in the queue folder.
const QueueFileName = "queue.json"

// queueRunnerWhat names the runner in the queue folder's lock.
const queueRunnerWhat = "filecompare queue"

// QueueStatus is where a queued folder is.
type QueueStatus string

const (
	// QueueWaiting folders are encoded in order, oldest first.
	QueueWaiting QueueStatus = "waiting"
	// QueueRunning is the folder being encoded.
	QueueRunning QueueStatus = "running"
	// QueueDone folders were encoded to the end (some files may still have
	// failed; see the entry's Summary).
	QueueDone QueueStatus = "done"
	// QueueFailed folders couldn't be encoded at all (a folder that has
	// gone, another run holding it).
	QueueFailed QueueStatus = "failed"
)

// QueueEntry is one folder in the queue.
type QueueEntry struct {
	ID       string `json:"id"`
	Original string `json:"original"`
	New      string `json:"new"`
	Output   string `json:"output,omitempty"`
	// ReportDir is where the encode report goes ("" for New).
	ReportDir string `json:"report_dir,omitempty"`
	// Options are the settings the folder was added with, without the
	// programs to run (the runner's own ffmpeg is used).
	Options EncodeOptions `json:"options"`
	// Mode describes Options, as the encode's first line does.
	Mode    string    `json:"mode"`
	Added   time.Time `json:"added"`
	AddedBy string    `json:"added_by,omitempty"` // "app", "command line" or "dashboard"

	Status   QueueStatus `json:"status"`
	Started  time.Time   `json:"started,omitzero"`
	Finished time.Time   `json:"finished,omitzero"`
	// Note says what happened last: why it failed, or that it was stopped
	// and carries on where it left off.
	Note    string         `json:"note,omitempty"`
	Summary *EncodeSummary `json:"summary,omitempty"`
}

// Name is how the entry is shown: its number and Original folder.
func (e QueueEntry) Name() string { return "#" + e.ID + " " + e.Original }

// StatusText is the entry's status in a few words, e.g. "done: 12
// encoded, 3 skipped".
func (e QueueEntry) StatusText() string {
	switch e.Status {
	case QueueDone:
		if s := e.Summary; s != nil {
			t := fmt.Sprintf("done: %d encoded, %d skipped", s.Encoded, s.Skipped)
			if s.Failed > 0 {
				t += fmt.Sprintf(", %d failed", s.Failed)
			}
			return t
		}
		return "done"
	case QueueFailed:
		return "failed: " + e.Note
	case QueueRunning:
		return "encoding since " + e.Started.Local().Format("Jan 2 15:04")
	}
	if e.Note != "" {
		return "waiting (" + e.Note + ")"
	}
	return "waiting"
}

// IsFinished says whether the entry has left the queue's work (done or
// failed).
func (e QueueEntry) IsFinished() bool { return e.Status == QueueDone || e.Status == QueueFailed }

type queueFile struct {
	NextID  int          `json:"next_id"`
	Entries []QueueEntry `json:"entries"`
}

// Queue is the encoding queue kept at Path.
type Queue struct {
	Path string
}

// OpenQueue is the queue kept in dir (created when first written).
func OpenQueue(dir string) *Queue { return &Queue{Path: filepath.Join(dir, QueueFileName)} }

// Dir is the queue's folder, which the runner locks.
func (q *Queue) Dir() string { return filepath.Dir(q.Path) }

// ErrQueueEmpty is Claim's answer when no folder is waiting.
var ErrQueueEmpty = errors.New("no folder is waiting in the queue")

// Entries is the queue in order. A folder left running by a runner that
// is no longer going is put back to waiting.
func (q *Queue) Entries() ([]QueueEntry, error) {
	var out []QueueEntry
	err := q.update(func(f *queueFile) error {
		out = append([]QueueEntry(nil), f.Entries...)
		return nil
	})
	return out, err
}

// Waiting is how many folders are waiting.
func (q *Queue) Waiting() int {
	es, _ := q.Entries()
	n := 0
	for _, e := range es {
		if e.Status == QueueWaiting {
			n++
		}
	}
	return n
}

// QueueAdd is a folder to add to the queue.
type QueueAdd struct {
	Original, New, Output, ReportDir string
	Options                          EncodeOptions
	By                               string
}

// Add puts a folder at the end of the queue, with its folders made
// absolute (the runner may start elsewhere). A folder pair already waiting
// or running with the same files picked (or all of them) is refused, as are
// folders an encode couldn't use.
func (q *Queue) Add(a QueueAdd) (QueueEntry, error) {
	if err := a.Options.validate(); err != nil {
		return QueueEntry{}, err
	}
	if a.Original == "" || a.New == "" {
		return QueueEntry{}, errors.New("the queue needs an Original and a New folder")
	}
	abs := func(p string) (string, error) {
		if p == "" {
			return "", nil
		}
		return filepath.Abs(p)
	}
	var err error
	e := QueueEntry{Options: a.Options, AddedBy: a.By, Status: QueueWaiting, Added: time.Now().UTC()}
	for _, p := range []struct {
		dst *string
		src string
	}{{&e.Original, a.Original}, {&e.New, a.New}, {&e.Output, a.Output}, {&e.ReportDir, a.ReportDir}} {
		if *p.dst, err = abs(p.src); err != nil {
			return QueueEntry{}, err
		}
	}
	if info, err := os.Stat(e.Original); err != nil || !info.IsDir() {
		return QueueEntry{}, fmt.Errorf("Original folder does not exist or is not a folder: %s", e.Original)
	}
	if o, n := absResolved(e.Original), absResolved(e.New); within(n, o) || within(o, n) {
		return QueueEntry{}, errors.New("New folder must not be inside, contain, or equal the Original folder")
	}
	e.Options.FFmpeg, e.Options.FFprobe = "", ""
	e.Mode = e.Options.Mode()
	err = q.update(func(f *queueFile) error {
		for _, x := range f.Entries {
			if (x.Status == QueueWaiting || x.Status == QueueRunning) && x.Original == e.Original && x.New == e.New && coversOnly(x.Options.Only, e.Options.Only) {
				return fmt.Errorf("%s is already in the queue (#%s, %s)", e.Original, x.ID, x.Status)
			}
		}
		f.NextID++
		e.ID = strconv.Itoa(f.NextID)
		f.Entries = append(f.Entries, e)
		return nil
	})
	if err != nil {
		return QueueEntry{}, err
	}
	return e, nil
}

// Remove takes folders out of the queue. The folder being encoded can't
// be removed: stop its encode first (it then goes back to waiting).
func (q *Queue) Remove(ids ...string) error {
	return q.update(func(f *queueFile) error {
		drop := map[string]bool{}
		for _, id := range ids {
			id = strings.TrimPrefix(id, "#")
			i := f.find(id)
			if i < 0 {
				return fmt.Errorf("no folder #%s in the queue", id)
			}
			if f.Entries[i].Status == QueueRunning {
				return fmt.Errorf("#%s is being encoded; stop that encode first (it then goes back to waiting)", id)
			}
			drop[id] = true
		}
		kept := f.Entries[:0]
		for _, e := range f.Entries {
			if !drop[e.ID] {
				kept = append(kept, e)
			}
		}
		f.Entries = kept
		return nil
	})
}

// ClearFinished removes the done and failed folders and says how many.
func (q *Queue) ClearFinished() (int, error) {
	n := 0
	err := q.update(func(f *queueFile) error {
		kept := f.Entries[:0]
		for _, e := range f.Entries {
			if e.IsFinished() {
				n++
				continue
			}
			kept = append(kept, e)
		}
		f.Entries = kept
		return nil
	})
	return n, err
}

// Retry puts a done or failed folder back to waiting, at its place.
func (q *Queue) Retry(id string) error {
	id = strings.TrimPrefix(id, "#")
	return q.update(func(f *queueFile) error {
		i := f.find(id)
		if i < 0 {
			return fmt.Errorf("no folder #%s in the queue", id)
		}
		e := &f.Entries[i]
		if !e.IsFinished() {
			return fmt.Errorf("#%s is %s already", id, e.Status)
		}
		for _, x := range f.Entries {
			if x.ID != id && (x.Status == QueueWaiting || x.Status == QueueRunning) && x.Original == e.Original && x.New == e.New && coversOnly(x.Options.Only, e.Options.Only) {
				return fmt.Errorf("%s is already in the queue again (#%s)", e.Original, x.ID)
			}
		}
		e.Status, e.Note, e.Summary, e.Started, e.Finished = QueueWaiting, "", nil, time.Time{}, time.Time{}
		return nil
	})
}

// Runner is the run working through the queue, if one is going.
func (q *Queue) Runner() (safety.Holder, bool) {
	h, ok := safety.Holding(q.Dir())
	return h, ok && h.What == queueRunnerWhat
}

// LockRunner makes this process the queue's runner, until unlock. It
// fails at once if another run is working through the queue.
func (q *Queue) LockRunner() (unlock func(), err error) {
	unlock, skipped, err := safety.Lock(queueRunnerWhat, q.Dir())
	if err != nil {
		var le *safety.LockedError
		if errors.As(err, &le) {
			h := le.Holder
			return nil, fmt.Errorf("the queue is already running (process %d on %s, since %s)", h.PID, h.Host, h.Started.Local().Format("Jan 2 15:04"))
		}
		return nil, err
	}
	if len(skipped) > 0 {
		unlock()
		return nil, fmt.Errorf("could not lock the queue folder %s", q.Dir())
	}
	return unlock, nil
}

// Claim marks the first waiting folder running and returns it, or
// ErrQueueEmpty. Call it holding LockRunner.
func (q *Queue) Claim() (QueueEntry, error) {
	var out QueueEntry
	err := q.update(func(f *queueFile) error {
		for i := range f.Entries {
			if e := &f.Entries[i]; e.Status == QueueWaiting {
				e.Status, e.Started, e.Finished, e.Note, e.Summary = QueueRunning, time.Now().UTC(), time.Time{}, "", nil
				out = *e
				return nil
			}
		}
		return ErrQueueEmpty
	})
	return out, err
}

// Finish records how a claimed folder's encode ended. A stopped encode
// (stopped true, or a missing ffmpeg, which every folder would hit) goes
// back to waiting at its place, to carry on next time; an encode that
// couldn't start is failed; anything else is done, with its summary.
func (q *Queue) Finish(id string, sum EncodeSummary, runErr error, stopped bool) error {
	return q.update(func(f *queueFile) error {
		i := f.find(id)
		if i < 0 {
			return nil // removed meanwhile (only by hand-editing the file)
		}
		e := &f.Entries[i]
		e.Summary = &sum
		now := time.Now().UTC()
		switch {
		case stopped || errors.Is(runErr, ErrTools):
			e.Status, e.Started = QueueWaiting, time.Time{}
			e.Note = "stopped " + now.Local().Format("Jan 2 15:04") + "; carries on where it left off"
			if runErr != nil && !stopped {
				e.Note = "stopped: no suitable ffmpeg"
			}
			e.Summary = nil
		case runErr != nil:
			e.Status, e.Finished, e.Note = QueueFailed, now, runErr.Error()
		default:
			e.Status, e.Finished, e.Note = QueueDone, now, ""
		}
		return nil
	})
}

// QueueFolder is one folder of a RunQueue run: the entry, and its plan
// (nil when it couldn't be planned; PlanErr says why).
type QueueFolder struct {
	Entry   QueueEntry
	Plan    *EncodePlan
	PlanErr error
	// Index is the folder's number in this run, from 1; Waiting is how
	// many more were waiting when it started.
	Index, Waiting int
}

// RunQueue works through the queue until no folder is waiting or ctx
// ends, taking the runner's lock for the whole run. Folders added while
// it runs are picked up. For each folder it builds the plan with the
// folder's own settings and the programs in tools (FFmpeg, FFprobe), and
// calls encode, which runs it (RunEncode, reports and all) and returns
// RunEncode's error. A folder whose encode was stopped (ctx ended) goes
// back to waiting and the run ends; so does a missing ffmpeg, which the
// run returns. It returns how many folders it finished.
func (q *Queue) RunQueue(ctx context.Context, tools EncodeOptions, encode func(context.Context, QueueFolder) error) (int, error) {
	unlock, err := q.LockRunner()
	if err != nil {
		return 0, err
	}
	defer unlock()
	n := 0
	for ctx.Err() == nil {
		e, err := q.Claim()
		if errors.Is(err, ErrQueueEmpty) {
			return n, nil
		}
		if err != nil {
			return n, err
		}
		qf := QueueFolder{Entry: e, Index: n + 1, Waiting: q.Waiting()}
		opts := e.Options
		opts.FFmpeg, opts.FFprobe = tools.FFmpeg, tools.FFprobe
		qf.Plan, qf.PlanErr = BuildEncodePlan(e.Original, e.New, e.Output, opts)
		runErr := qf.PlanErr
		if runErr == nil {
			runErr = encode(ctx, qf)
		} else {
			_ = encode(ctx, qf) // let the front end say why
		}
		var sum EncodeSummary
		if qf.Plan != nil {
			sum = SummarizeEncode(qf.Plan)
		}
		stopped := ctx.Err() != nil
		if err := q.Finish(e.ID, sum, runErr, stopped); err != nil {
			return n, err
		}
		if errors.Is(runErr, ErrTools) {
			return n, runErr
		}
		if !stopped {
			n++
		}
	}
	return n, ctx.Err()
}

func (f *queueFile) find(id string) int {
	for i, e := range f.Entries {
		if e.ID == id {
			return i
		}
	}
	return -1
}

// update reads the queue, lets change edit it, and writes it back if
// change succeeds, all under the file's lock. Folders left running by a
// runner that has gone are put back to waiting first.
func (q *Queue) update(change func(*queueFile) error) error {
	if err := os.MkdirAll(q.Dir(), 0o755); err != nil {
		return err
	}
	release, err := lockQueueFile(q.Path + ".lock")
	if err != nil {
		return err
	}
	defer release()
	var f queueFile
	b, err := os.ReadFile(q.Path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return err
	default:
		if err := json.Unmarshal(b, &f); err != nil {
			return fmt.Errorf("reading the queue %s: %w", q.Path, err)
		}
	}
	before, _ := json.Marshal(f)
	if _, running := q.Runner(); !running {
		for i := range f.Entries {
			if e := &f.Entries[i]; e.Status == QueueRunning {
				e.Status, e.Started = QueueWaiting, time.Time{}
				e.Note = "interrupted; carries on where it left off"
			}
		}
	}
	if err := change(&f); err != nil {
		return err
	}
	after, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	if compact, _ := json.Marshal(f); string(compact) == string(before) && b != nil {
		return nil
	}
	tmp := q.Path + ".tmp"
	if err := os.WriteFile(tmp, append(after, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, q.Path)
}

// lockQueueFile takes the queue file's short lock, waiting up to a few
// seconds for another process's change; a lock older than staleAfter was
// left by a process that died mid-change and is taken over.
func lockQueueFile(p string) (func(), error) {
	return waitQueueLock(p, 5*time.Second, runtime.GOOS == "windows", func() error {
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err != nil {
			return err
		}
		return f.Close()
	})
}

// waitQueueLock is lockQueueFile with the wait and the creation of the
// lock file given. On Windows (deniedIsBusy) a lock file that is just being
// deleted by its last holder refuses a new one with "access denied" rather
// than "exists", so that is waited out too; a folder that really can't be
// written gives that error once the wait is over.
func waitQueueLock(p string, wait time.Duration, deniedIsBusy bool, create func() error) (func(), error) {
	const staleAfter = 30 * time.Second
	deadline := time.Now().Add(wait)
	for {
		err := create()
		if err == nil {
			return func() { _ = os.Remove(p) }, nil
		}
		denied := deniedIsBusy && errors.Is(err, fs.ErrPermission)
		if !denied && !errors.Is(err, fs.ErrExist) {
			return nil, err
		}
		if st, serr := os.Stat(p); serr == nil && time.Since(st.ModTime()) > staleAfter && os.Remove(p) == nil {
			continue
		}
		if time.Now().After(deadline) {
			if denied {
				return nil, err
			}
			return nil, fmt.Errorf("the queue is busy (%s); try again", p)
		}
		time.Sleep(20 * time.Millisecond)
	}
}
