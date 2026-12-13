// Package engine pairs files from an Original folder and a New (re-encoded)
// folder by their path relative to each folder, ignoring the extension,
// decides which copy to keep, and copies the winner into a separate Output
// folder.
//
// Nothing is ever deleted or modified in the Original or New folders, and
// nothing that already exists in the Output folder is overwritten.
package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// DefaultThresholdPercent is the default rule: keep the original when it is at most this much
// larger than the new file.
const DefaultThresholdPercent = 15.0

// DefaultExtensions are the video extensions considered when none are given.
var DefaultExtensions = []string{
	".mkv", ".mp4", ".m4v", ".avi", ".mov", ".webm", ".ts", ".m2ts",
	".mts", ".wmv", ".flv", ".mpg", ".mpeg", ".vob", ".ogv", ".3gp",
}

type Status string

const (
	KeepNew         Status = "kept_new"
	KeepOriginal    Status = "kept_original"
	MissingNew      Status = "missing_new"      // in Original only
	MissingOriginal Status = "missing_original" // in New only
	Error           Status = "error"
)

// Label is a human-readable name for the status.
func (s Status) Label() string {
	switch s {
	case KeepNew:
		return "New (AV1) kept"
	case KeepOriginal:
		return "Original kept"
	case MissingNew:
		return "Missing from New"
	case MissingOriginal:
		return "Missing from Original"
	default:
		return "Error"
	}
}

type Outcome string

const (
	Planned       Outcome = "planned" // dry run: would copy
	Copied        Outcome = "copied"
	SkippedExists Outcome = "skipped_exists"
	NotCopied     Outcome = "not_copied"
	Failed        Outcome = "failed"
	Cancelled     Outcome = "cancelled"
)

// FileEntry is one scanned file.
type FileEntry struct {
	Path string // full path
	Rel  string // path relative to its root folder, with extension, using '/'
	Size int64
}

// Decision is what happens to one name.
type Decision struct {
	Key      string // lower-cased relative path without extension
	Original *FileEntry
	New      *FileEntry
	Status   Status
	Note     string
	Winner   *FileEntry
	Dest     string // where the winner is copied, empty if nothing is copied
	Outcome  Outcome
}

// Name is the relative path shown in reports.
func (d *Decision) Name() string {
	if d.Original != nil {
		return d.Original.Rel
	}
	if d.New != nil {
		return d.New.Rel
	}
	return d.Key
}

// IsPair reports whether both files exist and one was chosen.
func (d *Decision) IsPair() bool {
	return d.Status == KeepNew || d.Status == KeepOriginal
}

// KeptOriginal reports whether the winner is the original file.
func (d *Decision) KeptOriginal() bool {
	return d.Winner != nil && d.Winner == d.Original
}

// SavedBytes is original size minus kept size, for matched pairs.
func (d *Decision) SavedBytes() (int64, bool) {
	if !d.IsPair() {
		return 0, false
	}
	return d.Original.Size - d.Winner.Size, true
}

// SavedPercent is the saving as a percentage of the original size.
func (d *Decision) SavedPercent() (float64, bool) {
	saved, ok := d.SavedBytes()
	if !ok || d.Original.Size == 0 {
		return 0, false
	}
	return float64(saved) / float64(d.Original.Size) * 100, true
}

func (d *Decision) addNote(s string) {
	if d.Note != "" {
		d.Note += "; "
	}
	d.Note += s
}

// Options control a scan.
type Options struct {
	ThresholdPercent float64
	// Extensions to consider, e.g. ".mkv". Nil means DefaultExtensions.
	Extensions []string
	// AllFiles considers every file regardless of extension.
	AllFiles bool
	// CopyMissing also copies originals with no re-encode into Output.
	CopyMissing bool
}

// DefaultOptions returns the standard rules.
func DefaultOptions() Options {
	return Options{ThresholdPercent: DefaultThresholdPercent}
}

// Plan is the full set of decisions for one run.
type Plan struct {
	OriginalRoot     string
	NewRoot          string
	OutputRoot       string
	ThresholdPercent float64
	DryRun           bool
	Decisions        []*Decision
}

// ByStatus returns decisions with the given status.
func (p *Plan) ByStatus(s Status) []*Decision {
	var out []*Decision
	for _, d := range p.Decisions {
		if d.Status == s {
			out = append(out, d)
		}
	}
	return out
}

