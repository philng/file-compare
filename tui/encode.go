package tui

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"

	"github.com/philng/file-compare/engine"
	"github.com/philng/file-compare/internal/fftools"
	"github.com/philng/file-compare/internal/notify"
	"github.com/philng/file-compare/internal/settings"
	"github.com/philng/file-compare/internal/tablestyle"
)

// The encode screens: from the preview, `e` encodes the originals that
// have no AV1 file yet into the New folder, then returns to the preview.

type (
	encodePlanMsg struct {
		plan *engine.EncodePlan
		err  error
	}
	encodeEventMsg struct{ ev engine.EncodeEvent }
	encodeDoneMsg  struct {
		err               error
		htmlPath, csvPath string
		dashboard         string
		reportErr         error
		searchLog         string
	}
	estimateDoneMsg struct {
		est       *engine.EncodeEstimate
		err       error
		searchLog string
		dashboard string
	}
)

// encodeState is the part of Model used by the encode screens.
type encodeState struct {
	preset  engine.EncodePreset
	opts    engine.EncodeOptions
	plan    *engine.EncodePlan
	planErr error
	confirm bool
	cancel  context.CancelCauseFunc
	// stopKey is the key that asked to stop a running encode, waiting for
	// y; stopped says what stopped it, for the done screen.
	stopKey string
	stopped string
	events  chan tea.Msg
	// current file: search steps so far and the latest progress
	current *engine.EncodeJob
	index   int
	total   int
	steps   []engine.EncodeEvent
	// group describes the file an estimate tests for its batch group.
	group string
	prog  engine.EncodeEvent
	stage engine.EncodeEvent // what the quality search is running
	done  float64            // of the current file, 0 to 1
	// skipped: files skipped so far this run; skippedBefore: files the
	// plan skipped before it started (already done).
	skipped, skippedBefore int
	runErr                 error
	started                time.Time

	// Pausing (see engine.RequestPause): the pause asked for and by whom
	// ("" none), and while paused, where, after which file and since when.
	// pausedTotal is the time paused so far, left out of the time left.
	pauseAsked               engine.PauseMode
	pauseBy                  string
	paused                   bool
	pausedWhere, pausedAfter string
	pausedSince              time.Time
	pausedTotal              time.Duration
	pauseErr                 error

	htmlPath, csvPath string
	reportErr         error
	// searchLog is the search log of the last encode or estimate.
	searchLog string
	// dashboard is the New folder's telemetry dashboard, rewritten after
	// each encode and estimate.
	dashboard string
	// dashURL is where the app serves the dashboard ("" if it doesn't);
	// dashErr why it couldn't, or why d couldn't open it.
	dashURL string
	dashErr error

	// The whole-folder estimate (t): estimating shows its progress on the
	// encoding screen; clips saves scenes to watch while estimating.
	estimating  bool
	clips       bool
	estimate    *engine.EncodeEstimate
	estimateErr error

	picks picksState

	ff ffmpegState
}

// initEncode sets the encode options from the saved settings and the
// config.
func (m *Model) initEncode(saved settings.Settings) {
	m.enc.preset = saved.EncodePresetOrDefault()
	m.applyPreset(saved.EncodeOptions(m.enc.preset))
}

// presetOptions are the current preset's options as they come.
func (m Model) presetOptions() engine.EncodeOptions {
	o, _ := engine.EncodeOptionsFor(m.enc.preset)
	return o
}

// applyPreset sets the encode options to o, with the programs, the file
// selection, the skip rules from the config, and the threshold.
func (m *Model) applyPreset(o engine.EncodeOptions) {
	if m.cfg.Encode.FFmpeg != "" {
		o.FFmpeg = m.cfg.Encode.FFmpeg
	}
	if m.cfg.Encode.FFprobe != "" {
		o.FFprobe = m.cfg.Encode.FFprobe
	}
	o.Extensions, o.AllFiles = m.opts.Extensions, m.opts.AllFiles
	// The config can change the skip rules: negative turns one off.
	if v := m.cfg.Encode.MinSizeBytes; v != 0 {
		o.MinSizeBytes = max(v, 0)
	}
	if v := m.cfg.Encode.LeanBitsPerPixel; v != 0 {
		o.LeanBitsPerPixel = max(v, 0)
	}
	o.ThresholdPercent = m.opts.ThresholdPercent
	m.enc.opts = o
}

func (m Model) buildEncodePlan() tea.Cmd {
	dirs, opts := m.dirs, m.enc.opts
	opts.ThresholdPercent = m.opts.ThresholdPercent // the comparison's rule
	opts.Only = nil                                 // the screen lists every file, ticked or not
	return func() tea.Msg {
		p, err := engine.BuildEncodePlan(dirs[0], dirs[1], dirs[2], opts)
		return encodePlanMsg{p, err}
	}
}

