package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"text/tabwriter"
	"time"

	"github.com/philng/file-compare/engine"
)

const presetsUsage = `Usage: filecompare compare-presets [options] FILE...

Encodes a clip from the middle of each FILE with each preset, choosing the
quality the same way "filecompare encode" would, and prints a table of the
CRF chosen, VMAF score, size and time. Pick two or three files that represent
your library (a grainy film, a clean show, animation) to see whether the
compact preset's smaller files are worth its longer encodes. Nothing is
written next to your files.

VMAF misjudges some things, such as grain and banding in dark scenes, so it
also saves the darkest and the busiest 10 seconds of each file, as the
original and as each preset encodes them, into -clips to watch on your TV.

Presets:
  quality   %s
  compact   %s

Options:
`

func runComparePresets(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("filecompare compare-presets", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintf(stderr, presetsUsage, engine.PresetQuality.Describe(), engine.PresetCompact.Describe())
		fs.PrintDefaults()
	}
	clip := fs.Float64("seconds", 60, "length of the clip taken from each file")
	clipsDir := fs.String("clips", "filecompare-clips", "`folder` for the dark- and busy-scene clips to watch (empty: don't save any)")
	ffmpeg := fs.String("ffmpeg", "ffmpeg", "ffmpeg `program` to run")
	ffprobe := fs.String("ffprobe", "ffprobe", "ffprobe `program` to run")
	if err := fs.Parse(reorderWith(args, map[string]bool{"seconds": true, "ffmpeg": true, "ffprobe": true, "clips": true})); err != nil {
		return 2
	}
	if fs.NArg() == 0 {
		fs.Usage()
		return 2
	}
	for _, f := range fs.Args() {
		if st, err := os.Stat(f); err != nil || st.IsDir() {
			fmt.Fprintf(stderr, "error: not a file: %s\n", f)
			return 2
		}
	}
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	fmt.Fprintf(stdout, "Encoding a %gs clip of %d file(s) with each preset. This takes a few minutes per file.\n", *clip, fs.NArg())
	results, err := engine.ComparePresets(ctx, fs.Args(), engine.PresetCompareOptions{
		FFmpeg: *ffmpeg, FFprobe: *ffprobe, ClipSeconds: *clip, ClipsDir: *clipsDir,
		OnResult: func(r engine.PresetResult) {
			fmt.Fprintf(stdout, "  done: %s, %s\n", r.File, r.Preset)
		},
	})
	if len(results) > 0 {
		fmt.Fprintln(stdout)
		printPresetTable(stdout, results)
		if *clipsDir != "" {
			fmt.Fprintf(stdout, "\nClips to watch (darkest and busiest 10 s of each file, original and each preset): %s\n", *clipsDir)
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			return 130
		}
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	return 0
}

func printPresetTable(w io.Writer, results []engine.PresetResult) {
	tw := tabwriter.NewWriter(w, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "File\tPreset\tCRF\tGrain\tVMAF\tSize\tof original\tSearch\tEncode\t")
	var prev string
	var quality *engine.PresetResult
	for i := range results {
		r := results[i]
		name := r.File
		if name == prev {
			name = ""
		} else {
			quality = nil
		}
		prev = r.File
		if r.Note != "" {
			fmt.Fprintf(tw, "%s\t%s\t\t\t\t\t\t\t\t%s\n", name, r.Preset, r.Note)
			continue
		}
		vs := ""
		if quality != nil && quality.Bytes > 0 {
			vs = fmt.Sprintf("  (%+.0f%% size, %.1f× time vs quality)", (float64(r.Bytes)/float64(quality.Bytes)-1)*100,
				r.EncodeTime.Seconds()/max(quality.EncodeTime.Seconds(), 0.001))
		}
		if r.Preset == engine.PresetQuality {
			quality = &results[i]
		}
		fmt.Fprintf(tw, "%s\t%s\t%d\t%d\t%.2f\t%s\t%.0f%%\t%s\t%s\t%s\n", name, r.Preset, r.CRF, r.FilmGrain, r.VMAF,
			engine.HumanSize(r.Bytes), r.Percent(), r.SearchTime.Round(time.Second), r.EncodeTime.Round(100*time.Millisecond), vs)
	}
	_ = tw.Flush()
}