// Decide applies the size rule: keep the original when it is no more than
// thresholdPercent larger than the new file, otherwise keep the new file.
func Decide(originalSize, newSize int64, thresholdPercent float64) Status {
	if float64(originalSize) <= float64(newSize)*(1+thresholdPercent/100) {
		return KeepOriginal
	}
	return KeepNew
}

func matchKey(rel string) string {
	return strings.ToLower(strings.TrimSuffix(rel, filepath.Ext(rel)))
}

// ScanFolder lists the files under root, keyed by matchKey. Keys with more
// than one file (same name, different extension) are returned in dupes.
func ScanFolder(root string, exts map[string]bool) (unique map[string]*FileEntry, dupes map[string][]*FileEntry, err error) {
	found := map[string][]*FileEntry{}
	err = filepath.WalkDir(root, func(path string, de fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if path == root {
				return walkErr
			}
			return nil // unreadable subfolder: skip it
		}
		name := de.Name()
		if path != root && strings.HasPrefix(name, ".") {
			if de.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if !de.Type().IsRegular() {
			return nil
		}
		if exts != nil && !exts[strings.ToLower(filepath.Ext(name))] {
			return nil
		}
		info, err := de.Info()
		if err != nil {
			return nil
		}
		rel, err := filepath.Rel(root, path)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		k := matchKey(rel)
		found[k] = append(found[k], &FileEntry{Path: path, Rel: rel, Size: info.Size()})
		return nil
	})
	if err != nil {
		return nil, nil, err
	}
	unique = map[string]*FileEntry{}
	dupes = map[string][]*FileEntry{}
	for k, v := range found {
		if len(v) == 1 {
			unique[k] = v[0]
		} else {
			dupes[k] = v
		}
	}
	return unique, dupes, nil
}