func (m *Model) startEncode() tea.Cmd {
	ctx, cancel := context.WithCancelCause(context.Background())
	m.enc.cancel, m.step, m.enc.stopKey, m.enc.stopped = cancel, stepEncoding, "", ""
	m.enc.pauseAsked, m.enc.pauseBy, m.enc.paused, m.enc.pausedTotal, m.enc.pauseErr = "", "", false, 0, nil
	m.enc.current, m.enc.steps, m.enc.prog, m.enc.index, m.enc.runErr = nil, nil, engine.EncodeEvent{}, 0, nil
	if !m.queueRunning() { // a queue folder comes with its own picks
		m.enc.plan = m.pickedPlan()
	}
	m.enc.total = len(m.enc.plan.Queued())
	m.enc.skipped, m.enc.skippedBefore = 0, len(m.enc.plan.Jobs)-m.enc.total
	m.enc.started = m.now()
	ch := make(chan tea.Msg, 64)
	m.enc.events = ch
	plan, started, version := m.enc.plan, m.enc.started, m.cfg.Version
	go func() {
		var lastSent time.Time
		runLog, _ := engine.OpenEncodeLog(plan, plan.NewRoot, started, version)
		searchLog := openSearchLog(plan, "Encode", started)
		err := engine.RunEncode(ctx, plan, engine.EncodeRunOptions{Log: runLog, SearchLog: searchLog, Version: version, OnEvent: func(e engine.EncodeEvent) {
			if (e.Kind == engine.EncodeProgress || e.Kind == engine.EncodeStage || e.Kind == engine.EncodeCheck) && time.Since(lastSent) < 200*time.Millisecond {
				return
			}
			lastSent = time.Now()
			ch <- encodeEventMsg{e}
		}})
		html, csv, rerr := engine.WriteEncodeReports(plan, plan.NewRoot, started)
		_ = engine.CloseEncodeLog(runLog, plan, err)
		dash, _ := engine.WriteDashboard(plan.NewRoot, time.Now())
		ch <- encodeDoneMsg{err: err, htmlPath: html, csvPath: csv, reportErr: rerr, searchLog: closeSearchLog(searchLog), dashboard: dash}
	}()
	return waitFor(ch)
}

// startEstimate tests one typical file of each batch group in the
// background, showing its progress on the encoding screen.
func (m *Model) startEstimate() tea.Cmd {
	ctx, cancel := context.WithCancelCause(context.Background())
	m.enc.cancel, m.step, m.enc.estimating, m.enc.stopKey, m.enc.stopped = cancel, stepEncoding, true, "", ""
	m.enc.current, m.enc.steps, m.enc.prog, m.enc.index, m.enc.total = nil, nil, engine.EncodeEvent{}, 0, 0
	m.enc.skipped, m.enc.skippedBefore = 0, 0
	m.enc.estimate, m.enc.estimateErr = nil, nil
	m.enc.started = m.now()
	ch := make(chan tea.Msg, 64)
	m.enc.events = ch
	whole := len(m.enc.plan.Queued())
	m.enc.plan = m.pickedPlan()
	m.enc.picks.estimated, m.enc.picks.changed = 0, false
	if n := len(m.enc.plan.Queued()); n < whole {
		m.enc.picks.estimated = n
	}
	plan, clips, started, version := m.enc.plan, m.enc.clips, m.enc.started, m.cfg.Version
	go func() {
		var lastSent time.Time
		searchLog := openSearchLog(plan, "Estimate", started)
		est, err := engine.EstimateEncode(ctx, plan, engine.EstimateOptions{Clips: clips, SearchLog: searchLog, Version: version, OnEvent: func(e engine.EncodeEvent) {
			if (e.Kind == engine.EncodeProgress || e.Kind == engine.EncodeStage || e.Kind == engine.EncodeCheck) && time.Since(lastSent) < 200*time.Millisecond {
				return
			}
			lastSent = time.Now()
			ch <- encodeEventMsg{e}
		}})
		dash, _ := engine.WriteDashboard(plan.NewRoot, time.Now())
		ch <- estimateDoneMsg{est, err, closeSearchLog(searchLog), dash}
	}()
	return waitFor(ch)
}

