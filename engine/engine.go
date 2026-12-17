// Package engine pairs files from an Original folder and a New (re-encoded)
// folder by their path relative to each folder, ignoring the extension,
// decides which copy to keep, and moves the winner into a separate Output
// folder.
//
// Only the winning file leaves its folder; the other copy stays where it is.
// Nothing is deleted outright, and nothing already in Output is overwritten.
package engine

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/philng/file-compare/internal/safety"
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
	// AlreadyDone: only one side is left and a file with this name is
	// already in Output, i.e. it was moved there by an earlier run.
	AlreadyDone Status = "already_in_output"
	Error       Status = "error"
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
	case AlreadyDone:
		return "Already in Output"
	default:
		return "Error"
	}
}

type Outcome string

const (
	Planned       Outcome = "planned" // dry run: would move
	Moved         Outcome = "moved"
	Copied        Outcome = "copied" // moved across drives but the source could not be removed
	SkippedExists Outcome = "skipped_exists"
	NotMoved      Outcome = "not_moved"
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
	Dest     string // where the winner is moved, empty if nothing is moved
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

// CompressionPercent is how much smaller the AV1 file is than the original,
// as a percentage of the original, whichever copy is kept. It is negative
// when the AV1 file is bigger. ok is false unless both files exist.
func (d *Decision) CompressionPercent() (float64, bool) {
	if d.Original == nil || d.New == nil || d.Status == Error || d.Original.Size == 0 {
		return 0, false
	}
	return float64(d.Original.Size-d.New.Size) / float64(d.Original.Size) * 100, true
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
	// IncludeMissing also moves originals with no re-encode into Output.
	IncludeMissing bool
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
	// Warnings lists folders and files the scan had to skip.
	Warnings []Warning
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

// notWorthEncoding finds the originals the encoder last skipped as not
// worth encoding, from New's telemetry log: their latest file record, by
// match key. A file encoded or skipped for another reason since is left
// out, as is everything when the log can't be read.
func notWorthEncoding(newRoot string) map[string]*FileTelemetry {
	recs, err := ReadTelemetry(newRoot)
	if err != nil {
		return nil
	}
	latest := map[string]*FileTelemetry{}
	for _, r := range recs {
		if r.Kind == "file" && r.RunKind == "encode" && r.File != nil && r.File.Rel != "" {
			latest[matchKey(r.File.Rel)] = r.File
		}
	}
	out := map[string]*FileTelemetry{}
	for k, f := range latest {
		if f.NotWorth && f.Status == string(EncodeSkipped) && f.PredictedBytes > 0 {
			out[k] = f
		}
	}
	return out
}

func matchKey(rel string) string {
	return strings.ToLower(strings.TrimSuffix(rel, filepath.Ext(rel)))
}

// Warning is something the scan skipped that the user should know about,
// such as a folder that could not be read or a symlink that was not followed.
type Warning struct {
	Folder  string // "Original" or "New"
	Path    string // full path
	Rel     string // path relative to the scanned folder, using '/'
	Message string
}

// ScanResult is what ScanFolder found.
type ScanResult struct {
	// Files with a unique match key.
	Files map[string]*FileEntry
	// Dupes are keys shared by more than one file (same name, different extension).
	Dupes map[string][]*FileEntry
	// Warnings lists what was skipped and why.
	Warnings []Warning
}

// ScanFolder lists the files under root, keyed by matchKey. Hidden files and
// folders (names starting with ".") and files with other extensions are
// ignored on purpose. Anything else that cannot be included, such as an
// unreadable folder or a symlink, is reported in Warnings rather than skipped
// silently. label ("Original" or "New") is copied into each warning.
func ScanFolder(root, label string, exts map[string]bool) (*ScanResult, error) {
	// Follow a symlinked root folder itself; WalkDir would not descend into it.
	walkRoot := root
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		walkRoot = resolved
	}
	res := &ScanResult{Files: map[string]*FileEntry{}, Dupes: map[string][]*FileEntry{}}
	found := map[string][]*FileEntry{}
	wanted := func(name string) bool { return exts == nil || exts[strings.ToLower(filepath.Ext(name))] }
	warn := func(path, msg string) {
		rel, err := filepath.Rel(walkRoot, path)
		if err != nil {
			rel = path
		}
		res.Warnings = append(res.Warnings, Warning{Folder: label, Path: filepath.Join(root, rel), Rel: filepath.ToSlash(rel), Message: msg})
	}
	err := filepath.WalkDir(walkRoot, func(path string, de fs.DirEntry, walkErr error) error {
		if walkErr != nil {
			if path == walkRoot {
				return walkErr
			}
			warn(path, "Folder could not be read, so its files were not compared: "+errText(walkErr))
			return nil
		}
		name := de.Name()
		if path != walkRoot && de.IsDir() && name == ClipsFolder {
			return filepath.SkipDir // clips saved by the encode estimate
		}
		if path != walkRoot && strings.HasPrefix(name, ".") {
			if de.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		if de.IsDir() {
			return nil
		}
		if IsReportFile(name) {
			return nil // a report of an earlier run, even with all files on
		}
		if de.Type()&fs.ModeSymlink != 0 {
			target, err := os.Stat(path)
			switch {
			case err != nil:
				if wanted(name) {
					warn(path, "Broken symlink skipped: "+errText(err))
				}
			case target.IsDir():
				warn(path, "Symlinked folder not followed, so its files were not compared")
			case wanted(name):
				warn(path, "Symlinked file skipped; only real files are compared")
			}
			return nil
		}
		if !de.Type().IsRegular() || !wanted(name) {
			return nil
		}
		info, err := de.Info()
		if err != nil {
			warn(path, "File could not be read: "+errText(err))
			return nil
		}
		rel, err := filepath.Rel(walkRoot, path)
		if err != nil {
			return nil
		}
		rel = filepath.ToSlash(rel)
		k := matchKey(rel)
		found[k] = append(found[k], &FileEntry{Path: filepath.Join(root, filepath.FromSlash(rel)), Rel: rel, Size: info.Size()})
		return nil
	})
	if err != nil {
		return nil, err
	}
	for k, v := range found {
		if len(v) == 1 {
			res.Files[k] = v[0]
		} else {
			res.Dupes[k] = v
		}
	}
	return res, nil
}

// errText strips the path from an os error, since the warning shows it.
func errText(err error) string {
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return pe.Err.Error()
	}
	return err.Error()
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
// Nothing is moved until Execute or Run is called.
func BuildPlan(original, newDir, output string, opts Options) (*Plan, error) {
	if err := checkRoots(original, newDir, output); err != nil {
		return nil, err
	}
	if opts.ThresholdPercent < 0 {
		return nil, errors.New("threshold must be zero or positive")
	}
	exts := extSet(opts)
	origScan, err := ScanFolder(original, "Original", exts)
	if err != nil {
		return nil, fmt.Errorf("scanning Original folder: %w", err)
	}
	newScan, err := ScanFolder(newDir, "New", exts)
	if err != nil {
		return nil, fmt.Errorf("scanning New folder: %w", err)
	}
	origFiles, origDupes := origScan.Files, origScan.Dupes
	newFiles, newDupes := newScan.Files, newScan.Dupes

	// Files already in Output (from an earlier run) explain why one side of a
	// pair is now missing.
	inOutput := map[string]*FileEntry{}
	if info, err := os.Stat(output); err == nil && info.IsDir() {
		if outScan, err := ScanFolder(output, "Output", exts); err == nil {
			inOutput = outScan.Files
			for k, v := range outScan.Dupes {
				inOutput[k] = v[0]
			}
		}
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

	notWorth := notWorthEncoding(newDir)

	plan := &Plan{OriginalRoot: original, NewRoot: newDir, OutputRoot: output,
		ThresholdPercent: opts.ThresholdPercent, DryRun: true,
		Warnings: append(origScan.Warnings, newScan.Warnings...)}

	for _, k := range keys {
		o, n := origFiles[k], newFiles[k]
		od, nd := origDupes[k], newDupes[k]
		d := &Decision{Key: k, Original: o, New: n, Outcome: NotMoved}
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
		case (o == nil || n == nil) && inOutput[k] != nil:
			d.Status = AlreadyDone
			d.Note = "Already in Output from an earlier run (" + inOutput[k].Rel + "); left where it is"
		case o != nil && n == nil:
			d.Status = MissingNew
			d.Note = "No re-encoded file found in New folder"
			if f := notWorth[k]; f != nil && f.SourceBytes == o.Size && Decide(o.Size, f.PredictedBytes, opts.ThresholdPercent) == KeepOriginal {
				// The encoder skipped it: the original wins, as it
				// would against the AV1 file it predicted.
				d.Winner = o
				d.Note = fmt.Sprintf("Not worth encoding: AV1 predicted at about %s (%.0f%% of the original), so the original wins; moved to Output",
					HumanSize(f.PredictedBytes), float64(f.PredictedBytes)/float64(o.Size)*100)
			} else if opts.IncludeMissing {
				d.Winner = o
				d.addNote("original moved to Output")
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
	// BytesCopied is sent while a file is moved (once for a same-drive rename).
	BytesCopied
	// FileFinished is sent once a file is handled; Decision.Outcome is final.
	FileFinished
)

// Event reports progress during Run. It carries no UI types, so any front
// end (CLI, terminal UI, desktop UI) can consume it.
type Event struct {
	Kind     EventKind
	Index    int // 1-based position among the files to move
	Total    int // number of files to move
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
	// Log, if set, gets a line for every decision, move and error.
	Log *safety.RunLog
}

// Summary totals a plan.
type Summary struct {
	Pairs, KeptNew, KeptOriginal, MissingNew, MissingOriginal, Errors int
	AlreadyDone                                                       int
	Warnings                                                          int
	Moved, Copied, Planned, SkippedExists, Failed, Cancelled          int
	OriginalBytes, KeptBytes, NewBytes                                int64 // matched pairs only
}

// SavedBytes is the space saved across matched pairs.
func (s Summary) SavedBytes() int64 { return s.OriginalBytes - s.KeptBytes }

// CompressionPercent is how much smaller the AV1 files are than their
// originals across all matched pairs, whichever copies are kept.
func (s Summary) CompressionPercent() float64 {
	if s.OriginalBytes == 0 {
		return 0
	}
	return float64(s.OriginalBytes-s.NewBytes) / float64(s.OriginalBytes) * 100
}

// SavedPercent is SavedBytes as a percentage of the originals' size.
func (s Summary) SavedPercent() float64 {
	if s.OriginalBytes == 0 {
		return 0
	}
	return float64(s.SavedBytes()) / float64(s.OriginalBytes) * 100
}

// Summarize totals a plan.
func Summarize(p *Plan) Summary {
	s := Summary{Warnings: len(p.Warnings)}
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
		case AlreadyDone:
			s.AlreadyDone++
		case Error:
			s.Errors++
		}
		switch d.Outcome {
		case Moved:
			s.Moved++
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

// IsReportFile reports whether name is one of the reports or run logs
// filecompare writes (compare, dry run and encode), which scans ignore.
func IsReportFile(name string) bool {
	ext := strings.ToLower(filepath.Ext(name))
	return strings.HasPrefix(name, "filecompare-") && (ext == ".html" || ext == ".csv" || ext == ".jsonl" || ext == ".log")
}
