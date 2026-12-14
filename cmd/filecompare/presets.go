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

Runs each preset's quality search on each FILE, on the same samples spread
across the file that "filecompare encode" uses, and prints the CRF chosen,
VMAF score, and the estimated size and encode time of the whole file, with a
total for all files. Pick two or three files that represent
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
	clipsDir := fs.String("clips", "filecompare-clips", "`folder` for the dark- and busy-scene clips to watch (empty: don't save any)")
	ffmpeg := fs.String("ffmpeg", "ffmpeg", "ffmpeg `program` to run")
	ffprobe := fs.String("ffprobe", "ffprobe", "ffprobe `program` to run")
	if err := fs.Parse(reorderWith(args, map[string]bool{"ffmpeg": true, "ffprobe": true, "clips": true})); err != nil {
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
	fmt.Fprintf(stdout, "Running each preset on samples of %d file(s). This takes a few minutes per file.\n", fs.NArg())
	results, err := engine.ComparePresets(ctx, fs.Args(), engine.PresetCompareOptions{
		FFmpeg: *ffmpeg, FFprobe: *ffprobe, ClipsDir: *clipsDir,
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
	fmt.Fprintln(tw, "File\tPreset\tCRF\tVMAF\tworst 5%\tEst. size\tof original\tEst. time\t")
	type total struct {
		src, est int64
		time     time.Duration
		files    int
	}
	totals := map[engine.EncodePreset]*total{}
	var order []engine.EncodePreset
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
			fmt.Fprintf(tw, "%s\t%s\t\t\t\t\t\t\t%s\n", name, r.Preset, r.Note)
			continue
		}
		vs := ""
		if quality != nil && quality.EstimatedBytes() > 0 {
			vs = fmt.Sprintf("  (%+.0f%% size, %.1f× time vs quality)", (float64(r.EstimatedBytes())/float64(quality.EstimatedBytes())-1)*100,
				r.EstimatedTime().Seconds()/max(quality.EstimatedTime().Seconds(), 0.001))
		}
		if r.Preset == engine.PresetQuality {
			quality = &results[i]
		}
		est := r.EstimatedBytes()
		fmt.Fprintf(tw, "%s\t%s\t%d\t%.2f\t%.2f\t%s\t%.0f%%\t%s\t%s\n", name, r.Preset, r.CRF, r.VMAF, r.LowVMAF,
			engine.HumanSize(est), float64(est)/float64(max(r.FileBytes, 1))*100, roundDuration(r.EstimatedTime()), vs)
		t := totals[r.Preset]
		if t == nil {
			t = &total{}
			totals[r.Preset] = t
			order = append(order, r.Preset)
		}
		t.src += r.FileBytes
		t.est += est
		t.time += r.EstimatedTime()
		t.files++
	}
	for _, p := range order {
		t := totals[p]
		fmt.Fprintf(tw, "Total (%d files)\t%s\t\t\t\t%s\t%.0f%%\t%s\t(from %s)\n", t.files, p,
			engine.HumanSize(t.est), float64(t.est)/float64(max(t.src, 1))*100, roundDuration(t.time), engine.HumanSize(t.src))
	}
	_ = tw.Flush()
	fmt.Fprintln(w, "Estimates scale the samples to the whole file; expect them within about 10-20%, and longer times if the machine is busy.")
}

// roundDuration shows a duration to the minute once it's long.
func roundDuration(d time.Duration) string {
	switch {
	case d >= time.Hour:
		return d.Round(time.Minute).String()
	case d >= time.Minute:
		return d.Round(time.Second).String()
	default:
		return d.Round(100 * time.Millisecond).String()
	}
}
