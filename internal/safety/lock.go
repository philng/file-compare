package safety

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"
)

// LockName is the lock file placed in each folder while a run works on it.
// It starts with a dot, so scans ignore it.
const LockName = ".filecompare.lock"

// Holder describes the run that holds a lock.
type Holder struct {
	PID     int       `json:"pid"`
	Host    string    `json:"host"`
	Started time.Time `json:"started"`
	What    string    `json:"what"`
}

// LockedError is returned when another run holds a folder's lock.
type LockedError struct {
	Dir    string
	Path   string
	Holder Holder
}

func (e *LockedError) Error() string {
	h := e.Holder
	who := fmt.Sprintf("process %d on %s", h.PID, h.Host)
	if h.What != "" {
		who = h.What + " (" + who + ")"
	}
	return fmt.Sprintf("%s is in use by another filecompare run: %s, started %s. "+
		"If that run is no longer going, delete %s and try again",
		e.Dir, who, h.Started.Local().Format("2006-01-02 15:04"), e.Path)
}

// locks is a set of held folder locks.
type locks struct {
	paths []string
	me    Holder
}

// hostname and processAlive are variables so tests can simulate other runs.
var (
	hostname     = os.Hostname
	processAlive = isProcessAlive
)

// Lock takes the lock on every folder in dirs, creating a folder that does
// not exist yet, and returns a func that releases them. what describes this
// run for anyone who finds the lock (for example "move" or "encode").
//
// If any folder is already locked by a live run, nothing is kept locked and
// a *LockedError naming the holder is returned; Lock never waits, so runs
// on overlapping folders cannot deadlock. Folders are locked in sorted
// order. A lock left by a run on this machine that is no longer running
// (a crash or power loss) is taken over. A folder where no lock file can be
// written (read-only) is left unlocked rather than failing the run; its
// path is returned in skipped.
func Lock(what string, dirs ...string) (unlock func(), skipped []string, err error) {
	host, _ := hostname()
	l := &locks{me: Holder{PID: os.Getpid(), Host: host, Started: time.Now().UTC(), What: what}}
	body, _ := json.Marshal(l.me)
	type dir struct{ abs, given string }
	var list []dir
	seen := map[string]bool{}
	for _, d := range dirs {
		abs, err := filepath.Abs(d)
		if err != nil {
			return nil, nil, err
		}
		if r, err := filepath.EvalSymlinks(abs); err == nil {
			abs = r
		}
		if !seen[abs] {
			seen[abs] = true
			list = append(list, dir{abs, d})
		}
	}
	sort.Slice(list, func(i, j int) bool { return list[i].abs < list[j].abs })
	for _, d := range list {
		if err := os.MkdirAll(d.abs, 0o755); err != nil {
			l.release()
			return nil, nil, err
		}
		p := filepath.Join(d.abs, LockName)
		if err := take(p, d.given, body, host); err != nil {
			var le *LockedError
			if errors.As(err, &le) {
				l.release()
				return nil, nil, err
			}
			skipped = append(skipped, d.given)
			continue
		}
		l.paths = append(l.paths, p)
	}
	return l.release, skipped, nil
}

func take(p, dir string, body []byte, host string) error {
	for attempt := 0; ; attempt++ {
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
		if err == nil {
			_, werr := f.Write(body)
			cerr := f.Close()
			if werr != nil || cerr != nil {
				_ = os.Remove(p)
				return errors.Join(werr, cerr)
			}
			return nil
		}
		if !errors.Is(err, os.ErrExist) {
			return err
		}
		h, rerr := readHolder(p)
		stale := rerr == nil && h.Host == host && h.PID != os.Getpid() && !processAlive(h.PID)
		if !stale || attempt > 0 {
			if rerr != nil {
				h = Holder{Host: "unknown", What: "unreadable lock file"}
			}
			return &LockedError{Dir: dir, Path: p, Holder: h}
		}
		// Left behind by a run on this machine that has ended (crash or
		// power loss): take it over.
		if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
}

func readHolder(p string) (Holder, error) {
	var h Holder
	b, err := os.ReadFile(p)
	if err != nil {
		return h, err
	}
	return h, json.Unmarshal(b, &h)
}

// release removes the locks this run still owns. It is safe to call more
// than once.
func (l *locks) release() {
	for _, p := range l.paths {
		if h, err := readHolder(p); err == nil && h.PID == l.me.PID && h.Host == l.me.Host && h.Started.Equal(l.me.Started) {
			_ = os.Remove(p)
		}
	}
	l.paths = nil
}

// Holding is the run holding dir's lock, if one is: ok is false when there
// is no lock, or it was left by a run on this machine that is no longer
// going. A lock from another machine counts as held.
func Holding(dir string) (h Holder, ok bool) {
	h, err := readHolder(filepath.Join(dir, LockName))
	if err != nil {
		return Holder{}, false
	}
	if host, _ := hostname(); h.Host == host && !processAlive(h.PID) {
		return h, false
	}
	return h, true
}
