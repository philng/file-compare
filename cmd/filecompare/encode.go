package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strconv"
	"strings"
	"time"

	"github.com/philng/file-compare/engine"
	"github.com/philng/file-compare/internal/fftools"
	"github.com/philng/file-compare/internal/safety"
	"github.com/philng/file-compare/internal/tablestyle"
)

// enableColor turns on colours in the console if it can (a variable so
// tests can stand in for a console).
var enableColor = enableConsoleColor

const encodeUsage = `Usage: filecompare encode [options] ORIGINAL NEW [OUTPUT]

Encodes each video in ORIGINAL to AV1 (SVT-AV1, 10-bit, MKV) with ffmpeg and
writes it to NEW under the same name and subfolder, ready for comparison.
Audio, subtitles and chapters are copied unchanged. Files that already have a
match in NEW, or in OUTPUT if given (moved there by an earlier comparison),
are skipped, so an interrupted run can simply be started again. Ctrl+C stops
cleanly and removes the half-written file.

-only encodes just the files, folders or patterns it names; give it once for
each. Without a slash a name matches anywhere in ORIGINAL, with one it is a
path from the top (/a.mkv is only the a.mkv at the top).

Quality is chosen per file by target-quality search: short samples are
encoded and scored with VMAF until the highest CRF that still reaches
-target-vmaf is found. Similar files (episodes of a season) reuse the CRF
found for the first one after checking a single sample, and every result is
remembered in NEW/.filecompare-cache.json for reruns. Give -crf N (or -target-vmaf 0) to turn the search off
and use one fixed CRF for every file.

Presets (-preset):
  small     %s
  strict    %s
Any option below overrides the preset.

Needs ffmpeg with libsvtav1 (and libvmaf for the search) and ffprobe.

Options:
`

// encodeRequest is what `filecompare encode` (or `queue add`) was asked:
// the folders, the settings and how to run.
type encodeRequest struct {
	original, newDir, output, reportDir string
	opts                                engine.EncodeOptions
	tools                               fftools.Tools
	dryRun, estimate, clips, quiet      bool
	// savedNote: the app's saved settings changed something.
	savedNote bool
}

func runEncode(args []string, stdout, stderr io.Writer) int {
	req, code := parseEncodeArgs("filecompare encode", encodeUsage, args, stderr)
	if req == nil {
		return code
	}
	plan, err := engine.BuildEncodePlan(req.original, req.newDir, req.output, req.opts)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 2
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	code, _ = encodePlan(ctx, req, plan, stdout, stderr)
	return code
}

