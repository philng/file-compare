//go:build !windows

package engine

import (
	"os"
	"syscall"
)

// PauseNowSupported says whether PauseNow can freeze ffmpeg here.
const PauseNowSupported = true

type processHandle = *os.Process

// suspendProcess freezes p where it is.
func suspendProcess(p *os.Process) error { return p.Signal(syscall.SIGSTOP) }

// resumeProcess lets p carry on.
func resumeProcess(p *os.Process) error { return p.Signal(syscall.SIGCONT) }