func (m Model) updateEncode(msg tea.Msg) (Model, tea.Cmd, bool) {
	if next, cmd, ok := m.updateFFmpeg(msg); ok {
		return next, cmd, true
	}
	switch msg := msg.(type) {
	case encodePlanMsg:
		m.enc.plan, m.enc.planErr = msg.plan, msg.err
		m.placeCursor()
		return m, nil, true
	case encodeEventMsg:
		e := msg.ev
		switch e.Kind {
		case engine.EncodeJobStarted:
			m.enc.current, m.enc.index, m.enc.steps, m.enc.prog = e.Job, e.Index, nil, engine.EncodeEvent{}
			m.enc.group = e.Tested
			if m.enc.estimating {
				m.enc.total = e.Total
			}
			m.enc.stage, m.enc.done = engine.EncodeEvent{}, 0
		case engine.EncodeSearchStep, engine.EncodeSearchDone, engine.EncodeRecheck, engine.EncodeSearchNote:
			m.enc.steps = append(m.enc.steps, e)
			m.enc.stage = engine.EncodeEvent{}
		case engine.EncodeStage:
			m.enc.stage = e
		case engine.EncodeProgress, engine.EncodeCheck:
			m.enc.prog, m.enc.stage = e, engine.EncodeEvent{}
		case engine.EncodeJobFinished:
			if e.Job != nil && e.Job.Status == engine.EncodeSkipped {
				m.enc.skipped++
			}
		case engine.EncodePauseRequest:
			m.enc.pauseAsked, m.enc.pauseBy = "", ""
			if e.Paused {
				m.enc.pauseAsked, m.enc.pauseBy = engine.PauseMode(e.Stage), e.Note
			}
		case engine.EncodePaused:
			m.enc.paused, m.enc.pausedWhere, m.enc.pausedAfter, m.enc.pausedSince = true, e.Stage, e.Why, m.now()
			title, body := engine.PausedNotice(e, m.enc.current)
			_ = notifySend(title, body)
		case engine.EncodeResumed:
			m.enc.paused, m.enc.pauseAsked, m.enc.pauseBy = false, "", ""
			m.enc.pausedTotal += e.Time
		}
		if e.Kind == engine.EncodeStage || e.Kind == engine.EncodeSearchStep || e.Kind == engine.EncodeProgress || e.Kind == engine.EncodeCheck {
			m.enc.done = max(m.enc.done, e.Done)
		}
		return m, waitFor(m.enc.events), true
	case estimateDoneMsg:
		// The estimate prepared the plan's files; a fresh plan lists them
		// as before (the searches are in the cache now).
		m.enc.estimate, m.enc.estimateErr, m.enc.cancel, m.enc.estimating = msg.est, msg.err, nil, false
		m.enc.searchLog, m.enc.dashboard = msg.searchLog, msg.dashboard
		m.step = stepEncodeSetup
		return m, m.buildEncodePlan(), true
	case encodeDoneMsg:
		m.enc.runErr, m.enc.cancel, m.step = msg.err, nil, stepEncodeDone
		m.enc.htmlPath, m.enc.csvPath, m.enc.reportErr, m.enc.searchLog = msg.htmlPath, msg.csvPath, msg.reportErr, msg.searchLog
		m.enc.dashboard = msg.dashboard
		m.report.SetContent(m.encodeReportText())
		m.resize()
		if m.queueRunning() {
			return m, m.queueEncodeDone(msg.err), true
		}
		return m, nil, true
	}
	return m, nil, false
}

func (m Model) handleEncodeKey(key string) (tea.Model, tea.Cmd) {
	switch m.step {
	case stepEncodeSetup:
		if next, cmd, ok := m.handleFFmpegKey(key); ok {
			return next, cmd
		}
		if m.enc.confirm {
			m.enc.confirm = false
			if key == "y" || key == "Y" {
				return m, m.startEncode()
			}
			return m, nil
		}
		if m.pickKey(key) {
			return m, nil
		}
		switch key {
		case "q":
			m.quitting = true
			return m, tea.Quit
		case "esc":
			m.step = stepPreview
			return m, nil
		case "s":
			m.openSettings(stepEncodeSetup)
			return m, nil
		case "t":
			if len(m.ticked()) > 0 && m.enc.opts.TargetVMAF > 0 {
				return m, m.startEstimate()
			}
			return m, nil
		case "v":
			m.enc.clips = !m.enc.clips
			return m, nil
		case "d":
			m.openDashboard()
			return m, nil
		case "a":
			if m.cfg.Queue != nil && m.enc.plan != nil && (len(m.ticked()) > 0 || len(m.enc.plan.Queued()) == 0) {
				m.addToQueue()
			}
			return m, nil
		case "u":
			if m.cfg.Queue != nil {
				m.openQueue()
			}
			return m, nil
		case "enter", "r":
			if len(m.ticked()) > 0 {
				m.enc.confirm = true
			}
			return m, nil
		}
		return m, nil

	case stepEncoding:
		if m.enc.stopKey == "" && key == "d" {
			m.openDashboard()
			return m, nil
		}
		if m.enc.stopKey == "" && !m.enc.estimating && (key == "p" || key == "P") {
			m.pauseKeyPressed(key)
			return m, nil
		}
		m.stopKeyPressed(key)
		return m, nil

	case stepEncodeDone:
		switch key {
		case "d":
			m.openDashboard()
			return m, nil
		case "u":
			m.openQueue()
			return m, nil
		case "q":
			m.quitting = true
			return m, tea.Quit
		case "enter", "esc":
			m.step, m.plan, m.confirm = stepPreview, nil, false
			m.queue.finished, m.queue.ended, m.queue.ran = 0, "", false
			return m, m.buildPlan()
		}
	}
	return m, nil
}

