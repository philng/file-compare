//go:build windows

package engine

import (
	"errors"
	"os"
)

// PauseNowSupported says whether PauseNow can freeze ffmpeg here. On
// Windows it can't: a pause waits for the file in progress.
const PauseNowSupported = false

type processHandle = *os.Process

var errNoSuspend = errors.New("not available on Windows")

func suspendProcess(*os.Process) error { return errNoSuspend }

func resumeProcess(*os.Process) error { return errNoSuspend }
