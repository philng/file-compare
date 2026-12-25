// Command filecompare compares an Original folder with a New (AV1 re-encoded)
// folder and moves the better file for each name into an Output folder.
// It runs anywhere Go does, including headless Linux servers.
package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"runtime/debug"
	"strings"
	"time"

	"github.com/charmbracelet/x/term"

	"github.com/philng/file-compare/engine"
	"github.com/philng/file-compare/internal/browser"
	"github.com/philng/file-compare/internal/fftools"
	"github.com/philng/file-compare/internal/settings"
	"github.com/philng/file-compare/tui"
)

// Overridable in tests.
var (
	interactive = func() bool { return term.IsTerminal(os.Stdin.Fd()) && term.IsTerminal(os.Stdout.Fd()) }
	startTUI    = func(cfg tui.Config) error { return tui.Run(cfg) }
)

// version is set by the release build (-X main.version=...).
var version = ""

// currentVersion is the release version, else the module version from
// `go install ...@vX`, else "dev".
func currentVersion() string {
	if version != "" {
		return version
	}
	if info, ok := debug.ReadBuildInfo(); ok && info.Main.Version != "" && info.Main.Version != "(devel)" {
		return strings.TrimPrefix(info.Main.Version, "v")
	}
	return "dev"
}

type extList []string

func (e *extList) String() string     { return strings.Join(*e, ",") }
func (e *extList) Set(v string) error { *e = append(*e, strings.Split(v, ",")...); return nil }

// onlyList is -only: one name or pattern each time, as names can hold
// commas. A path may be typed with the system's own separators.
type onlyList []string

func (o *onlyList) String() string     { return strings.Join(*o, ", ") }
func (o *onlyList) Set(v string) error { *o = append(*o, filepath.ToSlash(v)); return nil }

const usage = `Usage: filecompare                            (opens the terminal UI)
       filecompare [options] ORIGINAL NEW OUTPUT
       filecompare encode [options] ORIGINAL NEW [OUTPUT]   (see filecompare encode -h)
       filecompare queue [add|run|remove|retry|clear]      (encode whole folders one after another)
       filecompare setup-ffmpeg [options]                  (install the ffmpeg encode needs)
       filecompare dashboard NEW                           (rebuild NEW's telemetry dashboard)
       filecompare pause [--now] NEW / resume NEW          (pause the encode running into NEW, or carry on)

Compares the ORIGINAL folder with the NEW (AV1 re-encoded) folder. Files are
paired by name and subfolder, ignoring extension. The new file is moved to
OUTPUT, unless the original is no more than %g%% (-threshold) larger than it, in
which case the original is moved. The other copy stays where it is, nothing
is deleted outright, and nothing already in OUTPUT is overwritten. Use
--dry-run first to preview. An HTML and CSV report is written at the end.

Options:
`

