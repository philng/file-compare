package engine

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/philng/file-compare/internal/safety"
)

// LogPrefix starts the name of every run log written by a move run.
const LogPrefix = "filecompare-"

// LogName returns the prefix for a run's log file, matching its reports.
func LogName(dryRun bool) string {
	if dryRun {
		return LogPrefix + "dryrun"
	}
	return LogPrefix + "report"
}

// Execute moves each winner into the Output folder. With dryRun nothing is
// written. Files already in Output are skipped, never overwritten, so a run
// can be safely repeated or resumed.
func Execute(plan *Plan, dryRun bool, progress ProgressFunc) {
	_ = Run(context.Background(), plan, RunOptions{DryRun: dryRun, OnEvent: func(e Event) {
		if progress != nil && e.Kind == FileFinished {
			progress(e.Index, e.Total, e.Decision)
		}
	}})
}

// SpaceCheck says whether Output's drive has room for the planned moves.
type SpaceCheck struct {
	// Needed is the total size of winners that must be copied onto Output's
	// drive. Moves within one drive are renames and need no space.
	Needed int64
	// Free is the space available on Output's drive, if Known.
	Free  int64
	Known bool
}

// Enough reports whether the moves fit, or true when free space is unknown.
func (s SpaceCheck) Enough() bool { return !s.Known || s.Needed <= s.Free }

// freeSpace and sameDrive are variables so tests can simulate a full or
// separate drive.
var (
	freeSpace = safety.FreeSpace
	sameDrive = safety.SameDrive
)

// CheckSpace works out how much space the plan's moves need on Output's
// drive and how much is free.
func CheckSpace(p *Plan) SpaceCheck {
	var s SpaceCheck
	for _, d := range p.Decisions {
		if d.Dest == "" || d.Winner == nil {
			continue
		}
		if _, err := os.Lstat(d.Dest); err == nil {
			continue // will be skipped
		}
		if same, err := sameDrive(d.Winner.Path, p.OutputRoot); err == nil && same {
			continue
		}
		s.Needed += d.Winner.Size
	}
	if free, err := freeSpace(p.OutputRoot); err == nil {
		s.Free, s.Known = free, true
	}
	return s
}

// ErrNotEnoughSpace is returned by Run when Output's drive is too small.
var ErrNotEnoughSpace = errors.New("not enough free space")

// Run is Execute with cancellation and byte-level progress events.
//
// A real (not dry) run first locks the Original, New and Output folders so
// no other run can work on them at the same time, finishes or rolls back
// any move an earlier run left half-done (see recoverMoves), and checks
// that Output's drive has room. If any of that fails nothing is moved and
// the error is returned.
//
// When ctx is cancelled a cross-drive copy in progress is abandoned (its
// partial temp file is removed and the source is left in place), the
// remaining files are marked Cancelled, and ctx.Err() is returned.
func Run(ctx context.Context, plan *Plan, opts RunOptions) error {
	plan.DryRun = opts.DryRun
	log := opts.Log
	emit := func(e Event) {
		if opts.OnEvent != nil {
			opts.OnEvent(e)
		}
	}
	logDecisions(plan, log)
	var todo []*Decision
	var runTotal int64
	for _, d := range plan.Decisions {
		if d.Dest != "" {
			todo = append(todo, d)
			runTotal += d.Winner.Size
		}
	}
	stop := func(reason string, err error) error {
		for _, d := range todo {
			d.Outcome = NotMoved
			d.addNote("Run stopped before moving anything: " + reason)
		}
		log.Event("error", "", "Run stopped before moving anything: "+reason, nil)
		return err
	}

	if err := ctx.Err(); err != nil {
		cancelMoves(todo, log)
		return err
	}
	recovered := map[string]string{}
	if !opts.DryRun && len(todo) > 0 {
		unlock, skipped, err := safety.Lock("filecompare move", plan.OriginalRoot, plan.NewRoot, plan.OutputRoot)
		if err != nil {
			return stop(err.Error(), err)
		}
		defer unlock()
		for _, s := range skipped {
			log.Event("warning", "", "Could not lock "+s+" (read-only?); continuing without its lock", nil)
		}
		recovered = recoverMoves(log, plan.OutputRoot, logDirOf(log))
		space := CheckSpace(plan)
		if space.Known {
			log.Event("space", "", fmt.Sprintf("Needs %s on Output's drive, %s free", HumanSize(space.Needed), HumanSize(space.Free)),
				map[string]int64{"needed": space.Needed, "free": space.Free})
		}
		if !space.Enough() {
			err := fmt.Errorf("%w: the moves need %s on Output's drive but only %s is free",
				ErrNotEnoughSpace, HumanSize(space.Needed), HumanSize(space.Free))
			return stop(err.Error(), err)
		}
	}

	var runDone int64
	for i, d := range todo {
		ev := Event{Index: i + 1, Total: len(todo), Decision: d, FileTotal: d.Winner.Size, RunTotal: runTotal}
		if err := ctx.Err(); err != nil {
			cancelMoves(todo[i:], log)
			return err
		}
		ev.Kind, ev.RunDone = FileStarted, runDone
		emit(ev)
		_, srcErr := os.Lstat(d.Winner.Path)
		_, destErr := os.Lstat(d.Dest)
		switch note, ok := recovered[d.Dest]; {
		case ok && errors.Is(srcErr, os.ErrNotExist):
			d.Outcome = Moved
			d.addNote(note)
		case destErr == nil:
			d.Outcome = SkippedExists
			d.addNote("Output file already exists, not overwritten")
			log.Event("skip", d.Name(), "Output file already exists, not overwritten", nil)
		case opts.DryRun:
			d.Outcome = Planned
		default:
			base := runDone
			res, err := moveFile(ctx, d.Winner.Path, d.Dest, log, func(n int64) {
				ev.Kind, ev.FileDone, ev.RunDone = BytesCopied, n, base+n
				emit(ev)
			})
			switch {
			case err == nil && res.removeErr == nil:
				d.Outcome = Moved
				if !res.renamed {
					d.addNote("Copied across drives and verified by checksum")
				}
			case err == nil:
				d.Outcome = Copied
				d.addNote("Copied to Output and verified, but the source file could not be removed: " + errText(res.removeErr))
			case ctx.Err() != nil:
				d.Outcome = Cancelled
				d.addNote("Move cancelled; source untouched, partial copy removed")
			default:
				d.Outcome = Failed
				d.addNote("Move failed: " + err.Error())
				log.Event("error", d.Name(), "Move failed: "+err.Error(), nil)
			}
		}
		runDone += d.Winner.Size
		ev.Kind, ev.FileDone, ev.RunDone = FileFinished, d.Winner.Size, runDone
		emit(ev)
		if d.Outcome == Cancelled {
			cancelMoves(todo[i+1:], log)
			return ctx.Err()
		}
	}
	return nil
}

