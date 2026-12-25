package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"

	"github.com/philng/file-compare/engine"
	"github.com/philng/file-compare/internal/fftools"
	"github.com/philng/file-compare/internal/settings"
)

const queueUsage = `Usage: filecompare queue                     (list the queue)
       filecompare queue add [encode options] ORIGINAL NEW [OUTPUT]
       filecompare queue run [-q] [--ffmpeg P] [--ffprobe P]
       filecompare queue remove ID...
       filecompare queue retry ID
       filecompare queue clear

The encoding queue holds whole folders to encode one after another. Each
folder keeps the settings it was added with: add takes every option
filecompare encode does (see filecompare encode -h), with the app's saved
settings as the starting point. Folders can be added while the queue runs,
from here, the app or the dashboard, and are picked up in turn.

run encodes the waiting folders in order until none is left, exactly as
filecompare encode would, reports and all; only one run works through the
queue at a time. Ctrl+C stops it cleanly: the folder in progress goes back
to waiting and the next run carries on with it where it left off. The queue
is saved in filecompare's settings folder, so it survives quitting, a reboot
or a dropped SSH connection. Comparing the results is left to you.

remove takes waiting or finished folders out of the queue, retry puts a done
or failed folder back to waiting, and clear removes every finished folder.
`

const queueAddUsage = `Usage: filecompare queue add [options] ORIGINAL NEW [OUTPUT]

Adds the folder ORIGINAL to the end of the encoding queue, to be encoded into
NEW with the settings below (the app's saved settings, changed by any option
given), as filecompare encode ORIGINAL NEW [OUTPUT] would. filecompare queue
run works through the queue.

Presets (-preset):
  small     %s
  strict    %s

Options:
`

func runQueue(args []string, stdout, stderr io.Writer) int {
	q := settings.DefaultQueue()
	if q == nil {
		fmt.Fprintln(stderr, "error: no settings folder to keep the queue in (set FILECOMPARE_CONFIG_DIR)")
		return 1
	}
	sub, rest := "list", args
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		sub, rest = args[0], args[1:]
	}
	switch sub {
	case "list", "ls":
		if len(rest) > 0 {
			fmt.Fprint(stderr, queueUsage)
			return 2
		}
		return listQueue(q, stdout, stderr)
	case "add":
		return queueAdd(q, rest, stdout, stderr)
	case "run":
		return queueRun(q, rest, stdout, stderr)
	case "remove", "rm":
		if len(rest) == 0 {
			fmt.Fprint(stderr, queueUsage)
			return 2
		}
		if err := q.Remove(rest...); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		fmt.Fprintf(stdout, "Removed %s.\n", strings.Join(rest, ", "))
		return 0
	case "retry":
		if len(rest) != 1 {
			fmt.Fprint(stderr, queueUsage)
			return 2
		}
		if err := q.Retry(rest[0]); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		fmt.Fprintf(stdout, "#%s is waiting again.\n", strings.TrimPrefix(rest[0], "#"))
		return 0
	case "clear":
		n, err := q.ClearFinished()
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		fmt.Fprintf(stdout, "Cleared %d finished folders.\n", n)
		return 0
	case "-h", "-help", "--help", "help":
		fmt.Fprint(stderr, queueUsage)
		return 0
	}
	fmt.Fprint(stderr, queueUsage)
	return 2
}

func listQueue(q *engine.Queue, stdout, stderr io.Writer) int {
	es, err := q.Entries()
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	if len(es) == 0 {
		fmt.Fprintln(stdout, "The queue is empty. filecompare queue add ORIGINAL NEW adds a folder.")
		return 0
	}
	for _, e := range es {
		fmt.Fprint(stdout, queueEntryText(e))
	}
	waiting := 0
	for _, e := range es {
		if e.Status == engine.QueueWaiting {
			waiting++
		}
	}
	fmt.Fprintln(stdout)
	if h, ok := q.Runner(); ok {
		fmt.Fprintf(stdout, "The queue is running (process %d on %s); %d waiting.\n", h.PID, h.Host, waiting)
	} else if waiting > 0 {
		fmt.Fprintf(stdout, "%d waiting. filecompare queue run starts it.\n", waiting)
	}
	return 0
}