func (m Model) encodeSettingsLine() string {
	o := m.enc.opts
	search := "on, VMAF " + fmt.Sprint(o.TargetVMAF)
	if o.TargetVMAF == 0 {
		search = fmt.Sprintf("off, fixed CRF %d", o.CRF)
	}
	speed := itoa(o.Preset)
	if !o.FixedSpeed && o.TargetVMAF > 0 {
		speed = "4–8 to fit the budget"
	}
	check := "off"
	if o.CheckEvery > 0 && o.TargetVMAF > 0 {
		check = engine.CheckStage(o.CheckEvery)
	}
	line := fmt.Sprintf("Preset: %s · quality search: %s · speed %s · film grain %s · batch similar files: %s · quality check: %s · clips to watch: %s",
		settingStyle.Render(string(m.enc.preset)), settingStyle.Render(search), settingStyle.Render(speed),
		settingStyle.Render(engine.GrainLabel(o.FilmGrain)), settingStyle.Render(onOff(o.Batch)), settingStyle.Render(check),
		settingStyle.Render(onOff(m.enc.clips)))
	if k := o.FourKMode(); k != "" {
		line += " · " + settingStyle.Render(k)
	}
	return line
}

func (m Model) renderEncode(b *strings.Builder) {
	switch m.step {
	case stepEncodeSetup:
		b.WriteString(titleStyle.Render("Encode originals to AV1") + dimStyle.Render("  writes AV1 copies into the New folder, then you compare as usual") + "\n")
		b.WriteString(m.foldersLine() + "\n\n")
		b.WriteString(m.encodeSettingsLine() + "\n")
		if e := m.folderEstimate(); e != "" {
			b.WriteString(e + "\n")
		}
		b.WriteString(dimStyle.Render(m.enc.preset.Describe()) + "\n\n")
		if m.renderFFmpeg(b) {
			return
		}
		switch {
		case m.enc.planErr != nil:
			b.WriteString(errStyle.Render("Error: "+m.enc.planErr.Error()) + "\n\n")
			b.WriteString(help("esc", "back", "q", "quit"))
			return
		case m.enc.plan == nil:
			b.WriteString("Scanning…\n")
			return
		}
		queued, ticked := m.enc.plan.Queued(), m.ticked()
		s := engine.SummarizeEncode(m.enc.plan)
		var size int64
		for _, j := range ticked {
			size += j.Source.Size
		}
		count := okStyle.Render(itoa(len(ticked)))
		if len(ticked) < len(queued) {
			count += " of " + itoa(len(queued))
		}
		fmt.Fprintf(b, "To encode: %s (%s) · already done or skipped: %d\n\n", count, engine.HumanSize(size), s.Skipped)
		// The question or key help goes below the list; size the list so
		// it fits on screen with everything above it, wrapped.
		footer := m.dashboardLine() + "\n" + m.queueSetupLines() + m.encodeSetupFooter(len(queued), len(ticked))
		rows := max(3, m.height-linesTall(b.String(), m.width)-linesTall(footer, m.width)-1)
		b.WriteString(m.jobList(rows) + "\n\n")
		b.WriteString(footer)

	case stepEncoding:
		if m.enc.estimating {
			b.WriteString(titleStyle.Render("Estimating "+m.estimateOf()) + dimStyle.Render("  testing one typical file of each batch group; nothing is encoded into New") + "\n\n")
		} else {
			b.WriteString(titleStyle.Render("Encoding to AV1") + dimStyle.Render("  "+m.enc.opts.Mode()) + "\n")
			if m.queueRunning() {
				b.WriteString(m.queueLine() + "\n" + m.foldersLine() + "\n")
			}
			b.WriteString("\n")
		}
		j := m.enc.current
		if j == nil {
			b.WriteString("Starting…\n\n")
		} else {
			info := engine.HumanSize(j.Source.Size)
			if d, ok := m.enc.estimate.FileTime(j.Source.Rel); ok && !m.enc.estimating {
				info += " · estimated " + engine.EstimatedTimeText(d, ok) + " to encode"
			}
			fmt.Fprintf(b, "%d/%d  %s  %s\n", m.enc.index, m.enc.total, j.Name(), dimStyle.Render(info))
			if m.enc.group != "" {
				b.WriteString(dimStyle.Render(m.enc.group) + "\n")
			}
			b.WriteString("\n")
			if len(m.enc.steps) > 0 {
				b.WriteString(engine.StyledSearchHeader(tableStyle) + "\n")
			}
			for _, s := range m.enc.steps {
				switch s.Kind {
				case engine.EncodeSearchNote:
					b.WriteString(engine.SearchNoteLine(s, tableStyle) + "\n")
				case engine.EncodeRecheck:
					b.WriteString(warnStyle.Render(fmt.Sprintf("Close to the %g%% threshold: re-checking CRF %d with %.0f more samples", m.opts.ThresholdPercent, s.CRF, s.Percent)) + "\n")
				default:
					b.WriteString(engine.StyledSearchRow(s, tableStyle) + "\n")
				}
			}
			if m.enc.prog.Kind == engine.EncodeCheck {
				fmt.Fprintf(b, "\nChecking quality on %s\n", m.enc.prog.Stage)
				b.WriteString(m.fileBar.ViewAs(m.enc.prog.Percent/100) + "\n")
			} else if m.enc.prog.Kind == engine.EncodeProgress {
				fmt.Fprintf(b, "\nEncoding at CRF %d  %s\n", m.enc.prog.CRF, dimStyle.Render(m.enc.prog.Speed))
				b.WriteString(m.fileBar.ViewAs(m.enc.prog.Percent/100) + "\n")
			} else if m.enc.stage.Kind == engine.EncodeStage {
				fmt.Fprintf(b, "\nChoosing quality: trying CRF %d, %s\n", m.enc.stage.CRF, m.enc.stage.Stage)
				b.WriteString(m.fileBar.ViewAs(m.enc.stage.Percent/100) + "\n")
			} else if m.enc.opts.TargetVMAF > 0 {
				b.WriteString("\nChoosing quality…\n")
			}
		}
		done := float64(max(0, m.enc.index-1))
		if m.enc.current != nil {
			done += m.enc.done
		}
		frac := done / float64(max(1, m.enc.total))
		b.WriteString("\nOverall " + dimStyle.Render(fmt.Sprintf("%d files", m.enc.total)+m.skippedText()+etaText(m.now().Sub(m.enc.started)-m.pausedFor(), frac)) + "\n")
		b.WriteString(m.bar.ViewAs(frac) + "\n\n")
		b.WriteString(m.dashboardLine() + "\n\n")
		if m.enc.stopKey != "" {
			b.WriteString(warnStyle.Render(fmt.Sprintf("Stop encoding (%s pressed)? The file in progress is discarded; finished files are kept. y/n", m.enc.stopKey)) + "\n")
		} else if m.enc.estimating {
			b.WriteString(help("esc", "stop the estimate (tested files stay in the cache)"))
		} else {
			if l := m.pauseLine(); l != "" {
				b.WriteString(l + "\n")
			}
			if m.enc.pauseErr != nil {
				b.WriteString(errStyle.Render("Pause: "+m.enc.pauseErr.Error()) + "\n")
			}
			keys := []string{"esc", "stop (the file in progress is discarded; finished files are kept)"}
			if !m.enc.paused && m.enc.pauseAsked == "" {
				keys = append(keys, "p", "pause after this file")
				if engine.PauseNowSupported {
					keys = append(keys, "P", "pause now")
				}
			}
			b.WriteString(help(keys...))
		}

	case stepEncodeDone:
		heading := okStyle.Render("Encoding finished.")
		if m.enc.runErr != nil {
			if m.enc.runErr == context.Canceled {
				heading = warnStyle.Render("Stopped. Run it again to continue where it left off.")
				if m.enc.stopped != "" {
					heading = warnStyle.Render("Stopped (" + m.enc.stopped + "). Run it again to continue where it left off.")
				}
			} else {
				heading = errStyle.Render("Error: " + m.enc.runErr.Error())
				if errors.Is(m.enc.runErr, engine.ErrTools) {
					heading += "\n" + dimStyle.Render(fftools.FixHint())
				}
			}
		}
		b.WriteString(heading + "\n\n")
		if m.queue.ran && !m.queueRunning() {
			b.WriteString(infoStyle.Render(m.queueRunLine()) + "\n\n")
		}
		s := engine.SummarizeEncode(m.enc.plan)
		fmt.Fprintf(b, "Encoded %d · skipped %d · failed %s · cancelled %d", s.Encoded, s.Skipped, errCount(s.Failed), s.Cancelled)
		if s.SourceBytes > 0 {
			fmt.Fprintf(b, " · %s → %s (%.1f%% smaller)", engine.HumanSize(s.SourceBytes), engine.HumanSize(s.OutputBytes),
				100-float64(s.OutputBytes)/float64(s.SourceBytes)*100)
		}
		if s.NotWorth > 0 {
			fmt.Fprintf(b, "\n%s", dimStyle.Render(fmt.Sprintf("%d not worth encoding: predicted to lose the comparison at the %g%% threshold", s.NotWorth, m.enc.plan.Options.ThresholdPercent)))
		}
		if s.Redone > 0 {
			fmt.Fprintf(b, "\n%s", dimStyle.Render(fmt.Sprintf("%d redone: fell short in the quality check, searched and encoded again at a lower CRF", s.Redone)))
		}
		if s.CheckShort > 0 {
			fmt.Fprintf(b, "\n%s", warnStyle.Render(fmt.Sprintf("%d encoded but short of the target in the quality check: see the report", s.CheckShort)))
		}
		var f strings.Builder
		switch {
		case m.enc.reportErr != nil:
			f.WriteString(errStyle.Render("Report not written: "+m.enc.reportErr.Error()) + "\n")
		case m.enc.htmlPath != "":
			f.WriteString(dimStyle.Render("Report: ") + m.enc.htmlPath + "\n" + dimStyle.Render("        ") + m.enc.csvPath + "\n")
		}
		if m.enc.searchLog != "" {
			f.WriteString(dimStyle.Render("Search log: ") + m.enc.searchLog + "\n")
		}
		if m.enc.dashboard != "" {
			f.WriteString(dimStyle.Render("Dashboard file: ") + m.enc.dashboard + "\n")
		}
		if m.enc.dashURL != "" {
			f.WriteString(m.dashboardLine() + "\n")
		}
		if m.cfg.Queue != nil {
			f.WriteString(help("↑↓", "scroll", "enter", "compare now", "u", "queue", "q", "quit"))
		} else {
			f.WriteString(help("↑↓", "scroll", "enter", "compare now", "q", "quit"))
		}
		b.WriteString("\n\n" + m.reportView(b.String()+"\n\n", f.String()) + "\n")
		b.WriteString(f.String())
	}
}