func cancelMoves(rest []*Decision, log *safety.RunLog) {
	for _, d := range rest {
		d.Outcome = Cancelled
		d.addNote("Run cancelled before this file")
	}
	if len(rest) > 0 {
		log.Event("cancel", "", fmt.Sprintf("Run cancelled; %d files not moved", len(rest)), nil)
	}
}

func logDirOf(log *safety.RunLog) string {
	if log.Path() == "" {
		return ""
	}
	return filepath.Dir(log.Path())
}

// Reason explains a decision in one sentence, for the run log.
func Reason(d *Decision, threshold float64) string {
	switch d.Status {
	case KeepNew:
		c, _ := d.CompressionPercent()
		return fmt.Sprintf("Kept AV1: original %s, AV1 %s, %.1f%% smaller (more than the %g%% threshold)",
			HumanSize(d.Original.Size), HumanSize(d.New.Size), c, threshold)
	case KeepOriginal:
		r := fmt.Sprintf("Kept original: original %s, AV1 %s", HumanSize(d.Original.Size), HumanSize(d.New.Size))
		if c, ok := d.CompressionPercent(); ok {
			r += fmt.Sprintf(", %.1f%% smaller", c)
		}
		return r + ". " + d.Note
	default:
		if d.Note == "" {
			return d.Status.Label()
		}
		return d.Status.Label() + ": " + d.Note
	}
}

func logDecisions(p *Plan, log *safety.RunLog) {
	if log == nil {
		return
	}
	for _, w := range p.Warnings {
		log.Event("warning", w.Rel, w.Folder+": "+w.Message, nil)
	}
	for _, d := range p.Decisions {
		data := map[string]any{"status": string(d.Status)}
		if d.Original != nil {
			data["original"], data["original_bytes"] = d.Original.Path, d.Original.Size
		}
		if d.New != nil {
			data["new"], data["new_bytes"] = d.New.Path, d.New.Size
		}
		if d.Dest != "" {
			data["dest"] = d.Dest
		}
		log.Event("decide", d.Name(), Reason(d, p.ThresholdPercent), data)
	}
}