func within(child, parent string) bool {
	rel, err := filepath.Rel(parent, child)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

func checkRoots(original, newDir, output string) error {
	for _, r := range []struct{ label, path string }{{"Original", original}, {"New", newDir}} {
		info, err := os.Stat(r.path)
		if err != nil || !info.IsDir() {
			return fmt.Errorf("%s folder does not exist or is not a folder: %s", r.label, r.path)
		}
	}
	abs := func(p string) string {
		a, err := filepath.Abs(p)
		if err != nil {
			return filepath.Clean(p)
		}
		// Resolve symlinks on the longest part of the path that exists, so a
		// not-yet-created Output folder compares correctly (e.g. macOS /var
		// is a link to /private/var).
		rest := ""
		for cur := a; ; {
			if r, err := filepath.EvalSymlinks(cur); err == nil {
				return filepath.Join(r, rest)
			}
			parent := filepath.Dir(cur)
			if parent == cur {
				return a
			}
			rest = filepath.Join(filepath.Base(cur), rest)
			cur = parent
		}
	}
	o, n, out := abs(original), abs(newDir), abs(output)
	if strings.EqualFold(o, n) {
		return errors.New("Original and New folders must be different")
	}
	for _, r := range []struct{ label, path string }{{"Original", o}, {"New", n}} {
		if within(out, r.path) || within(r.path, out) {
			return fmt.Errorf("Output folder must not be inside, contain, or equal the %s folder", r.label)
		}
	}
	return nil
}

func extSet(opts Options) map[string]bool {
	if opts.AllFiles {
		return nil
	}
	list := opts.Extensions
	if len(list) == 0 {
		list = DefaultExtensions
	}
	set := map[string]bool{}
	for _, e := range list {
		e = strings.ToLower(strings.TrimSpace(e))
		if e == "" {
			continue
		}
		if !strings.HasPrefix(e, ".") {
			e = "." + e
		}
		set[e] = true
	}
	return set
}

// BuildPlan scans both folders and decides what happens to every file.
// Nothing is copied until Execute is called.
func BuildPlan(original, newDir, output string, opts Options) (*Plan, error) {
	if err := checkRoots(original, newDir, output); err != nil {
		return nil, err
	}
	if opts.ThresholdPercent < 0 {
		return nil, errors.New("threshold must be zero or positive")
	}
	exts := extSet(opts)
	origFiles, origDupes, err := ScanFolder(original, exts)
	if err != nil {
		return nil, fmt.Errorf("scanning Original folder: %w", err)
	}
	newFiles, newDupes, err := ScanFolder(newDir, exts)
	if err != nil {
		return nil, fmt.Errorf("scanning New folder: %w", err)
	}

	keySet := map[string]bool{}
	for _, m := range []map[string]*FileEntry{origFiles, newFiles} {
		for k := range m {
			keySet[k] = true
		}
	}
	for _, m := range []map[string][]*FileEntry{origDupes, newDupes} {
		for k := range m {
			keySet[k] = true
		}
	}
	keys := make([]string, 0, len(keySet))
	for k := range keySet {
		keys = append(keys, k)
	}
	sort.Strings(keys)

	plan := &Plan{OriginalRoot: original, NewRoot: newDir, OutputRoot: output,
		ThresholdPercent: opts.ThresholdPercent, DryRun: true}

	for _, k := range keys {
		o, n := origFiles[k], newFiles[k]
		od, nd := origDupes[k], newDupes[k]
		d := &Decision{Key: k, Original: o, New: n, Outcome: NotCopied}
		switch {
		case od != nil || nd != nil:
			var names []string
			for _, e := range append(append([]*FileEntry{}, od...), nd...) {
				names = append(names, e.Rel)
			}
			if od != nil {
				d.Original = od[0]
			}
			if nd != nil {
				d.New = nd[0]
			}
			d.Status = Error
			d.Note = "Ambiguous: several files share this name with different extensions: " + strings.Join(names, ", ")
		case o != nil && n == nil:
			d.Status = MissingNew
			d.Note = "No re-encoded file found in New folder"
			if opts.CopyMissing {
				d.Winner = o
				d.addNote("original copied to Output")
			}
		case n != nil && o == nil:
			d.Status = MissingOriginal
			d.Note = "No matching file in Original folder"
		case n.Size == 0:
			d.Status = KeepOriginal
			d.Winner = o
			d.Note = "New file is empty (0 bytes), likely a failed encode; original kept"
		default:
			d.Status = Decide(o.Size, n.Size, opts.ThresholdPercent)
			if d.Status == KeepNew {
				d.Winner = n
			} else {
				d.Winner = o
				if n.Size > o.Size {
					d.Note = "New file is larger than the original"
				} else {
					d.Note = fmt.Sprintf("Original is within %g%% of new file size", opts.ThresholdPercent)
				}
			}
		}
		if d.Winner != nil {
			// The winner keeps its own name and extension, and the folder structure.
			d.Dest = filepath.Join(output, filepath.FromSlash(d.Winner.Rel))
			d.Outcome = Planned
		}
		plan.Decisions = append(plan.Decisions, d)
	}
	return plan, nil
}

// ProgressFunc is called after each file is handled. done counts from 1.
type ProgressFunc func(done, total int, d *Decision)

// EventKind says what an Event reports.
type EventKind int

const (
	// FileStarted is sent before a file is handled.
	FileStarted EventKind = iota
	// BytesCopied is sent while a file is being copied.
	BytesCopied
	// FileFinished is sent once a file is handled; Decision.Outcome is final.
	FileFinished
)

// Event reports progress during Run. It carries no UI types, so any front
// end (CLI, terminal UI, desktop UI) can consume it.
type Event struct {
	Kind     EventKind
	Index    int // 1-based position among the files to copy
	Total    int // number of files to copy
	Decision *Decision
	// Bytes for the current file, and for the whole run.
	FileDone, FileTotal int64
	RunDone, RunTotal   int64
}

// RunOptions control Run.
type RunOptions struct {
	DryRun bool
	// OnEvent, if set, receives progress events. It is called from the
	// goroutine running Run.
	OnEvent func(Event)
}

// Execute copies each winner into the Output folder. With dryRun nothing is
// written. Files already in Output are skipped, never overwritten, so a run
// can be safely repeated or resumed.
func Execute(plan *Plan, dryRun bool, progress ProgressFunc) {
	_ = Run(context.Background(), plan, RunOptions{DryRun: dryRun, OnEvent: func(e Event) {
		if progress != nil && e.Kind == FileFinished {
			progress(e.Index, e.Total, e.Decision)
		}
	}})
}

// Run is Execute with cancellation and byte-level progress events. When ctx
// is cancelled the file being copied is abandoned (its partial temp file is
// removed), the remaining files are marked Cancelled, and ctx.Err() is
// returned.
func Run(ctx context.Context, plan *Plan, opts RunOptions) error {
	plan.DryRun = opts.DryRun
	emit := func(e Event) {
		if opts.OnEvent != nil {
			opts.OnEvent(e)
		}
	}
	var todo []*Decision
	var runTotal int64
	for _, d := range plan.Decisions {
		if d.Dest != "" {
			todo = append(todo, d)
			runTotal += d.Winner.Size
		}
	}
	var runDone int64
	for i, d := range todo {
		ev := Event{Index: i + 1, Total: len(todo), Decision: d, FileTotal: d.Winner.Size, RunTotal: runTotal}
		if err := ctx.Err(); err != nil {
			for _, rest := range todo[i:] {
				rest.Outcome = Cancelled
				rest.addNote("Run cancelled before this file")
			}
			return err
		}
		ev.Kind, ev.RunDone = FileStarted, runDone
		emit(ev)
		if _, err := os.Lstat(d.Dest); err == nil {
			d.Outcome = SkippedExists
			d.addNote("Output file already exists, not overwritten")
		} else if opts.DryRun {
			d.Outcome = Planned
		} else {
			base := runDone
			err := copyFile(ctx, d.Winner.Path, d.Dest, func(n int64) {
				ev.Kind, ev.FileDone, ev.RunDone = BytesCopied, n, base+n
				emit(ev)
			})
			switch {
			case err == nil:
				d.Outcome = Copied
			case ctx.Err() != nil:
				d.Outcome = Cancelled
				d.addNote("Copy cancelled; partial file removed")
			default:
				d.Outcome = Failed
				d.addNote("Copy failed: " + err.Error())
			}
		}
		runDone += d.Winner.Size
		ev.Kind, ev.FileDone, ev.RunDone = FileFinished, d.Winner.Size, runDone
		emit(ev)
		if d.Outcome == Cancelled {
			for _, rest := range todo[i+1:] {
				rest.Outcome = Cancelled
				rest.addNote("Run cancelled before this file")
			}
			return ctx.Err()
		}
	}
	return nil
}

const copyChunk = 4 << 20

// copyFile copies through a temporary name so an interrupted copy never
// leaves a half-written file under the final name. It keeps the source's
// modification time and checks ctx between chunks.
func copyFile(ctx context.Context, src, dest string, progress func(int64)) (err error) {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }()
	info, err := in.Stat()
	if err != nil {
		return err
	}
	tmp := filepath.Join(filepath.Dir(dest), "."+filepath.Base(dest)+".av1compare-partial")
	out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	defer func() {
		if err != nil {
			_ = out.Close()
			_ = os.Remove(tmp) // only ever our own partial temp file
		}
	}()
	buf := make([]byte, copyChunk)
	var done int64
	for {
		if err = ctx.Err(); err != nil {
			return err
		}
		n, rerr := in.Read(buf)
		if n > 0 {
			if _, err = out.Write(buf[:n]); err != nil {
				return err
			}
			done += int64(n)
			if progress != nil {
				progress(done)
			}
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			err = rerr
			return err
		}
	}
	if err = out.Sync(); err != nil {
		return err
	}
	if err = out.Close(); err != nil {
		return err
	}
	if _, statErr := os.Lstat(dest); statErr == nil {
		err = fmt.Errorf("%s appeared during copy", dest)
		return err
	}
	if err = os.Rename(tmp, dest); err != nil {
		return err
	}
	_ = os.Chtimes(dest, info.ModTime(), info.ModTime())
	return nil
}