// serveDashboard serves the New folder's dashboard (Config.ServeDashboard)
// for the encode screens.
func (m *Model) serveDashboard() {
	if m.cfg.ServeDashboard == nil {
		return
	}
	m.enc.dashURL, m.enc.dashErr = m.cfg.ServeDashboard(m.dirs[1])
}

// dashboardLine is the encode screens' link to the served dashboard, or
// how to serve it by hand.
func (m Model) dashboardLine() string {
	if m.enc.dashURL == "" {
		line := dimStyle.Render("Dashboard: ") + "filecompare dashboard --serve " + engine.ShellArg(m.dirs[1])
		if m.enc.dashErr != nil {
			line += "\n" + errStyle.Render("Couldn't serve it here: "+m.enc.dashErr.Error())
		}
		return line
	}
	line := dimStyle.Render("Dashboard: ") + linkStyle.Hyperlink(m.enc.dashURL).Render(m.enc.dashURL) + "  " + help("d", "open in the browser")
	if m.enc.dashErr != nil {
		line += "\n" + errStyle.Render("Couldn't open the browser: "+m.enc.dashErr.Error())
	}
	return line
}

// openDashboard opens the served dashboard in the browser (d).
func (m *Model) openDashboard() {
	m.enc.dashErr = nil
	if m.enc.dashURL == "" || m.cfg.OpenURL == nil {
		return
	}
	m.enc.dashErr = m.cfg.OpenURL(m.enc.dashURL)
}