// queueEntryText is an entry as the list shows it.
func queueEntryText(e engine.QueueEntry) string {
	var b strings.Builder
	fmt.Fprintf(&b, "#%-3s %s\n", e.ID, e.StatusText())
	fmt.Fprintf(&b, "     %s\n     -> %s\n", e.Original, e.New)
	if e.Output != "" {
		fmt.Fprintf(&b, "     Output: %s\n", e.Output)
	}
	fmt.Fprintf(&b, "     %s\n", e.Mode)
	if t := e.Options.OnlyText(); t != "" {
		fmt.Fprintf(&b, "     %s\n", t)
	}
	return b.String()
}

func queueAdd(q *engine.Queue, args []string, stdout, stderr io.Writer) int {
	req, code := parseEncodeArgs("filecompare queue add", queueAddUsage, args, stderr)
	if req == nil {
		return code
	}
	if req.dryRun || req.estimate {
		fmt.Fprintln(stderr, "error: the queue runs real encodes; run a dry run or estimate with filecompare encode")
		return 2
	}
	e, err := q.Add(engine.QueueAdd{Original: req.original, New: req.newDir, Output: req.output, ReportDir: req.reportDir, Options: req.opts, By: "command line"})
	if err != nil {
		fmt.Fprintln(stderr, "error:", err)
		return 1
	}
	fmt.Fprintf(stdout, "Added #%s: %s -> %s\nEncoding with %s.\n", e.ID, e.Original, e.New, e.Mode)
	if t := e.Options.OnlyText(); t != "" {
		fmt.Fprintf(stdout, "Encoding %s.\n", t)
	}
	if req.savedNote {
		fmt.Fprintln(stdout, savedSettingsNote)
	}
	if h, ok := q.Runner(); ok {
		fmt.Fprintf(stdout, "The queue is running (process %d on %s) and will get to it.\n", h.PID, h.Host)
	} else {
		fmt.Fprintf(stdout, "%d waiting. filecompare queue run starts the queue.\n", q.Waiting())
	}
	return 0
}

func queueRun(q *engine.Queue, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("filecompare queue run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	quiet := fs.Bool("quiet", false, "only print each folder's summary")
	fs.BoolVar(quiet, "q", false, "shorthand for -quiet")
	ffmpeg := fs.String("ffmpeg", "", "ffmpeg `program` to run (default: the copy from setup-ffmpeg, else ffmpeg on PATH)")
	ffprobe := fs.String("ffprobe", "", "ffprobe `program` to run (default: from the same place as ffmpeg)")
	fs.Usage = func() { fmt.Fprint(stderr, queueUsage); fs.PrintDefaults() }
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 {
		fs.Usage()
		return 2
	}
	tools := fftools.Resolve(*ffmpeg, *ffprobe)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()
	failed := false
	n, err := q.RunQueue(ctx, engine.EncodeOptions{FFmpeg: tools.FFmpeg, FFprobe: tools.FFprobe}, func(ctx context.Context, f engine.QueueFolder) error {
		more := ""
		if f.Waiting > 0 {
			more = fmt.Sprintf(" (%d more waiting)", f.Waiting)
		}
		fmt.Fprintf(stdout, "\n=== Queue folder %d%s: #%s %s -> %s\n", f.Index, more, f.Entry.ID, f.Entry.Original, f.Entry.New)
		if f.PlanErr != nil {
			fmt.Fprintln(stderr, "error:", f.PlanErr)
			failed = true
			return f.PlanErr
		}
		req := &encodeRequest{
			original: f.Entry.Original, newDir: f.Entry.New, output: f.Entry.Output, reportDir: f.Entry.ReportDir,
			opts: f.Plan.Options, tools: tools, quiet: *quiet,
		}
		code, runErr := encodePlan(ctx, req, f.Plan, stdout, stderr)
		if code != 0 && ctx.Err() == nil {
			failed = true
		}
		return runErr
	})
	fmt.Fprintln(stdout)
	switch {
	case ctx.Err() != nil:
		fmt.Fprintf(stdout, "Queue stopped after %d folders; the folder in progress is waiting again. filecompare queue run carries on.\n", n)
		return 130
	case errors.Is(err, engine.ErrTools):
		fmt.Fprintln(stdout, "Queue stopped: no suitable ffmpeg. Its folders are still waiting.")
		return 1
	case err != nil:
		fmt.Fprintln(stderr, "error:", err)
		return 1
	case n == 0:
		fmt.Fprintln(stdout, "No folder is waiting in the queue. filecompare queue add ORIGINAL NEW adds one.")
	default:
		fmt.Fprintf(stdout, "Queue finished: %d folders. Compare them when you're ready.\n", n)
	}
	if failed {
		return 1
	}
	return 0
}