// parseEncodeArgs reads encode's options and folders, with the app's
// saved settings as the starting point. On a mistake it returns nil and
// the exit code, having said why.
func parseEncodeArgs(name, usage string, args []string, stderr io.Writer) (*encodeRequest, int) {
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintf(stderr, usage, engine.PresetSmall.Describe(), engine.PresetStrict.Describe())
		fs.PrintDefaults()
	}
	def := engine.DefaultEncodeOptions()
	preset := fs.String("preset", string(engine.PresetSmall), "`name` of the defaults to start from: small or strict")
	targetVMAF := fs.Float64("target-vmaf", def.TargetVMAF, "VMAF `score` each file should reach (0 turns the search off)")
	crf := fs.Int("crf", def.CRF, "fixed CRF for every file; turns the search off (lower = better quality, bigger)")
	speed := fs.Int("speed", def.Preset, "SVT-AV1 preset `0-13` for every file (lower is slower and smaller); without it each file starts at 4 and goes to 6 or 8 if it would go over its time budget")
	temporalFilter := fs.Bool("temporal-filter", def.TemporalFilter, "keep SVT-AV1's temporal filtering on: smaller files, but softer fine texture such as skin; -temporal-filter=false for high-quality sources")
	grain := fs.String("film-grain", "", "film-grain synthesis `level` 0-50, or keep (no synthesis, keep the real grain; bigger files)")
	lowMargin := fs.Float64("low-vmaf-margin", def.LowVMAFMargin, "the worst 5% of frames must score at least -target-vmaf minus this")
	minCRF := fs.Int("min-crf", def.MinCRF, "lowest CRF the search may choose")
	maxCRF := fs.Int("max-crf", def.MaxCRF, "highest CRF the search may choose")
	samples := fs.Int("samples", def.Samples, "number of samples per file for the search")
	sampleEvery := fs.Float64("sample-every", def.SampleEveryMinutes, "give long files one sample per this many `minutes` of running time, at least -samples and at most 6 (0 turns it off)")
	nearMissVMAF := fs.Float64("near-miss-vmaf", def.NearMissVMAF, "keep a file that falls short in the quality check by at most this many `points` on the mean (and -near-miss-low on the worst 5%) instead of redoing it, when its encode took -near-miss-minutes or more (0 turns it off)")
	nearMissLow := fs.Float64("near-miss-low", def.NearMissLow, "with -near-miss-vmaf, how many `points` the worst 5% may fall short")
	nearMissMinutes := fs.Float64("near-miss-minutes", def.NearMissMinutes, "with -near-miss-vmaf, the shortest full encode, in `minutes`, whose near misses are kept (0: every file)")
	redoStep := fs.Bool("redo-step", def.RedoStep, "a first redo steps down to the CRF the samples' scores point to instead of searching again (false: always search again)")
	target4K := fs.Float64("4k-target-plus", def.Target4KPlus, "raise the target by this many `points` for 4K sources (longer side over 2560), whose VMAF model forgives more (0 keeps the same target)")
	tf4K := fs.Bool("4k-temporal-filter", def.TemporalFilter4K, "keep temporal filtering on for 4K sources too (by default it's off for them; a folder's temporal-filter= still wins)")
	sampleSecs := fs.Float64("sample-seconds", def.SampleSeconds, "length of each sample in `seconds`")
	sampleShare := fs.Float64("max-sample-share", def.MaxSampleShare, "cap each file's samples at this `share` of its running time (shorter samples, down to 10 s, then fewer; 0 = no cap)")
	threshold := fs.Float64("threshold", def.ThresholdPercent, "the comparison's threshold `percent`: with the search on, files predicted to lose the comparison are not encoded")
	alwaysEncode := fs.Bool("always-encode", false, "encode every file, even small, lean or predicted to lose the comparison")
	minSizeMB := fs.Float64("min-size-mb", float64(def.MinSizeBytes)/(1<<20), "skip files smaller than this many `MB` (0 encodes all sizes)")
	leanBPP := fs.Float64("lean-bpp", def.LeanBitsPerPixel, "skip files already below this many `bits` per pixel per frame (H.264 scale; HEVC/VP9 count 0.6×, MPEG-2 1.6×); 0 turns it off")
	searchAim := fs.Float64("search-aim", def.SearchAim, "aim the search's guesses this many `points` above the target, so picks land in the upper part of the close-enough range (any CRF reaching the target still passes; 0: aim at the target itself)")
	rescorePick := fs.Bool("rescore-pick", def.RescorePick, "score the search's pick again on every frame (it scores every 3rd while searching), stepping down if it falls short there")
	startSample := fs.Float64("start-sample", def.StartSampleSeconds, "also sample this many `seconds` at the very start of each file, where its worst stretch often is; it counts for its own share of the file (0 turns it off)")
	startSampleMin := fs.Float64("start-sample-min", def.StartSampleMinMinutes, "leave the start sample out of files shorter than this many `minutes` (0, the default: every file gets one)")
	spreadMargin := fs.Float64("spread-margin", def.SpreadMargin, "make the samples' mean beat the target by this `multiple` of how far apart the samples' own means are, since samples that disagree pin the file down less well (0 turns it off)")
	startMargin := fs.Float64("start-margin", def.StartMargin, "make the samples' mean beat the target by this `multiple` of how far the start sample's mean trails the other samples', since a weak start often means the samples missed the file's hardest parts (0 turns it off)")
	maxRaise := fs.Float64("max-raise", def.MaxRaise, "raise the bar above the target by at most this many `points` for -spread-margin and -start-margin together (0: no limit)")
	wholeClose := fs.Float64("close-enough-whole", def.WholeCloseEnough, "-close-enough-vmaf for clips so short that each try encodes the whole clip (0: the same)")
	shortClip := fs.Float64("short-clip", def.ShortClipSeconds, "search clips under this many `seconds` on one sample from the middle, and under two samples' length whole (0: like any other file)")
	shortMargin := fs.Float64("short-clip-margin", def.ShortClipMargin, "how many `points` above the target that one sample must score")
	landWithin := fs.Int("land-within", def.LandWithin, "pick a CRF without test-encoding the samples there when the scores so far place it within this many `CRFs` of one already tried (0: always test the pick)")
	closeEnoughLow := fs.Float64("close-enough-low", def.CloseEnoughLow, "also stop the search at a passing CRF whose worst 5% is within this many `points` of its floor, however high its mean (0 turns it off)")
	closeEnough := fs.Float64("close-enough-vmaf", def.CloseEnoughVMAF, "stop the search at a CRF that passes the target by at most this many `points` (a slightly smaller file isn't worth more tries)")
	maxRatio := fs.Float64("max-encode-ratio", def.MaxEncodeRatio, "encode 2 speed steps faster (up to 8) when a file would take more than this `multiple` of the video's running time (0 turns it off)")
	ratioPerGB := fs.Float64("encode-ratio-per-gb", def.EncodeRatioPerGB, "scale -max-encode-ratio with the original's size: this `multiple` per GiB, at least 2.5× (0 uses -max-encode-ratio for every file)")
	batch := fs.Bool("batch", true, "reuse the CRF found for similar files (same codec, size, frame rate, HDR, bitrate, or a folder holding a "+engine.BatchMarker+" file); -batch=false searches every file")
	checkV1 := fs.Bool("check-v1", def.CheckV1, "have that check score VMAF v1 too, for comparison only (makes it a little slower)")
	checkEvery := fs.Int("check-every", def.CheckEvery, "after each encode, score the whole file's VMAF on every `N`th frame and flag it if it falls short of the target (1: every frame, 0: no check)")
	keyframe := fs.Float64("keyframe-seconds", def.KeyframeSeconds, "keyframe interval in `seconds`")
	ffmpeg := fs.String("ffmpeg", "", "ffmpeg `program` to run (default: the copy from setup-ffmpeg, else ffmpeg on PATH)")
	ffprobe := fs.String("ffprobe", "", "ffprobe `program` to run (default: from the same place as ffmpeg)")
	var exts extList
	fs.Var(&exts, "ext", "only encode this `extension` (repeatable or comma-separated); default: common video types")
	var only onlyList
	fs.Var(&only, "only", "only encode this `file`, folder or pattern in ORIGINAL, e.g. a.mkv, Show/S01 or '*1080p*' (repeatable; quote patterns)")
	allFiles := fs.Bool("all-files", false, "consider every file regardless of extension")
	reportDir := fs.String("report-dir", "", "where to write the HTML/CSV encode report (default: NEW)")
	dryRun := fs.Bool("dry-run", false, "list what would be encoded without running ffmpeg")
	fs.BoolVar(dryRun, "n", false, "shorthand for -dry-run")
	estimate := fs.Bool("estimate", false, "dry run that tests one typical file of each batch group and estimates the whole folder's AV1 size and encoding time (the searches are cached for the encode)")
	clips := fs.Bool("clips", false, "with -estimate: save the darkest and the busiest 10 seconds of each tested file, original and AV1, into NEW/"+engine.ClipsFolder+" to watch on a TV")
	defaults := fs.Bool("defaults", false, "ignore the settings saved in the app (by default they are the starting point, and flags override them)")
	quiet := fs.Bool("quiet", false, "only print the summary")
	fs.BoolVar(quiet, "q", false, "shorthand for -quiet")

	takesValue := map[string]bool{}
	fs.VisitAll(func(f *flag.Flag) {
		if _, isBool := f.Value.(interface{ IsBoolFlag() bool }); !isBool {
			takesValue[f.Name] = true
		}
	})
	if err := fs.Parse(reorderWith(args, takesValue)); err != nil {
		return nil, 2
	}
	if fs.NArg() < 2 || fs.NArg() > 3 {
		fs.Usage()
		return nil, 2
	}
	if *clips {
		*estimate = true
	}
	if *estimate {
		*dryRun = true
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	opts, err := engine.EncodeOptionsFor(engine.EncodePreset(*preset))
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return nil, 2
	}
	// The app's saved settings are the starting point. Changes saved for
	// another preset don't carry over to one picked with -preset.
	saved, savedNote := loadSaved(*defaults, stderr)
	if p := saved.EncodePresetOrDefault(); !set["preset"] || engine.EncodePreset(*preset) == p {
		opts = saved.EncodeOptions(p)
		if saved.EncodeChanged() {
			savedNote = true
		}
	}
	if saved.ThresholdPercent > 0 && saved.ThresholdPercent != opts.ThresholdPercent {
		opts.ThresholdPercent = saved.ThresholdPercent
		savedNote = true
	}
	if set["crf"] && set["target-vmaf"] && *targetVMAF > 0 {
		fmt.Fprintln(stderr, "error: -crf sets a fixed quality, so it can't be combined with -target-vmaf")
		return nil, 2
	}
	if set["crf"] {
		opts.CRF, opts.TargetVMAF = *crf, 0
	}
	if set["target-vmaf"] {
		opts.TargetVMAF = *targetVMAF
	}
	if set["speed"] {
		opts.Preset, opts.FixedSpeed = *speed, true
	}
	if *grain != "" {
		g, err := engine.ParseFilmGrain(*grain)
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return nil, 2
		}
		opts.FilmGrain = g
	}
	if set["temporal-filter"] {
		opts.TemporalFilter = *temporalFilter
	}
	if set["check-every"] {
		opts.CheckEvery = *checkEvery
	}
	if set["check-v1"] {
		opts.CheckV1 = *checkV1
	}
	if set["low-vmaf-margin"] {
		opts.LowVMAFMargin = *lowMargin
	}
	if set["min-crf"] {
		opts.MinCRF = *minCRF
	}
	if set["max-crf"] {
		opts.MaxCRF = *maxCRF
	}
	if set["samples"] {
		opts.Samples = *samples
	}
	if set["near-miss-vmaf"] {
		opts.NearMissVMAF = *nearMissVMAF
	}
	if set["near-miss-low"] {
		opts.NearMissLow = *nearMissLow
	}
	if set["near-miss-minutes"] {
		opts.NearMissMinutes = *nearMissMinutes
	}
	if set["redo-step"] {
		opts.RedoStep = *redoStep
	}
	if set["4k-target-plus"] {
		opts.Target4KPlus = *target4K
	}
	if set["4k-temporal-filter"] {
		opts.TemporalFilter4K = *tf4K
	}
	if set["sample-every"] {
		opts.SampleEveryMinutes = *sampleEvery
	}
	if set["sample-seconds"] {
		opts.SampleSeconds = *sampleSecs
	}
	if set["max-sample-share"] {
		opts.MaxSampleShare = *sampleShare
	}
	if set["threshold"] {
		opts.ThresholdPercent = *threshold
	}
	opts.AlwaysEncode = *alwaysEncode
	if set["min-size-mb"] {
		opts.MinSizeBytes = int64(*minSizeMB * (1 << 20))
	}
	if set["lean-bpp"] {
		opts.LeanBitsPerPixel = *leanBPP
	}
	if set["rescore-pick"] {
		opts.RescorePick = *rescorePick
	}
	if set["start-sample"] {
		opts.StartSampleSeconds = *startSample
	}
	if set["start-sample-min"] {
		opts.StartSampleMinMinutes = *startSampleMin
	}
	if set["spread-margin"] {
		opts.SpreadMargin = *spreadMargin
	}
	if set["start-margin"] {
		opts.StartMargin = *startMargin
	}
	if set["max-raise"] {
		opts.MaxRaise = *maxRaise
	}
	if set["search-aim"] {
		opts.SearchAim = *searchAim
	}
	if set["close-enough-vmaf"] {
		opts.CloseEnoughVMAF = *closeEnough
	}
	if set["close-enough-whole"] {
		opts.WholeCloseEnough = *wholeClose
	}
	if set["short-clip"] {
		opts.ShortClipSeconds = *shortClip
	}
	if set["short-clip-margin"] {
		opts.ShortClipMargin = *shortMargin
	}
	if set["land-within"] {
		opts.LandWithin = *landWithin
	}
	if set["close-enough-low"] {
		opts.CloseEnoughLow = *closeEnoughLow
	}
	if set["max-encode-ratio"] {
		opts.MaxEncodeRatio = *maxRatio
	}
	if set["encode-ratio-per-gb"] {
		opts.EncodeRatioPerGB = *ratioPerGB
	}
	if set["batch"] {
		opts.Batch = *batch
	}
	if set["keyframe-seconds"] {
		opts.KeyframeSeconds = *keyframe
	}
	tools := fftools.Resolve(*ffmpeg, *ffprobe)
	opts.FFmpeg, opts.FFprobe = tools.FFmpeg, tools.FFprobe
	opts.Extensions, opts.AllFiles, opts.Only = exts, *allFiles, only

	req := &encodeRequest{
		original: fs.Arg(0), newDir: fs.Arg(1), reportDir: *reportDir, opts: opts, tools: tools,
		dryRun: *dryRun, estimate: *estimate, clips: *clips, quiet: *quiet, savedNote: savedNote,
	}
	if fs.NArg() == 3 {
		req.output = fs.Arg(2)
	}
	return req, 0
}