// encodeSetupFooter is the encode screen's last line: the start question,
// or the key help.
func (m Model) encodeSetupFooter(queued, ticked int) string {
	if m.enc.confirm {
		return warnStyle.Render(fmt.Sprintf("Encode %d files into %s? This can take hours; esc asks before stopping and a rerun continues. y/n", ticked, m.dirs[1]))
	}
	var pairs []string
	if queued > 0 {
		pairs = append(pairs, "↑↓", "choose", "space", "tick", "c", "tick all/none")
	}
	if ticked > 0 {
		pairs = append(pairs, "enter", "start")
		if m.enc.opts.TargetVMAF > 0 {
			pairs = append(pairs, "t", "estimate", "v", "clips")
		}
	}
	if m.cfg.Queue != nil {
		if ticked > 0 {
			pairs = append(pairs, "a", "add to queue")
		}
		pairs = append(pairs, "u", "queue")
	}
	pairs = append(pairs, "s", "settings", "esc", "back", "q", "quit")
	return help(pairs...)
}

func (m Model) encodeReportText() string {
	var b strings.Builder
	for _, j := range m.enc.plan.Jobs {
		switch j.Status {
		case engine.EncodeDone:
			detail := fmt.Sprintf("CRF %d", j.CRF)
			if j.CRFFrom != "" && j.CRFFrom != engine.FromFixed {
				detail += " (" + j.CRFFrom + ")"
			}
			if j.VMAF > 0 {
				detail += fmt.Sprintf(", VMAF %.1f", j.VMAF)
			}
			fmt.Fprintf(&b, "%s %s  %s\n", okStyle.Render("encoded"), j.Name(),
				dimStyle.Render(fmt.Sprintf("%s, %s → %s", detail, engine.HumanSize(j.Source.Size), engine.HumanSize(j.OutputSize))))
			if c := engine.CheckText(j); c != "" {
				style := dimStyle
				if j.CheckShort {
					style = warnStyle
				}
				fmt.Fprintf(&b, "        %s\n", style.Render(c))
			}
		case engine.EncodeFailed:
			fmt.Fprintf(&b, "%s %s  %s\n", errStyle.Render("failed "), j.Name(), dimStyle.Render(j.Note))
		case engine.EncodeCancelled:
			fmt.Fprintf(&b, "%s %s\n", warnStyle.Render("stopped"), j.Name())
		case engine.EncodeSkipped:
			if !strings.HasPrefix(j.Note, "Already done") {
				fmt.Fprintf(&b, "%s %s  %s\n", dimStyle.Render("skipped"), j.Name(), dimStyle.Render(j.Note))
			}
		}
	}
	return b.String()
}