// recoverMoves finishes or rolls back moves that an earlier run, which
// crashed or lost power, logged as started but never finished. It looks
// at unfinished run logs in Output and in the log folder. For each step:
//
//   - its partial temp copy, if any, is removed (it is ours);
//   - if the copy had been fully written and verified (Copied) and the file
//     in Output still has that checksum, as does the source, the source is
//     removed, completing the move;
//   - if the source is gone and the file is in Output, the move had
//     finished;
//   - otherwise the source is left untouched and the step is abandoned, so
//     this run's plan moves it again from scratch.
//
// It returns, by destination, a note for each move it completed.
func recoverMoves(log *safety.RunLog, dirs ...string) map[string]string {
	done := map[string]string{}
	var search []string
	for _, d := range dirs {
		if d != "" {
			search = append(search, d)
		}
	}
	pending, logs, err := safety.PendingSteps(LogPrefix, search...)
	if err != nil {
		log.Event("warning", "", "Could not read earlier run logs: "+err.Error(), nil)
		return done
	}
	byLog := map[string][]safety.Record{}
	for _, p := range pending {
		if p.Op != "move" || p.Log == log.Path() {
			continue
		}
		r := p.Record
		end := safety.Record{Op: r.Op, Src: r.Src, Dest: r.Dest, Size: r.Size, SHA256: r.SHA256}
		_ = os.Remove(partialPath(r.Dest))
		_, srcErr := os.Lstat(r.Src)
		_, destErr := os.Lstat(r.Dest)
		srcGone := errors.Is(srcErr, os.ErrNotExist)
		switch {
		case destErr == nil && srcGone:
			end.State, end.Msg = safety.Done, "Move had finished before the interruption"
			done[r.Dest] = "Move interrupted by a crash had already finished"
		case destErr == nil && srcErr == nil && r.State == safety.Copied && r.SHA256 != "":
			destSum, err1 := safety.HashFile(r.Dest)
			srcSum, err2 := safety.HashFile(r.Src)
			if err1 == nil && err2 == nil && destSum == r.SHA256 && srcSum == r.SHA256 {
				if err := os.Remove(r.Src); err != nil {
					end.State, end.Msg = safety.Abandoned, "Verified copy in Output, but the source could not be removed: "+errText(err)
				} else {
					end.State, end.Msg = safety.Done, "Finished after a crash: copy re-verified, source removed"
					done[r.Dest] = "Finished a move interrupted by a crash (copy re-verified by checksum)"
				}
			} else {
				end.State, end.Msg = safety.Abandoned, "Checksums no longer match; both files left as they are"
			}
		case destErr == nil:
			end.State, end.Msg = safety.Abandoned, "Both files exist but the copy was never verified; both left as they are"
		default:
			end.State, end.Msg = safety.Abandoned, "Not finished before the interruption; source untouched, will be moved again"
		}
		log.Event("recover", r.Dest, end.Msg, map[string]string{"src": r.Src, "from_log": p.Log})
		byLog[p.Log] = append(byLog[p.Log], end)
	}
	for _, l := range logs {
		if l == log.Path() {
			continue
		}
		if err := safety.MarkRecovered(l, byLog[l], "Recovered by a later run: "+log.Path()); err != nil {
			log.Event("warning", "", "Could not mark "+l+" as recovered: "+err.Error(), nil)
		}
	}
	return done
}

const copyChunk = 4 << 20

type moveResult struct {
	renamed   bool  // moved with a rename (same drive)
	removeErr error // copied across drives, but removing the source failed
}

// renameFile is os.Rename; tests replace it to simulate moving across drives.
var renameFile = os.Rename

// moveFile moves src to dest without ever overwriting dest. On the same
// drive this is an instant rename. Otherwise (or if the rename is refused)
// the file is copied through a temporary name while its SHA-256 is worked
// out, the copy is read back and must have the same size and checksum, and
// only then is the source removed. If anything goes wrong before that point
// the source is left untouched. Each step is logged and flushed to disk
// first, so a crash can be finished or rolled back by a later run.
func moveFile(ctx context.Context, src, dest string, log *safety.RunLog, progress func(int64)) (res moveResult, err error) {
	if err := ctx.Err(); err != nil {
		return moveResult{}, err
	}
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return moveResult{}, err
	}
	info, err := os.Stat(src)
	if err != nil {
		return moveResult{}, err
	}
	if _, err := os.Lstat(dest); err == nil {
		return moveResult{}, fmt.Errorf("%s already exists", dest)
	}
	step := safety.Record{Op: "move", Src: src, Dest: dest, Size: info.Size(), State: safety.Started}
	if err := log.Step(step); err != nil {
		return moveResult{}, fmt.Errorf("could not write the run log, so nothing was moved: %w", err)
	}
	defer func() {
		step.State, step.Msg = safety.Done, "Renamed (same drive)"
		switch {
		case err != nil:
			step.State, step.Msg = safety.Abandoned, "Source untouched: "+err.Error()
		case res.removeErr != nil:
			step.Msg = "Copied and verified; source could not be removed: " + errText(res.removeErr)
		case !res.renamed:
			step.Msg = "Copied, verified by checksum, source removed"
		}
		_ = log.Step(step)
	}()
	if err := renameFile(src, dest); err == nil {
		res.renamed = true
		if progress != nil {
			progress(info.Size())
		}
		return res, nil
	}
	// Different drive (or rename refused): copy, verify, then remove.
	sum, err := copyFile(ctx, src, dest, progress, func(sum string) error {
		step.State, step.SHA256 = safety.Copied, sum
		return log.Step(step)
	})
	if err != nil {
		return moveResult{}, err
	}
	step.SHA256 = sum
	out, err := os.Stat(dest)
	if err != nil {
		return moveResult{}, err
	}
	if out.Size() != info.Size() {
		_ = os.Remove(dest) // our own copy, just verified as ours
		return moveResult{}, fmt.Errorf("copy is %d bytes but the source is %d; source kept", out.Size(), info.Size())
	}
	res.removeErr = os.Remove(src)
	return res, nil
}

