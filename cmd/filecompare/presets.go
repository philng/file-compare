package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"time"

	"github.com/philng/file-compare/engine"
	"github.com/philng/file-compare/internal/fftools"
)

const presetsUsage = `Usage: filecompare compare-presets [options] FILE...
       filecompare compare-presets [options] ORIGINAL_FOLDER

Runs each preset's quality search on each FILE, on the same samples spread
across the file that "filecompare encode" uses, and prints the CRF chosen,
VMAF score, and the estimated size and encode time of the whole file, with a
total for all files. Pick two or three files that represent
your library (a grainy film, a clean show, animation) to see whether the
slower presets' smaller files are worth their longer encodes. Nothing is
written next to your files.

Given a folder instead (your Original folder), it sorts its videos into the
same batch groups encode uses (codec, resolution, frame rate, HDR, bitrate,
or a .filecompare-batch folder), tests a typical file of each group, and
also estimates the size and time of encoding the whole folder.

VMAF misjudges some things, such as grain and banding in dark scenes, so it
also saves the darkest and the busiest 10 seconds of each file, as the
original and as each preset encodes them, into -clips to watch on your TV.

Presets:
  fast      %s
  small     %s
  strict    %s

Options:
`

func runComparePresets(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("filecompare compare-presets", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		fmt.Fprintf(stderr, presetsUsage, engine.PresetFast.Describe(), engine.PresetSmall.Describe(), engine.PresetStrict.Describe())
		fs.PrintDefaults()
	}
	clipsDir := fs.String("clips", "filecompare-clips", "`folder` for the dark- and busy-scene clips to watch (empty: don't save any)")
	ffmpeg := fs.String("ffmpeg", "", "ffmpeg `program` to run (default: the copy from setup-ffmpeg, else ffmpeg on PATH)")
	ffprobe := fs.String("ffprobe", "", "ffprobe `program` to run (default: from the same place as ffmpeg)")
	presetList := fs.String("presets", joinPresets(engine.DefaultComparePresets), "comma-separated `presets` to compare, e.g. fast,strict, or all")
	perGroup := fs.Int("per-group", 1, "with a folder: how many typical files of each batch group to test")
	var exts extList
	fs.Var(&exts, "ext", "with a folder: only consider this `extension` (repeatable or comma-separated)")
	allFiles := fs.Bool("all-files", false, "with a folder: consider every file regardless of extension")
	if err := fs.Parse(reorderWith(args, map[string]bool{"ffmpeg": true, "ffprobe": true, "clips": true, "per-group": true, "ext": true, "presets": true})); err != nil {
		return 2
	}
	if fs.NArg() == 0 || *perGroup < 1 {
		fs.Usage()
		return 2
	}
	presets, err := engine.ParsePresets(*presetList)
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 2
	}
	tools := fftools.Resolve(*ffmpeg, *ffprobe)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	files := fs.Args()
	var groups []*engine.PresetGroup
	original := ""
	if st, err := os.Stat(files[0]); err == nil && st.IsDir() {
		if fs.NArg() > 1 {
			fmt.Fprintln(stderr, "error: give either one folder or one or more files")
			return 2
		}
		original = files[0]
		o := engine.DefaultEncodeOptions()
		o.FFprobe, o.Extensions, o.AllFiles = tools.FFprobe, exts, *allFiles
		fmt.Fprintf(stdout, "Reading the videos in %s to group them…\n", original)
		var warnings []engine.Warning
		groups, warnings, err = engine.GroupOriginals(ctx, original, o, nil)
		if err != nil {
			if ctx.Err() != nil {
				return 130
			}
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		for _, w := range warnings {
			fmt.Fprintf(stdout, "Warning: %s  %s\n", w.Path, w.Message)
		}
		if len(groups) == 0 {
			fmt.Fprintln(stderr, "error: no videos to encode in", original)
			return 1
		}
		fmt.Fprintf(stdout, "%d batch group(s):\n", len(groups))
		for _, g := range groups {
			g.PickTypical(*perGroup)
			var picks []string
			for _, i := range g.Picks {
				picks = append(picks, g.Files[i].Rel)
			}
			fmt.Fprintf(stdout, "  %s · %d files, %s · testing %s\n", g.Key, len(g.Files), engine.HumanSize(g.Bytes()), strings.Join(picks, ", "))
		}
		files = engine.PickedFiles(groups)
	} else {
		for _, f := range files {
			if st, err := os.Stat(f); err != nil || st.IsDir() {
				fmt.Fprintf(stderr, "error: not a file: %s\n", f)
				return 2
			}
		}
	}
	live := interactive()
	started, fileIndex, lastFile := time.Now(), -1, ""
	fmt.Fprintf(stdout, "Running each preset on samples of %d file(s). This takes a few minutes per file.\n", len(files))
	results, err := engine.ComparePresets(ctx, files, engine.PresetCompareOptions{
		FFmpeg: tools.FFmpeg, FFprobe: tools.FFprobe, ClipsDir: *clipsDir, OriginalRoot: original, Presets: presets,
		OnResult: func(r engine.PresetResult) {
			if live {
				fmt.Fprint(stdout, "\r\033[K")
			}
			fmt.Fprintf(stdout, "  done: %s, %s: %s\n", r.File, r.Preset, r.Summary())
		},
		OnProgress: func(p engine.PresetProgress) {
			if p.File != lastFile {
				lastFile = p.File
				fileIndex++
			}
			switch {
			case p.Tried:
				if live {
					fmt.Fprint(stdout, "\r\033[K")
				}
				fmt.Fprintf(stdout, "    %s, CRF %d: VMAF %.2f (worst 5%%: %.2f), about %.0f%% of the original's video\n", p.Preset, p.CRF, p.VMAF, p.LowVMAF, p.SizePercent)
			case live:
				who := filepath.Base(p.File)
				if p.Preset != "" {
					who += ", " + string(p.Preset)
				}
				eta := ""
				if left, ok := engine.Remaining(time.Since(started), (float64(fileIndex)+p.Done)/float64(len(files))); ok {
					eta = ", " + engine.LeftText(left)
				}
				fmt.Fprintf(stdout, "\r\033[K    %s: %s %3.0f%%  (%.0f%% done%s)", who, p.Stage, p.Percent, (float64(fileIndex)+p.Done)/float64(len(files))*100, eta)
			}
		},
	})
	if live {
		fmt.Fprint(stdout, "\r\033[K")
	}
	if len(results) > 0 {
		fmt.Fprintln(stdout)
		engine.WritePresetTable(stdout, results, original)
		if groups != nil {
			fmt.Fprintln(stdout)
			engine.WriteFolderEstimate(stdout, original, engine.EstimateFolder(groups, results))
		}
		if *clipsDir != "" {
			fmt.Fprintf(stdout, "\nClips to watch (darkest and busiest 10 s of each file, original and each preset): %s\n", *clipsDir)
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			return 130
		}
		fmt.Fprintln(stderr, "error:", err)
		if errors.Is(err, engine.ErrTools) {
			fmt.Fprintf(stderr, "Used %s. %s\n", tools.Describe(), fftools.FixHint())
		}
		return 1
	}
	return 0
}

func joinPresets(ps []engine.EncodePreset) string {
	names := make([]string, len(ps))
	for i, p := range ps {
		names[i] = string(p)
	}
	return strings.Join(names, ",")
}
