package main

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/philng/file-compare/engine"
	"github.com/philng/file-compare/internal/notify"
)

const pauseUsage = `Usage: filecompare pause [--now] NEW
       filecompare resume NEW

pause asks the encode running into NEW to pause once the file in progress
is done; resume lets it carry on (or calls off a pause still waiting for
its file). With --now (Linux and macOS only) the encode pauses at once:
a full encode or quality check is frozen where it is, and a quality
search finishes the sample in progress first. Nothing is lost either way,
and the paused time is left out of the recorded times. The encode shows a
desktop notification once it has paused, where the system can show one.
`

// notifySend shows a desktop notification; tests replace it.
var notifySend = notify.Send

func runPause(args []string, resume bool, stdout, stderr io.Writer) int {
	name := "filecompare pause"
	if resume {
		name = "filecompare resume"
	}
	fs := flag.NewFlagSet(name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprint(stderr, pauseUsage); fs.PrintDefaults() }
	now := false
	if !resume {
		fs.BoolVar(&now, "now", false, "pause at once instead of after the file in progress (Linux and macOS)")
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	var dirs []string
	for fs.NArg() > 0 { // flags may come after NEW too
		dirs = append(dirs, fs.Arg(0))
		if err := fs.Parse(fs.Args()[1:]); err != nil {
			return 2
		}
	}
	if len(dirs) != 1 {
		fs.Usage()
		return 2
	}
	dir := dirs[0]
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		fmt.Fprintf(stderr, "error: %s is not a folder\n", dir)
		return 1
	}
	if resume {
		_, st := engine.ReadPause(dir)
		if err := engine.ResumePause(dir); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		if st != nil {
			fmt.Fprintln(stdout, "Resuming.")
		} else {
			fmt.Fprintln(stdout, "Not paused; any pause still waiting for its file is called off.")
		}
		return 0
	}
	mode := engine.PauseAfterFile
	if now {
		mode = engine.PauseNow
	}
	if err := engine.RequestPause(dir, mode, "command line"); err != nil {
		fmt.Fprintln(stderr, "error:", err)
		if errors.Is(err, engine.ErrPauseNowUnsupported) {
			return 2
		}
		return 1
	}
	if mode == engine.PauseNow {
		fmt.Fprintln(stdout, "Pausing now (a quality search finishes its sample first). filecompare resume to carry on.")
	} else {
		fmt.Fprintln(stdout, "Pausing once the file in progress is done. filecompare resume to carry on or call it off.")
	}
	fmt.Fprintln(stdout, "Only an encode running into this folder pauses; the next encode starts without it.")
	return 0
}

// pauseText is the encode's line for a pause event.
func pauseText(e engine.EncodeEvent) string {
	from := ""
	if e.Note != "" {
		from = " (asked from the " + e.Note + ")"
	}
	switch e.Kind {
	case engine.EncodePauseRequest:
		switch {
		case !e.Paused:
			return "pause called off"
		case engine.PauseMode(e.Stage) == engine.PauseNow:
			return "pausing now" + from
		default:
			return "pausing once this file is done" + from
		}
	case engine.EncodePaused:
		at := time.Now().Format("15:04")
		if e.Why != "" {
			return "paused after " + e.Why + " at " + at + from + "; filecompare resume to carry on"
		}
		return "paused in the " + e.Stage + " at " + at + from + "; filecompare resume to carry on"
	case engine.EncodeResumed:
		return "resumed after a pause of " + engine.ShortDuration(e.Time)
	}
	return ""
}