// copyFile copies through a temporary name so an interrupted copy never
// leaves a half-written file under the final name. It hashes what it reads
// from src, then reads the finished temp file back and compares checksums,
// so silent corruption on the way (a flaky USB drive or network share) is
// caught before the copy takes the final name. verified is called with
// the checksum after that check and before the rename. It keeps the
// source's modification time and checks ctx between chunks.
func copyFile(ctx context.Context, src, dest string, progress func(int64), verified func(sum string) error) (sum string, err error) {
	if err := os.MkdirAll(filepath.Dir(dest), 0o755); err != nil {
		return "", err
	}
	in, err := os.Open(src)
	if err != nil {
		return "", err
	}
	defer func() { _ = in.Close() }()
	info, err := in.Stat()
	if err != nil {
		return "", err
	}
	tmp := partialPath(dest)
	out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o644)
	if err != nil {
		return "", err
	}
	closed := false
	defer func() {
		if err != nil {
			if !closed {
				_ = out.Close()
			}
			_ = os.Remove(tmp) // only ever our own partial temp file
		}
	}()
	h := safety.NewHash()
	buf := make([]byte, copyChunk)
	var done int64
	for {
		if err = ctx.Err(); err != nil {
			return "", err
		}
		n, rerr := in.Read(buf)
		if n > 0 {
			h.Write(buf[:n])
			if _, err = out.Write(buf[:n]); err != nil {
				return "", err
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
			return "", err
		}
	}
	if err = out.Sync(); err != nil {
		return "", err
	}
	closed = true
	if err = out.Close(); err != nil {
		return "", err
	}
	sum = safety.Sum(h)
	got, err := hashFile(tmp)
	if err != nil {
		return "", err
	}
	if got != sum {
		err = errors.New("the copy's checksum does not match the source (data corrupted while copying); source kept")
		return "", err
	}
	if verified != nil {
		if err = verified(sum); err != nil {
			return "", err
		}
	}
	if _, statErr := os.Lstat(dest); statErr == nil {
		err = fmt.Errorf("%s appeared during copy", dest)
		return "", err
	}
	if err = os.Rename(tmp, dest); err != nil {
		return "", err
	}
	_ = os.Chtimes(dest, info.ModTime(), info.ModTime())
	return sum, nil
}

// hashFile is safety.HashFile; tests replace it to simulate corruption.
var hashFile = safety.HashFile

// OpenRunLog starts the log for a run of plan in dir, named like its
// reports (filecompare-report-<when>.jsonl, or filecompare-dryrun-... for a
// dry run). version is recorded on the first line.
func OpenRunLog(plan *Plan, dir string, dryRun bool, when time.Time, version string) (*safety.RunLog, error) {
	return safety.OpenRunLog(dir, LogName(dryRun), when, map[string]any{
		"version": version, "dry_run": dryRun,
		"original": plan.OriginalRoot, "new": plan.NewRoot, "output": plan.OutputRoot,
		"threshold_percent": plan.ThresholdPercent,
	})
}

// CloseRunLog writes the run's totals and closes the log. runErr is the
// error Run returned, if any.
func CloseRunLog(log *safety.RunLog, plan *Plan, runErr error) error {
	s := Summarize(plan)
	msg := fmt.Sprintf("Finished: %d moved, %d failed, %d skipped (already in Output), %d errors; AV1 compression %.1f%%, saved %s",
		s.Moved+s.Copied, s.Failed, s.SkippedExists, s.Errors, s.CompressionPercent(), HumanSize(s.SavedBytes()))
	if plan.DryRun {
		msg = fmt.Sprintf("Dry run finished: %d would move; AV1 compression %.1f%%, would save %s",
			s.Planned, s.CompressionPercent(), HumanSize(s.SavedBytes()))
	}
	if runErr != nil {
		msg += "; stopped: " + runErr.Error()
	}
	return log.Close(msg, s)
}