// etaText is " · about N min left" once there is enough progress to
// estimate it from, else "".
func etaText(elapsed time.Duration, done float64) string {
	if left, ok := engine.Remaining(elapsed, done); ok {
		return " · " + engine.LeftText(left)
	}
	return ""
}

// nextPreset is the preset after p in engine.EncodePresets, wrapping round.
func nextPreset(p engine.EncodePreset) engine.EncodePreset {
	for i, q := range engine.EncodePresets {
		if q == p {
			return engine.EncodePresets[(i+1)%len(engine.EncodePresets)]
		}
	}
	return engine.EncodePresets[0]
}

// folderEstimate describes the last whole-folder estimate (t), or how
// to get one.
func (m Model) folderEstimate() string {
	switch {
	case m.enc.estimateErr != nil && errors.Is(m.enc.estimateErr, context.Canceled):
		return warnStyle.Render("Estimate stopped.")
	case m.enc.estimateErr != nil:
		return errStyle.Render("Estimate failed: " + m.enc.estimateErr.Error())
	case m.enc.estimate == nil:
		if m.enc.opts.TargetVMAF <= 0 {
			return ""
		}
		return dimStyle.Render("Press t to estimate the whole folder's size and encoding time (tests one file per batch group).")
	}
	e := m.enc.estimate
	var b strings.Builder
	if m.enc.picks.changed {
		b.WriteString(warnStyle.Render("The ticks changed since this estimate; t estimates again.") + "\n")
	}
	if e.Files > 0 {
		b.WriteString(okStyle.Render(fmt.Sprintf("Estimated for %s: %s of encoding, %d files %s -> about %s (%.0f%% smaller)",
			m.estimateOf(), engine.AboutDuration(e.Time), e.Files, engine.HumanSize(e.SourceBytes), engine.HumanSize(e.Bytes),
			100-float64(e.Bytes)/float64(max(e.SourceBytes, 1))*100)))
	} else {
		b.WriteString(warnStyle.Render("Estimated for " + m.estimateOf() + ": nothing worth encoding"))
	}
	if e.SkipFiles > 0 {
		b.WriteString(dimStyle.Render(fmt.Sprintf(" · %d skipped (%s)", e.SkipFiles, engine.HumanSize(e.SkipBytes))))
	}
	b.WriteString(dimStyle.Render(fmt.Sprintf("  from %d tested files", len(e.Tested))))
	if len(e.Tested) > 0 {
		b.WriteString("\n\n" + engine.EstimateTableHeader(tableStyle))
		for _, j := range e.Tested {
			b.WriteString("\n" + engine.EstimateRow(j, tableStyle))
		}
	}
	if len(e.Clips) > 0 {
		b.WriteString("\n" + dimStyle.Render("Clips to watch: ") + filepath.Dir(e.Clips[0]))
	}
	if m.enc.dashboard != "" {
		b.WriteString("\n" + dimStyle.Render("Dashboard file: ") + m.enc.dashboard)
	}
	if m.enc.searchLog != "" {
		b.WriteString("\n" + dimStyle.Render("Search log: ") + m.enc.searchLog)
	}
	return b.String()
}

// estimateOf names what the last estimate covers.
func (m Model) estimateOf() string {
	if n := m.enc.picks.estimated; n == 1 {
		return "the ticked file"
	} else if n > 0 {
		return fmt.Sprintf("the %d ticked files", n)
	}
	return "the whole folder"
}

// fileTimeCell is a queued file's estimated encoding time in the encode
// list, from the estimate (t).
func fileTimeCell(est *engine.EncodeEstimate, rel string) string {
	d, ok := est.FileTime(rel)
	cell := fmt.Sprintf("%8s", engine.EstimatedTimeText(d, ok))
	if !ok {
		return dimStyle.Render(cell)
	}
	return infoStyle.Render(cell)
}

// tableStyle colours the search and estimate tables.
var tableStyle = tablestyle.Styler()