// Summary totals a plan.
type Summary struct {
	Pairs, KeptNew, KeptOriginal, MissingNew, MissingOriginal, Errors int
	Copied, Planned, SkippedExists, Failed, Cancelled                 int
	OriginalBytes, KeptBytes, NewBytes                                int64 // matched pairs only
}

// SavedBytes is the space saved across matched pairs.
func (s Summary) SavedBytes() int64 { return s.OriginalBytes - s.KeptBytes }

// SavedPercent is SavedBytes as a percentage of the originals' size.
func (s Summary) SavedPercent() float64 {
	if s.OriginalBytes == 0 {
		return 0
	}
	return float64(s.SavedBytes()) / float64(s.OriginalBytes) * 100
}

// Summarize totals a plan.
func Summarize(p *Plan) Summary {
	var s Summary
	for _, d := range p.Decisions {
		switch d.Status {
		case KeepNew:
			s.KeptNew++
		case KeepOriginal:
			s.KeptOriginal++
		case MissingNew:
			s.MissingNew++
		case MissingOriginal:
			s.MissingOriginal++
		case Error:
			s.Errors++
		}
		switch d.Outcome {
		case Copied:
			s.Copied++
		case Planned:
			s.Planned++
		case SkippedExists:
			s.SkippedExists++
		case Failed:
			s.Failed++
		case Cancelled:
			s.Cancelled++
		}
		if d.IsPair() {
			s.Pairs++
			s.OriginalBytes += d.Original.Size
			s.KeptBytes += d.Winner.Size
			s.NewBytes += d.New.Size
		}
	}
	return s
}