// encodePlan runs an encode (or the dry run or estimate req asks for) of
// plan, prints its progress and summary and writes its reports. It returns
// the exit code and RunEncode's error.
func encodePlan(ctx context.Context, req *encodeRequest, plan *engine.EncodePlan, stdout, stderr io.Writer) (int, error) {
	opts, tools, savedNote := req.opts, req.tools, req.savedNote
	dryRun, estimate, clips, quiet := req.dryRun, req.estimate, req.clips, req.quiet
	if !quiet {
		if dryRun {
			fmt.Fprintln(stdout, "DRY RUN: nothing will be encoded.")
		}
		fmt.Fprintf(stdout, "Encoding with %s.\n", opts.Mode())
		if savedNote {
			fmt.Fprintln(stdout, savedSettingsNote)
		}
		if t := opts.OnlyText(); t != "" {
			fmt.Fprintf(stdout, "Encoding %s.\n", t)
		}
		for _, w := range plan.Warnings {
			fmt.Fprintf(stdout, "%-12s %s  %s\n", "Warning", w.Rel, w.Message)
		}
		for _, j := range plan.Jobs {
			if j.Status == engine.EncodeSkipped {
				fmt.Fprintf(stdout, "%-12s %s  %s\n", "Skipped", j.Name(), j.Note)
			} else if dryRun {
				fmt.Fprintf(stdout, "%-12s %s -> %s\n", "Would encode", j.Name(), j.Dest)
			}
		}
	}
	live := interactive() && !quiet
	queued := len(plan.Queued())
	started := time.Now()
	reportTo := req.reportDir
	if reportTo == "" {
		reportTo = plan.NewRoot
	}
	var runLog *safety.RunLog
	var logErr error
	if !dryRun && queued > 0 {
		runLog, logErr = engine.OpenEncodeLog(plan, reportTo, started, currentVersion())
		if logErr != nil {
			fmt.Fprintln(stderr, "warning: could not start the run log:", logErr)
		}
	}
	var st engine.Styler // colours, on a terminal that allows them
	if live && enableColor() && os.Getenv("NO_COLOR") == "" {
		st = tablestyle.Styler()
	}
	var tableFor *engine.EncodeJob // the file whose search table is printing
	var paused time.Duration       // time paused so far, left out of the time left
	var current *engine.EncodeJob
	onEvent := func(e engine.EncodeEvent) {
		switch e.Kind {
		case engine.EncodeJobStarted:
			current = e.Job
		case engine.EncodePaused:
			// Notify even when quiet: someone asked for this pause.
			_ = notifySend(engine.PausedNotice(e, current))
		case engine.EncodeResumed:
			paused += e.Time
		}
		if quiet {
			return
		}
		prefix := fmt.Sprintf("[%d/%d]", e.Index, e.Total)
		eta := ""
		if left, ok := engine.Remaining(time.Since(started)-paused, (float64(e.Index-1)+e.Done)/float64(max(e.Total, 1))); ok {
			eta = "  " + engine.LeftText(left)
		}
		switch e.Kind {
		case engine.EncodeJobStarted:
			name := e.Job.Name()
			if st != nil {
				name = st(engine.ColFile, name, false, false)
			}
			fmt.Fprintf(stdout, "%s %s (%s)\n", prefix, name, engine.HumanSize(e.Job.Source.Size))
			if e.Tested != "" {
				fmt.Fprintf(stdout, "      %s\n", e.Tested)
			}
		case engine.EncodeStage:
			if live {
				fmt.Fprintf(stdout, "\r\033[K        trying CRF %d: %s %3.0f%%%s", e.CRF, e.Stage, e.Percent, eta)
			}
		case engine.EncodeSearchStep, engine.EncodeSearchDone:
			if live {
				fmt.Fprint(stdout, "\r\033[K")
			}
			if tableFor != e.Job {
				tableFor = e.Job
				fmt.Fprintf(stdout, "      %s\n", engine.StyledSearchHeader(st))
			}
			fmt.Fprintf(stdout, "      %s\n", engine.StyledSearchRow(e, st))
		case engine.EncodeSearchNote:
			if live {
				fmt.Fprint(stdout, "\r\033[K")
			}
			if tableFor != e.Job {
				tableFor = e.Job
				fmt.Fprintf(stdout, "      %s\n", engine.StyledSearchHeader(st))
			}
			fmt.Fprintf(stdout, "      %s\n", engine.SearchNoteLine(e, st))
		case engine.EncodeRecheck:
			if live {
				fmt.Fprint(stdout, "\r\033[K")
			}
			fmt.Fprintf(stdout, "        close to the threshold: re-checking CRF %d with %.0f more samples\n", e.CRF, e.Percent)
		case engine.EncodeCheck:
			if live {
				fmt.Fprintf(stdout, "\r\033[K        checking quality on %s: %3.0f%%%s", e.Stage, e.Percent, eta)
			}
		case engine.EncodeProgress:
			if live {
				fmt.Fprintf(stdout, "\r\033[K        encoding at CRF %d: %5.1f%%  %s%s", e.CRF, e.Percent, e.Speed, eta)
			}
		case engine.EncodeJobFinished:
			if live {
				fmt.Fprint(stdout, "\r\033[K")
			}
			fmt.Fprintf(stdout, "        %s\n", jobResult(e.Job))
		case engine.EncodePauseRequest, engine.EncodePaused, engine.EncodeResumed:
			if live {
				fmt.Fprint(stdout, "\r\033[K")
			}
			fmt.Fprintf(stdout, "        %s\n", pauseText(e))
		}
	}
	// Searches get a plain-text log of their tables beside the reports.
	var searchLog *engine.SearchLog
	openSearchLog := func(what string) {
		if searchLog != nil || plan.Options.TargetVMAF <= 0 {
			return
		}
		var err error
		if searchLog, err = engine.OpenSearchLog(reportTo, what, started, plan.Options); err != nil {
			fmt.Fprintln(stderr, "warning: could not start the search log:", err)
		}
	}
	if !dryRun && queued > 0 {
		openSearchLog("Encode")
		if !quiet {
			fmt.Fprintf(stdout, "Live dashboard: filecompare dashboard --serve %s\n", engine.ShellArg(plan.NewRoot))
			fmt.Fprintf(stdout, "Pause:          filecompare pause %s  (after the file in progress; filecompare resume to carry on)\n", engine.ShellArg(plan.NewRoot))
		}
	}
	runErr := engine.RunEncode(ctx, plan, engine.EncodeRunOptions{DryRun: dryRun, Log: runLog, OnEvent: onEvent, SearchLog: searchLog, Version: currentVersion()})
	if estimate && runErr == nil {
		if !quiet {
			fmt.Fprintln(stdout, "\nTesting one typical file of each batch group…")
		}
		openSearchLog("Estimate")
		est, err := engine.EstimateEncode(ctx, plan, engine.EstimateOptions{Clips: clips, OnEvent: onEvent, SearchLog: searchLog, Version: currentVersion()})
		if err != nil {
			runErr = err
		} else {
			fmt.Fprintln(stdout)
			engine.WriteEstimate(stdout, est, st)
		}
	}

	s := engine.SummarizeEncode(plan)
	fmt.Fprintln(stdout)
	if dryRun {
		fmt.Fprintf(stdout, "Would encode:   %d\n", s.Queued)
	} else {
		fmt.Fprintf(stdout, "Encoded:        %d", s.Encoded)
		if s.SourceBytes > 0 {
			fmt.Fprintf(stdout, "  (%s -> %s, %.1f%% smaller)", engine.HumanSize(s.SourceBytes), engine.HumanSize(s.OutputBytes),
				100-float64(s.OutputBytes)/float64(s.SourceBytes)*100)
		}
		fmt.Fprintln(stdout)
	}
	fmt.Fprintf(stdout, "Skipped:        %d", s.Skipped)
	if s.NotWorth > 0 {
		fmt.Fprintf(stdout, "  (%d not worth encoding)", s.NotWorth)
	}
	fmt.Fprintln(stdout)
	fmt.Fprintf(stdout, "Failed:         %d\n", s.Failed)
	if s.Redone > 0 {
		fmt.Fprintf(stdout, "Redone:         %d  (fell short in the quality check, searched and encoded again at a lower CRF)\n", s.Redone)
	}
	if s.CheckShort > 0 {
		fmt.Fprintf(stdout, "Short in check: %d  (encoded, but the whole file scored under the target; see the report)\n", s.CheckShort)
	}
	if s.Cancelled > 0 {
		fmt.Fprintf(stdout, "Cancelled:      %d  (run the same command again to continue)\n", s.Cancelled)
	}
	var reportErr error
	if !dryRun && queued > 0 {
		var htmlPath, csvPath string
		if htmlPath, csvPath, reportErr = engine.WriteEncodeReports(plan, reportTo, started); reportErr == nil {
			fmt.Fprintf(stdout, "Report:         %s\n                %s\n", htmlPath, csvPath)
		}
		if err := engine.CloseEncodeLog(runLog, plan, runErr); err != nil {
			fmt.Fprintln(stderr, "warning: could not finish the run log:", err)
		} else if p := runLog.Path(); p != "" {
			fmt.Fprintf(stdout, "Log:            %s\n", p)
		}
	}
	if !dryRun && (queued > 0 || estimate) {
		if p, err := engine.WriteDashboard(plan.NewRoot, time.Now()); err != nil {
			fmt.Fprintln(stderr, "warning: could not write the dashboard:", err)
		} else {
			fmt.Fprintf(stdout, "Dashboard:      %s\n", p)
		}
	}
	if searchLog != nil {
		if err := searchLog.Close(); err != nil {
			fmt.Fprintln(stderr, "warning: could not finish the search log:", err)
		} else {
			fmt.Fprintf(stdout, "Search log:     %s\n", searchLog.Path())
		}
	}
	switch {
	case runErr != nil && ctx.Err() != nil:
		return 130, runErr
	case runErr != nil:
		fmt.Fprintln(stderr, "error:", runErr)
		if errors.Is(runErr, engine.ErrTools) {
			fmt.Fprintf(stderr, "Used %s. %s\n", tools.Describe(), fftools.FixHint())
		}
		return 1, runErr
	case reportErr != nil:
		fmt.Fprintln(stderr, "error: writing the report:", reportErr)
		return 1, runErr
	case s.Failed > 0:
		return 1, runErr
	}
	return 0, runErr
}

