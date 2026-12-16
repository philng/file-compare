package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"

	"github.com/philng/file-compare/engine"
	"github.com/philng/file-compare/internal/fftools"
)

const abUsage = `Usage: filecompare ab-test [options] -start TIME VIDEO

Cuts a clip out of VIDEO (-start, -length) and encodes it several ways, each
searched to its own VMAF target at the same speed, so you can watch them side
by side. VMAF mostly sees brightness detail and can miss smoothed skin or
fabric texture, so at the same score one setting can still look better than
another; the sizes say what it costs.

The clip (%s) and one MKV per variant go into -out, with ab-test.csv.
Compare two of them with video-compare, e.g.
  video-compare current.mkv tf-off.mkv

Variants (-variants, comma-separated, or all):
%s
Default: %s.

Every variant starts from the settings saved in the app (or the preset's),
with any of -target-vmaf, -speed and -film-grain below applied first.

Options:
`

func runABTest(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("filecompare ab-test", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var variantHelp strings.Builder
	for _, v := range engine.ABVariants {
		fmt.Fprintf(&variantHelp, "  %-15s %s\n", v.Name, v.Describe)
	}
	fs.Usage = func() {
		fmt.Fprintf(stderr, abUsage, engine.ABClipName, variantHelp.String(), strings.Join(engine.DefaultABVariants, ", "))
		fs.PrintDefaults()
	}
	def := engine.DefaultEncodeOptions()
	start := fs.String("start", "", "where the clip starts: `time` in seconds, MM:SS or HH:MM:SS (required)")
	length := fs.String("length", "30", "clip length: `time` in seconds, MM:SS or e.g. 45s")
	out := fs.String("out", "", "`folder` for the clip and the encodes (default: VIDEO's folder/NAME-ab-test-START)")
	variants := fs.String("variants", strings.Join(engine.DefaultABVariants, ","), "`names` of the variants to encode, comma-separated, or all")
	preset := fs.String("preset", string(engine.PresetSmall), "`name` of the defaults to start from: small or strict")
	targetVMAF := fs.Float64("target-vmaf", def.TargetVMAF, "VMAF `score` the variants are searched to (higher-vmaf adds 1)")
	speed := fs.Int("speed", def.Preset, "SVT-AV1 preset `0-13` for every variant")
	grain := fs.String("film-grain", "", "film-grain synthesis `level` 0-50, or keep")
	ffmpeg := fs.String("ffmpeg", "", "ffmpeg `program` to run (default: the copy from setup-ffmpeg, else ffmpeg on PATH)")
	ffprobe := fs.String("ffprobe", "", "ffprobe `program` to run (default: from the same place as ffmpeg)")
	defaults := fs.Bool("defaults", false, "ignore the settings saved in the app")
	quiet := fs.Bool("quiet", false, "only print the results")
	fs.BoolVar(quiet, "q", false, "shorthand for -quiet")

	takesValue := map[string]bool{}
	fs.VisitAll(func(f *flag.Flag) {
		if _, isBool := f.Value.(interface{ IsBoolFlag() bool }); !isBool {
			takesValue[f.Name] = true
		}
	})
	if err := fs.Parse(reorderWith(args, takesValue)); err != nil {
		return 2
	}
	if fs.NArg() != 1 || *start == "" {
		fs.Usage()
		return 2
	}
	source := fs.Arg(0)
	at, err := engine.ParseClipTime(*start)
	if err != nil {
		fmt.Fprintln(stderr, "error: -start:", err)
		return 2
	}
	secs, err := engine.ParseClipTime(*length)
	if err != nil || secs <= 0 {
		if err == nil {
			err = fmt.Errorf("must be more than 0")
		}
		fmt.Fprintln(stderr, "error: -length:", err)
		return 2
	}
	chosen, err := engine.FindABVariants(strings.Split(*variants, ","))
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 2
	}
	set := map[string]bool{}
	fs.Visit(func(f *flag.Flag) { set[f.Name] = true })
	base, err := engine.EncodeOptionsFor(engine.EncodePreset(*preset))
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 2
	}
	saved, savedNote := loadSaved(*defaults, stderr)
	if p := saved.EncodePresetOrDefault(); !set["preset"] || engine.EncodePreset(*preset) == p {
		base = saved.EncodeOptions(p)
		savedNote = saved.EncodeChanged()
	}
	if set["target-vmaf"] {
		base.TargetVMAF = *targetVMAF
	}
	if set["speed"] {
		base.Preset = *speed
	}
	if *grain != "" {
		g, err := engine.ParseFilmGrain(*grain)
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 2
		}
		base.FilmGrain = g
	}
	tools := fftools.Resolve(*ffmpeg, *ffprobe)
	base.FFmpeg, base.FFprobe = tools.FFmpeg, tools.FFprobe

	dir := *out
	if dir == "" {
		name := strings.TrimSuffix(filepath.Base(source), filepath.Ext(source))
		dir = filepath.Join(filepath.Dir(source), fmt.Sprintf("%s-ab-test-%s", name, strings.ReplaceAll(engine.ClockText(at), ":", "-")))
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	if !*quiet {
		fmt.Fprintf(stdout, "Clip: %s from %s, %s long\n", source, engine.ClockText(at), engine.ClockText(secs))
		fmt.Fprintf(stdout, "Base settings: target VMAF %g, speed %d, film grain %s\n", base.TargetVMAF, base.Preset, engine.GrainLabel(base.FilmGrain))
		if savedNote {
			fmt.Fprintln(stdout, savedSettingsNote)
		}
	}
	report, err := engine.RunABTest(ctx, engine.ABOptions{
		Source: source, Start: at, Length: secs, OutDir: dir, Variants: chosen, Base: base,
		OnEvent: func(e engine.ABEvent) {
			if *quiet {
				return
			}
			switch {
			case e.Started:
				fmt.Fprintf(stdout, "\n[%d/%d] %s: %s\n      %s\n", e.Index, e.Total, e.Variant.Name, e.Variant.Describe, engine.StyledSearchHeader(nil))
			case e.Finished:
				if r := e.Result; r.Err != nil {
					fmt.Fprintf(stdout, "      Failed: %v\n", r.Err)
				} else {
					fmt.Fprintf(stdout, "      Done: CRF %d, %s, VMAF %.2f (worst 5%% %.2f)\n", r.CRF, engine.HumanSize(r.Size), r.VMAF, r.LowVMAF)
				}
			case e.Encode != nil:
				switch e.Encode.Kind {
				case engine.EncodeSearchStep, engine.EncodeSearchDone:
					fmt.Fprintf(stdout, "      %s\n", engine.StyledSearchRow(*e.Encode, nil))
				case engine.EncodeSearchNote:
					fmt.Fprintf(stdout, "      %s\n", engine.SearchNoteLine(*e.Encode, nil))
				}
			}
		},
	})
	if report == nil {
		fmt.Fprintln(stderr, "error:", err)
		if ctx.Err() != nil {
			return 130
		}
		return 1
	}
	printABReport(stdout, report)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	for _, r := range report.Results {
		if r.Err != nil {
			return 1
		}
	}
	return 0
}