func line(d *engine.Decision) string {
	if d.IsPair() {
		p, _ := d.SavedPercent()
		c, _ := d.CompressionPercent()
		return fmt.Sprintf("%-22s %s  [original %s, AV1 %s (compression %.1f%%), kept %s, saved %.1f%%]  %s", d.Status.Label(), d.Name(),
			engine.HumanSize(d.Original.Size), engine.HumanSize(d.New.Size), c, engine.HumanSize(d.Winner.Size), p,
			strings.ReplaceAll(string(d.Outcome), "_", " "))
	}
	return fmt.Sprintf("%-22s %s  %s", d.Status.Label(), d.Name(), d.Note)
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 && args[0] == "encode" {
		return runEncode(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "queue" {
		return runQueue(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "setup-ffmpeg" {
		return runSetupFFmpeg(args[1:], stdout, stderr)
	}
	if len(args) > 0 && args[0] == "dashboard" {
		return runDashboard(args[1:], stdout, stderr)
	}
	if len(args) > 0 && (args[0] == "pause" || args[0] == "resume") {
		return runPause(args[1:], args[0] == "resume", stdout, stderr)
	}
	fs := flag.NewFlagSet("filecompare", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintf(stderr, usage, engine.DefaultThresholdPercent)
		fs.PrintDefaults()
	}
	var exts extList
	dryRun := fs.Bool("dry-run", false, "preview the decisions and write the report without copying anything")
	fs.BoolVar(dryRun, "n", false, "shorthand for -dry-run")
	threshold := fs.Float64("threshold", engine.DefaultThresholdPercent, "keep the original if it is at most this `percent` larger than the new file")
	includeMissing := fs.Bool("include-missing", false, "also move originals that have no re-encoded file, so OUTPUT is a complete library")
	fs.Var(&exts, "ext", "only consider this `extension` (repeatable or comma-separated); default: common video types")
	allFiles := fs.Bool("all-files", false, "consider every file regardless of extension")
	reportDir := fs.String("report-dir", "", "where to write the HTML/CSV report (default: OUTPUT)")
	quiet := fs.Bool("quiet", false, "only print the summary")
	fs.BoolVar(quiet, "q", false, "shorthand for -quiet")
	showVersion := fs.Bool("version", false, "print the version and exit")
	defaults := fs.Bool("defaults", false, "ignore the threshold and include-missing settings saved in the app (by default flags override them)")

	if err := fs.Parse(reorder(args)); err != nil {
		return 2
	}
	if *showVersion {
		fmt.Fprintln(stdout, "filecompare", currentVersion())
		return 0
	}
	if fs.NArg() == 0 {
		// No folders given: open the terminal UI.
		if !interactive() {
			fs.Usage()
			return 2
		}
		cfg := tui.Config{
			Options: engine.Options{ThresholdPercent: *threshold, Extensions: exts, AllFiles: *allFiles, IncludeMissing: *includeMissing},
			Store:   settings.DefaultStore(),
			Version: currentVersion(),
			// The encode screens serve New's dashboard while the app is
			// open, on this computer only.
			ServeDashboard: appDashboard(),
			OpenURL:        browser.Open,
			Queue:          settings.DefaultQueue(),
		}
		tools := fftools.Resolve("", "")
		cfg.Encode.FFmpeg, cfg.Encode.FFprobe = tools.FFmpeg, tools.FFprobe
		if pin, ok := fftools.CurrentPin(); ok {
			cfg.SetupFFmpeg = func(ctx context.Context, progress func(done, total int64)) (fftools.Tools, error) {
				return fftools.Install(ctx, pin, fftools.InstallOptions{Progress: progress, Verify: verifyTools})
			}
		}
		fs.Visit(func(f *flag.Flag) { cfg.ThresholdSet = cfg.ThresholdSet || f.Name == "threshold" })
		if err := startTUI(cfg); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		return 0
	}
	if fs.NArg() != 3 {
		fs.Usage()
		return 2
	}
	original, newDir, output := fs.Arg(0), fs.Arg(1), fs.Arg(2)
	// The app's saved settings are the starting point; flags override them.
	given := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { given[f.Name] = true })
	saved, savedNote := loadSaved(*defaults, stderr)
	if !given["threshold"] && saved.ThresholdPercent > 0 && saved.ThresholdPercent != *threshold {
		*threshold, savedNote = saved.ThresholdPercent, true
	}
	if !given["include-missing"] && saved.IncludeMissing && !*includeMissing {
		*includeMissing, savedNote = true, true
	}
	if savedNote && !*quiet {
		fmt.Fprintf(stdout, "Rule: keep the original if it is within %g%% of the AV1 size; include originals with no AV1: %v\n%s\n\n",
			*threshold, *includeMissing, savedSettingsNote)
	}

	plan, err := engine.BuildPlan(original, newDir, output, engine.Options{
		ThresholdPercent: *threshold, Extensions: exts, AllFiles: *allFiles, IncludeMissing: *includeMissing,
	})
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 2
	}
	if *dryRun && !*quiet {
		fmt.Fprintln(stdout, "DRY RUN: nothing will be moved.")
		fmt.Fprintln(stdout)
	}
	dir := *reportDir
	if dir == "" {
		dir = output
	}
	now := time.Now()
	runLog, logErr := engine.OpenRunLog(plan, dir, *dryRun, now, currentVersion())
	if logErr != nil && !*dryRun {
		// The log is also the crash journal: never move files without it.
		fmt.Fprintln(stderr, "error: could not create the run log, so nothing was moved:", logErr)
		return 1
	}
	ctx, stopSignals := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stopSignals()
	runErr := engine.Run(ctx, plan, engine.RunOptions{DryRun: *dryRun, Log: runLog, OnEvent: func(e engine.Event) {
		if e.Kind == engine.FileFinished && !*quiet {
			fmt.Fprintf(stdout, "[%d/%d] %s\n", e.Index, e.Total, line(e.Decision))
		}
	}})
	if runErr != nil {
		fmt.Fprintln(stderr, "error:", runErr)
	}
	if err := engine.CloseRunLog(runLog, plan, runErr); err != nil && logErr == nil {
		fmt.Fprintln(stderr, "error writing run log:", err)
	}
	if !*quiet {
		for _, d := range plan.Decisions {
			if d.Dest == "" {
				fmt.Fprintln(stdout, line(d))
			}
		}
	}
	for _, w := range plan.Warnings {
		// Always shown, even with -quiet: these files were not compared.
		fmt.Fprintf(stdout, "%-22s %s  %s\n", "Warning ("+w.Folder+")", w.Path, w.Message)
	}

	s := engine.Summarize(plan)
	htmlPath, csvPath, err := engine.WriteReports(plan, dir, now)

	fmt.Fprintln(stdout)
	fmt.Fprintf(stdout, "Matched pairs:          %d\n", s.Pairs)
	fmt.Fprintf(stdout, "  AV1 kept:             %d\n", s.KeptNew)
	fmt.Fprintf(stdout, "  Originals kept:       %d\n", s.KeptOriginal)
	fmt.Fprintf(stdout, "Missing from New:       %d\n", s.MissingNew)
	fmt.Fprintf(stdout, "Missing from Original:  %d\n", s.MissingOriginal)
	if s.AlreadyDone > 0 {
		fmt.Fprintf(stdout, "Already in Output:      %d\n", s.AlreadyDone)
	}
	fmt.Fprintf(stdout, "Errors:                 %d\n", s.Errors+s.Failed)
	fmt.Fprintf(stdout, "Skipped (warnings):     %d\n", s.Warnings)
	if *dryRun {
		if sp := engine.CheckSpace(plan); sp.Known {
			fmt.Fprintf(stdout, "Space needed in Output: %s (%s free)", engine.HumanSize(sp.Needed), engine.HumanSize(sp.Free))
			if !sp.Enough() {
				fmt.Fprint(stdout, "  NOT ENOUGH SPACE: a real run would refuse to start")
			}
			fmt.Fprintln(stdout)
		}
		fmt.Fprintf(stdout, "Would move:             %d", s.Planned)
	} else {
		fmt.Fprintf(stdout, "Moved:                  %d", s.Moved)
		if s.Copied > 0 {
			fmt.Fprintf(stdout, "  (copied but source not removed: %d)", s.Copied)
		}
	}
	fmt.Fprintf(stdout, "  (skipped, already in Output: %d)\n", s.SkippedExists)
	fmt.Fprintf(stdout, "AV1 compression:        %.1f%% (%s of AV1 files vs %s of originals)\n",
		s.CompressionPercent(), engine.HumanSize(s.NewBytes), engine.HumanSize(s.OriginalBytes))
	fmt.Fprintf(stdout, "Space saved:            %s of %s (%.1f%%)\n",
		engine.HumanSize(s.SavedBytes()), engine.HumanSize(s.OriginalBytes), s.SavedPercent())
	if err != nil {
		fmt.Fprintln(stderr, "error writing report:", err)
		return 1
	}
	fmt.Fprintf(stdout, "Report:                 %s\n                        %s\n", htmlPath, csvPath)
	if p := runLog.Path(); p != "" {
		fmt.Fprintf(stdout, "Log:                    %s\n", p)
	}
	if runErr != nil || s.Errors > 0 || s.Failed > 0 {
		return 1
	}
	return 0
}

// reorder moves flags ahead of positional arguments so that options can be
// given after the folders, e.g. "filecompare a b c --dry-run".
func reorder(args []string) []string {
	takesValue := map[string]bool{"threshold": true, "ext": true, "report-dir": true}
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && a != "-" {
			flags = append(flags, a)
			name := strings.TrimLeft(a, "-")
			if takesValue[name] && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
			continue
		}
		pos = append(pos, a)
	}
	return append(append(flags, "--"), pos...)
}

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

const savedSettingsNote = "Using the settings saved in the app (s on its screens); flags override them, and -defaults ignores them."

// loadSaved reads the app's saved settings, unless ignore is set. A file
// that can't be read is reported and ignored. The note result is always
// false: callers set it when a saved value changes something.
func loadSaved(ignore bool, stderr io.Writer) (settings.Settings, bool) {
	if ignore {
		return settings.Settings{}, false
	}
	s, err := settings.DefaultStore().Load()
	if err != nil {
		fmt.Fprintln(stderr, "warning: ignoring the app's saved settings:", err)
		return settings.Settings{}, false
	}
	return s, false
}
