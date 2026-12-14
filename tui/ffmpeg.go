package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/philng/file-compare/engine"
	"github.com/philng/file-compare/internal/fftools"
)

// Getting ffmpeg from the encode screen: when it opens, the ffmpeg in use
// is checked. If it can't encode and Config.SetupFFmpeg is set, `d`
// downloads filecompare's own copy (see setup-ffmpeg) with a progress
// line, then the screen carries on with it.

// SetupFFmpegFunc installs filecompare's own ffmpeg, reporting download
// progress, and returns the programs to use.
type SetupFFmpegFunc func(ctx context.Context, progress func(done, total int64)) (fftools.Tools, error)

type (
	toolsMsg      struct{ err error }
	ffProgressMsg struct{ done, total int64 }
	ffDoneMsg     struct {
		tools fftools.Tools
		err   error
	}
)

// ffmpegState is the part of encodeState about having a usable ffmpeg.
type ffmpegState struct {
	checked  bool
	err      error // from engine.CheckTools; nil when ffmpeg is fine
	busy     bool  // downloading
	done     int64
	total    int64
	setupErr error
	cancel   context.CancelFunc
	events   chan tea.Msg
}

// checkTools checks the ffmpeg the encode screen would use.
func (m Model) checkTools() tea.Cmd {
	opts := m.enc.opts
	return func() tea.Msg {
		return toolsMsg{engine.CheckTools(context.Background(), opts)}
	}
}

// needsFFmpeg reports whether the encode screen must get ffmpeg first.
func (m Model) needsFFmpeg() bool { return errors.Is(m.enc.ff.err, engine.ErrTools) }

func (m Model) canSetupFFmpeg() bool { return m.cfg.SetupFFmpeg != nil }

func (m *Model) startFFmpegSetup() tea.Cmd {
	ctx, cancel := context.WithCancel(context.Background())
	ch := make(chan tea.Msg, 16)
	m.enc.ff.busy, m.enc.ff.cancel, m.enc.ff.events = true, cancel, ch
	m.enc.ff.done, m.enc.ff.total, m.enc.ff.setupErr = 0, 0, nil
	setup := m.cfg.SetupFFmpeg
	go func() {
		lastPct := int64(-1)
		t, err := setup(ctx, func(done, total int64) {
			if total <= 0 {
				return
			}
			if pct := done * 100 / total; pct != lastPct {
				lastPct = pct
				select {
				case ch <- ffProgressMsg{done, total}:
				default: // the screen is behind; skip this update
				}
			}
		})
		ch <- ffDoneMsg{t, err}
	}()
	return waitFor(ch)
}

func (m Model) updateFFmpeg(msg tea.Msg) (Model, tea.Cmd, bool) {
	switch msg := msg.(type) {
	case toolsMsg:
		m.enc.ff.checked, m.enc.ff.err = true, msg.err
		return m, nil, true
	case ffProgressMsg:
		m.enc.ff.done, m.enc.ff.total = msg.done, msg.total
		return m, waitFor(m.enc.ff.events), true
	case ffDoneMsg:
		m.enc.ff.busy, m.enc.ff.cancel = false, nil
		if msg.err != nil {
			m.enc.ff.setupErr = msg.err
			return m, nil, true
		}
		m.cfg.Encode.FFmpeg, m.cfg.Encode.FFprobe = msg.tools.FFmpeg, msg.tools.FFprobe
		m.enc.opts.FFmpeg, m.enc.opts.FFprobe = msg.tools.FFmpeg, msg.tools.FFprobe
		m.enc.ff.checked, m.enc.ff.err = false, nil
		return m, tea.Batch(m.checkTools(), m.buildEncodePlan()), true
	}
	return m, nil, false
}

// handleFFmpegKey handles keys on the encode screen while ffmpeg is missing
// or downloading. ok is false when the key is for the normal screen.
func (m Model) handleFFmpegKey(key string) (tea.Model, tea.Cmd, bool) {
	if m.enc.ff.busy {
		if key == "esc" && m.enc.ff.cancel != nil {
			m.enc.ff.cancel()
		}
		return m, nil, true
	}
	if !m.needsFFmpeg() {
		return m, nil, false
	}
	switch key {
	case "d":
		if m.canSetupFFmpeg() {
			return m, m.startFFmpegSetup(), true
		}
		return m, nil, true
	case "enter", "r", "t":
		return m, nil, true // nothing can run without ffmpeg
	}
	return m, nil, false
}

// renderFFmpeg draws the "get ffmpeg" box; false when there's nothing to say.
func (m Model) renderFFmpeg(b *strings.Builder) bool {
	ff := m.enc.ff
	switch {
	case ff.busy:
		line := "Downloading ffmpeg for filecompare…"
		if ff.total > 0 {
			line = fmt.Sprintf("Downloading ffmpeg for filecompare: %d%% (%s of %s)", ff.done*100/ff.total, engine.HumanSize(ff.done), engine.HumanSize(ff.total))
		}
		b.WriteString(warnStyle.Render(line) + "\n")
		b.WriteString(dimStyle.Render("It's checked before use, and goes into filecompare's own folder, not your PATH.") + "\n\n")
		b.WriteString(help("esc", "stop the download"))
		return true
	case !m.needsFFmpeg():
		return false
	}
	b.WriteString(errStyle.Render("Can't encode yet: "+ff.err.Error()) + "\n")
	if ff.setupErr != nil {
		b.WriteString(errStyle.Render("Download failed: "+ff.setupErr.Error()) + "\n")
	}
	if m.canSetupFFmpeg() {
		b.WriteString(warnStyle.Render("Download a suitable ffmpeg now (roughly 100 MB)? It's kept in filecompare's own folder and doesn't change any other ffmpeg.") + "\n\n")
		b.WriteString(help("d", "download", "esc", "back", "q", "quit"))
	} else {
		b.WriteString(dimStyle.Render(fftools.FixHint()) + "\n\n")
		b.WriteString(help("esc", "back", "q", "quit"))
	}
	return true
}