func printABReport(w io.Writer, r *engine.ABReport) {
	fmt.Fprintln(w)
	fmt.Fprintf(w, "%-15s %4s  %10s  %9s  %6s  %8s\n", "Variant", "CRF", "Size", "vs base", "VMAF", "worst 5%")
	base := r.ABBaseline()
	for i := range r.Results {
		res := &r.Results[i]
		if res.Err != nil {
			fmt.Fprintf(w, "%-15s failed: %v\n", res.Variant.Name, res.Err)
			continue
		}
		change := "base"
		if res != base {
			change = fmt.Sprintf("%+.1f%%", r.SizeChange(res))
		}
		fmt.Fprintf(w, "%-15s %4d  %10s  %9s  %6.2f  %8.2f\n", res.Variant.Name, res.CRF, engine.HumanSize(res.Size), change, res.VMAF, res.LowVMAF)
	}
	if r.Clip == "" {
		return
	}
	fmt.Fprintf(w, "\nOriginal clip: %s (%s)\n", r.Clip, engine.HumanSize(r.ClipSize))
	fmt.Fprintf(w, "Results:       %s\n", r.CSV)
	if base == nil {
		return
	}
	fmt.Fprintln(w, "\nCompare side by side, e.g.:")
	// Quoted by hand: %q would double Windows backslashes.
	fmt.Fprintf(w, "  video-compare \"%s\" \"%s\"\n", r.Clip, base.Path)
	for i := range r.Results {
		res := &r.Results[i]
		if res.Err == nil && res != base {
			fmt.Fprintf(w, "  video-compare \"%s\" \"%s\"\n", base.Path, res.Path)
		}
	}
}