func jobResult(j *engine.EncodeJob) string {
	switch j.Status {
	case engine.EncodeDone:
		var parts []string
		crf := "CRF " + strconv.Itoa(j.CRF)
		if j.CRFFrom != engine.FromFixed && j.CRFFrom != "" {
			crf += " (" + j.CRFFrom + ")"
		}
		parts = append(parts, crf)
		if j.VMAF > 0 {
			parts = append(parts, fmt.Sprintf("VMAF %.1f", j.VMAF))
		}
		saved := 100 - float64(j.OutputSize)/float64(max(j.Source.Size, 1))*100
		parts = append(parts, fmt.Sprintf("%s -> %s (%.1f%% smaller)", engine.HumanSize(j.Source.Size), engine.HumanSize(j.OutputSize), saved))
		if j.Settled != "" {
			parts = append(parts, j.Settled)
		}
		if c := engine.CheckText(j); c != "" {
			parts = append(parts, c)
		}
		return "Encoded: " + strings.Join(parts, ", ")
	case engine.EncodeQueued:
		if j.Settled != "" {
			return "Would encode; " + j.Settled
		}
		return "Would encode"
	case engine.EncodeSkipped:
		return "Skipped: " + j.Note
	case engine.EncodeCancelled:
		return "Cancelled: " + j.Note
	default:
		return "Failed: " + j.Note
	}
}

// reorderWith moves flags ahead of positional arguments, like reorder, for
// a flag set whose value-taking flags are listed in takesValue.
func reorderWith(args []string, takesValue map[string]bool) []string {
	var flags, pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			pos = append(pos, args[i+1:]...)
			break
		}
		if strings.HasPrefix(a, "-") && a != "-" {
			flags = append(flags, a)
			if name := strings.TrimLeft(a, "-"); takesValue[name] && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
			continue
		}
		pos = append(pos, a)
	}
	return append(append(flags, "--"), pos...)
}