// openSearchLog starts the search log of an encode or estimate in New;
// nil when there's no search, or the log can't be written.
func openSearchLog(plan *engine.EncodePlan, what string, when time.Time) *engine.SearchLog {
	if plan.Options.TargetVMAF <= 0 {
		return nil
	}
	l, err := engine.OpenSearchLog(plan.NewRoot, what, when, plan.Options)
	if err != nil {
		return nil
	}
	return l
}

// closeSearchLog finishes a search log and returns its path, or "".
func closeSearchLog(l *engine.SearchLog) string {
	if l == nil || l.Close() != nil {
		return ""
	}
	return l.Path()
}

// stopKeyPressed handles a key on the running encode screen. An estimate
// stops at once on esc or ctrl+c. An encode, which can run for hours, asks
// first: esc or ctrl+c asks "Stop encoding? y/n", y stops it, and any
// other key carries on, so one stray key can't end a run.
func (m *Model) stopKeyPressed(key string) {
	if m.enc.cancel == nil {
		return
	}
	stopKey := key == "esc" || key == "ctrl+c"
	switch {
	case m.enc.estimating && stopKey:
		m.enc.stopped = key + " pressed"
		m.enc.cancel(errors.New("stopped in the app: " + m.enc.stopped))
	case m.enc.stopKey != "" && (key == "y" || key == "Y"):
		m.enc.stopped = fmt.Sprintf("%s, then y, at %s", m.enc.stopKey, m.now().Format("15:04"))
		m.enc.cancel(errors.New("stopped in the app: " + m.enc.stopped))
		m.enc.stopKey = ""
	case m.enc.stopKey != "":
		m.enc.stopKey = "" // anything else: carry on
	case stopKey:
		m.enc.stopKey = key
	}
}

// notifySend shows a desktop notification; tests replace it.
var notifySend = notify.Send

// pauseKeyPressed asks for a pause, or calls it off: p after the file in
// progress, P at once (where engine.PauseNowSupported). Either resumes a
// paused run. The engine confirms with its events; the screen shows the
// request straight away.
func (m *Model) pauseKeyPressed(key string) {
	if m.enc.plan == nil || m.enc.cancel == nil {
		return
	}
	root := m.enc.plan.NewRoot
	m.enc.pauseErr = nil
	if m.enc.paused || m.enc.pauseAsked != "" {
		m.enc.pauseErr = engine.ResumePause(root)
		if m.enc.pauseErr == nil && !m.enc.paused {
			m.enc.pauseAsked, m.enc.pauseBy = "", ""
		}
		return
	}
	mode := engine.PauseAfterFile
	if key == "P" {
		if !engine.PauseNowSupported {
			m.enc.pauseErr = engine.ErrPauseNowUnsupported
			return
		}
		mode = engine.PauseNow
	}
	if m.enc.pauseErr = engine.RequestPause(root, mode, "app"); m.enc.pauseErr == nil {
		m.enc.pauseAsked, m.enc.pauseBy = mode, "app"
	}
}

// pausedFor is the time paused so far, the pause going on included.
func (m Model) pausedFor() time.Duration {
	d := m.enc.pausedTotal
	if m.enc.paused {
		d += m.now().Sub(m.enc.pausedSince)
	}
	return d
}

// pauseLine says whether the run is paused or about to be, and how to
// change that.
func (m Model) pauseLine() string {
	from := ""
	if m.enc.pauseBy != "" {
		from = " (asked from the " + m.enc.pauseBy + ")"
		if m.enc.pauseBy == "app" {
			from = ""
		}
	}
	switch {
	case m.enc.paused && m.enc.pausedAfter != "":
		return warnStyle.Render("Paused after "+m.enc.pausedAfter+" since "+m.enc.pausedSince.Format("15:04")+from+".") + " " + help("p", "resume")
	case m.enc.paused && m.enc.pausedWhere == "search":
		return warnStyle.Render("Paused in the quality search since "+m.enc.pausedSince.Format("15:04")+from+".") + " " + help("p", "resume")
	case m.enc.paused:
		return warnStyle.Render("Paused: the "+m.enc.pausedWhere+" is frozen where it was, since "+m.enc.pausedSince.Format("15:04")+from+".") + " " + help("p", "resume")
	case m.enc.pauseAsked == engine.PauseNow:
		return warnStyle.Render("Pausing as soon as the sample in progress is done"+from+"…") + " " + help("p", "call off")
	case m.enc.pauseAsked == engine.PauseAfterFile:
		return warnStyle.Render("Pausing once this file is done"+from+".") + " " + help("p", "call off")
	}
	return ""
}

// skippedText is the files skipped so far and before the run, for the
// overall progress line.
func (m Model) skippedText() string {
	t := ""
	if m.enc.skipped > 0 {
		t += fmt.Sprintf(" · %d skipped", m.enc.skipped)
	}
	if m.enc.skippedBefore > 0 {
		t += fmt.Sprintf(" · %d already done or skipped before starting", m.enc.skippedBefore)
	}
	return t
}
