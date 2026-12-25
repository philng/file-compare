// Package tui is a terminal user interface for the comparison engine.
//
// It only uses the engine's public API (BuildPlan, Run, Summarize,
// WriteReports and the Event stream), so it can be replaced by another front
// end without touching the engine.
package tui

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"charm.land/bubbles/v2/progress"
	"charm.land/bubbles/v2/table"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"github.com/philng/file-compare/engine"
	"github.com/philng/file-compare/internal/settings"
)

var (
	titleStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("12"))
	selStyle   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("12"))
	dimStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	errStyle   = lipgloss.NewStyle().Foreground(lipgloss.Color("9"))
	okStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("10"))
	warnStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("11"))
	keyStyle   = lipgloss.NewStyle().Bold(true)
	linkStyle  = lipgloss.NewStyle().Underline(true).Foreground(lipgloss.Color("12"))
	// settingStyle marks the values of settings, infoStyle the facts
	// listed before each file (sizes, groups), so neither reads as part
	// of a file name.
	settingStyle = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("13"))
	infoStyle    = lipgloss.NewStyle().Foreground(lipgloss.Color("6"))
)

func itoa(n int) string { return strconv.Itoa(n) }

type step int

const (
	stepOriginal step = iota
	stepNew
	stepOutput
	stepPreview
	stepRunning
	stepDone
	stepEncodeSetup
	stepEncoding
	stepEncodeDone
	stepSettings
	stepQueue
)

var stepTitles = [...]string{
	stepOriginal: "Step 1 of 3 · Choose the Original folder",
	stepNew:      "Step 2 of 3 · Choose the New (AV1) folder",
	stepOutput:   "Step 3 of 3 · Choose the Output folder (kept files are moved here)",
}

// autoFolderTitle replaces the step titles when the New and Output folders
// are made from the Original folder's name.
const autoFolderTitle = "Choose the Original folder · Encoded and Merged folders are made beside it"

// Suffixes of the folders made beside the Original folder when only it is
// chosen: New (encoded AV1 copies) and Output (the merged library).
const (
	EncodedSuffix = "-encoded"
	MergedSuffix  = "-merged"
)

// AutoFolders returns the New (encoded) and Output (merged) folders that
// sit beside original: /media/Movies gives /media/Movies-encoded and
// /media/Movies-merged.
func AutoFolders(original string) (encoded, merged string) {
	o := filepath.Clean(original)
	return o + EncodedSuffix, o + MergedSuffix
}

// Config sets up the UI. Empty folders fall back to the remembered ones.
type Config struct {
	Original, New, Output string
	Options               engine.Options
	// ThresholdSet means Options.ThresholdPercent was given explicitly (even
	// if 0) and should win over the remembered value.
	ThresholdSet bool
	// Store remembers folders and options between runs. Nil disables it.
	Store *settings.Store
	// Encode supplies the ffmpeg and ffprobe programs for the encode screen
	// (empty means "ffmpeg" and "ffprobe" on PATH), and can change
	// MinSizeBytes and LeanBitsPerPixel (negative turns one off).
	Encode engine.EncodeOptions
	// SetupFFmpeg, if set, lets the encode screen download filecompare's
	// own ffmpeg when the one in use can't encode.
	SetupFFmpeg SetupFFmpegFunc
	// Now is used for report timestamps; nil means time.Now.
	Now func() time.Time
	// Version is recorded in each run log.
	Version string
	// ServeDashboard, if set, serves the dashboard of the New folder it is
	// given and returns its web address. The encode screens call it and
	// show the address as a link; d opens it with OpenURL.
	ServeDashboard func(newRoot string) (url string, err error)
	// OpenURL opens a web address in the browser; nil does nothing.
	OpenURL func(url string) error
	// Queue is the encoding queue; nil hides it.
	Queue *engine.Queue
}

type (
	planMsg struct {
		plan *engine.Plan
		err  error
	}
	eventMsg struct{ ev engine.Event }
	doneMsg  struct {
		err       error
		htmlPath  string
		csvPath   string
		logPath   string
		reportErr error
	}
)

// Model is the Bubble Tea model for the whole app.
type Model struct {
	cfg    Config
	step   step
	width  int
	height int

	dirs   [3]string
	picker picker
	// autoFolders means only the Original folder is chosen; New and Output
	// are made beside it (AutoFolders). ctrl+t on the first picker toggles it.
	autoFolders bool
	// folderErr is why the Encoded or Merged folder could not be made.
	folderErr string
	opts      engine.Options

	plan    *engine.Plan
	planErr error
	table   table.Model
	confirm bool
	// showWarnings swaps the preview table for the list of skipped items.
	showWarnings bool

	dryRun   bool
	cancel   context.CancelFunc
	events   chan tea.Msg
	last     engine.Event
	bar      progress.Model
	fileBar  progress.Model
	result   doneMsg
	summary  engine.Summary
	report   viewport.Model
	quitting bool

	enc   encodeState
	queue queueState

	// The settings page: the row chosen, and the screen to go back to.
	settingsRow  int
	settingsFrom step
}

// New builds the model. If all three folders are known it still starts at
// the first picker, pre-filled, so the user can confirm them.
func New(cfg Config) Model {
	saved, _ := cfg.Store.Load()
	pick := func(v, s string) string {
		if v != "" {
			return v
		}
		return s
	}
	m := Model{cfg: cfg, opts: cfg.Options}
	m.dirs = [3]string{pick(cfg.Original, saved.Original), pick(cfg.New, saved.New), pick(cfg.Output, saved.Output)}
	if !cfg.ThresholdSet {
		m.opts.ThresholdPercent = engine.DefaultThresholdPercent
		if saved.ThresholdPercent > 0 {
			m.opts.ThresholdPercent = saved.ThresholdPercent
		}
	}
	if saved.IncludeMissing {
		m.opts.IncludeMissing = true
	}
	// Folders given explicitly (the CLI's ORIGINAL NEW OUTPUT) mean three
	// folders, whatever was remembered.
	m.autoFolders = saved.AutoFolders && cfg.New == "" && cfg.Output == ""
	m.width, m.height = 100, 30
	m.bar = progress.New(progress.WithDefaultBlend(), progress.WithWidth(50))
	m.fileBar = progress.New(progress.WithDefaultBlend(), progress.WithWidth(50))
	m.report = viewport.New()
	// Wrap report lines (wide tables, long paths) rather than cut them off
	// at the window's edge, where the estimated time column sat.
	m.report.SoftWrap = true
	m.table = table.New(table.WithFocused(true))
	m.initEncode(saved)
	m.gotoPicker(stepOriginal)
	return m
}

func (m *Model) gotoPicker(s step) {
	m.step = s
	m.picker = newPicker(m.dirs[s], s != stepOutput)
}

// lastPicker is the folder picker before the preview: Output, or Original
// when the other two are made from it.
func (m Model) lastPicker() step {
	if m.autoFolders {
		return stepOriginal
	}
	return stepOutput
}

// makeAutoFolders sets New and Output from the Original folder and creates
// both. Neither may already exist as a file.
func (m *Model) makeAutoFolders() error {
	m.folderErr = ""
	enc, merged := AutoFolders(m.dirs[0])
	for _, d := range []string{enc, merged} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return fmt.Errorf("could not create %s: %w", d, err)
		}
	}
	m.dirs[1], m.dirs[2] = enc, merged
	return nil
}

func (m *Model) save() {
	s := settings.Settings{
		Original: m.dirs[0], New: m.dirs[1], Output: m.dirs[2], AutoFolders: m.autoFolders,
		ThresholdPercent: m.opts.ThresholdPercent, IncludeMissing: m.opts.IncludeMissing,
	}
	s.SetEncode(m.enc.preset, m.enc.opts)
	_ = m.cfg.Store.Save(s)
}

func (m Model) now() time.Time {
	if m.cfg.Now != nil {
		return m.cfg.Now()
	}
	return time.Now()
}

// Init implements tea.Model.
func (m Model) Init() tea.Cmd { return nil }

func (m Model) buildPlan() tea.Cmd {
	dirs, opts := m.dirs, m.opts
	return func() tea.Msg {
		p, err := engine.BuildPlan(dirs[0], dirs[1], dirs[2], opts)
		return planMsg{p, err}
	}
}

func waitFor(ch chan tea.Msg) tea.Cmd {
	return func() tea.Msg { return <-ch }
}

func (m *Model) startRun(dryRun bool) tea.Cmd {
	ctx, cancel := context.WithCancel(context.Background())
	m.cancel, m.dryRun, m.step = cancel, dryRun, stepRunning
	m.last = engine.Event{}
	ch := make(chan tea.Msg, 64)
	m.events = ch
	plan, outDir, now := m.plan, m.dirs[2], m.now()
	version := m.cfg.Version
	go func() {
		var lastSent time.Time
		runLog, logErr := engine.OpenRunLog(plan, outDir, dryRun, now, version)
		if logErr != nil && !dryRun {
			// The log is also the crash journal: never move files without it.
			err := fmt.Errorf("could not create the run log, so nothing was moved: %w", logErr)
			html, csv, rerr := engine.WriteReports(plan, outDir, now)
			ch <- doneMsg{err: err, htmlPath: html, csvPath: csv, reportErr: rerr}
			return
		}
		err := engine.Run(ctx, plan, engine.RunOptions{DryRun: dryRun, Log: runLog, OnEvent: func(e engine.Event) {
			// Byte updates are throttled; start/finish events always go through.
			if e.Kind == engine.BytesCopied && time.Since(lastSent) < 100*time.Millisecond {
				return
			}
			lastSent = time.Now()
			ch <- eventMsg{e}
		}})
		_ = engine.CloseRunLog(runLog, plan, err)
		html, csv, rerr := engine.WriteReports(plan, outDir, now)
		ch <- doneMsg{err: err, htmlPath: html, csvPath: csv, logPath: runLog.Path(), reportErr: rerr}
	}()
	return waitFor(ch)
}

// Update implements tea.Model.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.width, m.height = msg.Width, msg.Height
		m.resize()
		return m, nil
	case planMsg:
		m.plan, m.planErr = msg.plan, msg.err
		if msg.plan == nil || len(msg.plan.Warnings) == 0 {
			m.showWarnings = false
		}
		if msg.err == nil {
			m.fillTable()
		}
		return m, nil
	case eventMsg:
		m.last = msg.ev
		return m, waitFor(m.events)
	case doneMsg:
		m.result, m.step, m.cancel = msg, stepDone, nil
		m.summary = engine.Summarize(m.plan)
		m.report.SetContent(m.reportText())
		m.resize()
		return m, nil
	case tea.KeyPressMsg:
		return m.handleKey(msg)
	}
	if next, cmd, ok := m.updateQueue(msg); ok {
		return next, cmd
	}
	if next, cmd, ok := m.updateEncode(msg); ok {
		return next, cmd
	}
	return m.forward(msg)
}

func (m Model) forward(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	switch m.step {
	case stepOriginal, stepNew, stepOutput:
		m.picker, cmd, _ = m.picker.update(msg)
	case stepPreview:
		m.table, cmd = m.table.Update(msg)
	case stepDone, stepEncodeDone:
		m.report, cmd = m.report.Update(msg)
	}
	return m, cmd
}

func (m Model) handleKey(k tea.KeyPressMsg) (tea.Model, tea.Cmd) {
	key := k.String()
	if key == "ctrl+c" {
		if m.step == stepRunning {
			if m.cancel != nil {
				m.cancel()
			}
			return m, nil
		}
		if m.step == stepEncoding {
			m.stopKeyPressed(key)
			return m, nil
		}
		m.quitting = true
		return m, tea.Quit
	}
	if m.step == stepSettings {
		return m.handleSettingsKey(key)
	}
	if m.step == stepQueue {
		return m.handleQueueKey(key)
	}
	if m.step >= stepEncodeSetup {
		if m.step == stepEncodeDone && key != "enter" && key != "esc" && key != "q" && key != "d" && (key != "u" || m.cfg.Queue == nil) {
			return m.forward(k)
		}
		return m.handleEncodeKey(key)
	}
	switch m.step {
	case stepOriginal, stepNew, stepOutput:
		if key == "ctrl+t" && m.step == stepOriginal {
			m.autoFolders, m.folderErr = !m.autoFolders, ""
			m.save()
			return m, nil
		}
		if key == "esc" {
			if m.step > stepOriginal {
				m.dirs[m.step] = m.picker.value()
				m.gotoPicker(m.step - 1)
			}
			return m, nil
		}
		var cmd tea.Cmd
		var ok bool
		m.picker, cmd, ok = m.picker.update(k)
		if !ok {
			return m, cmd
		}
		m.dirs[m.step] = m.picker.value()
		if m.autoFolders {
			if err := m.makeAutoFolders(); err != nil {
				m.folderErr = err.Error()
				return m, nil
			}
			m.save()
			m.step, m.plan, m.planErr, m.confirm = stepPreview, nil, nil, false
			return m, m.buildPlan()
		}
		m.save()
		if m.step < stepOutput {
			m.gotoPicker(m.step + 1)
			return m, nil
		}
		m.step, m.plan, m.planErr, m.confirm = stepPreview, nil, nil, false
		return m, m.buildPlan()

	case stepPreview:
		if m.confirm {
			m.confirm = false
			if key == "y" || key == "Y" {
				return m, m.startRun(false)
			}
			return m, nil
		}
		switch key {
		case "q":
			m.quitting = true
			return m, tea.Quit
		case "esc":
			m.gotoPicker(m.lastPicker())
			return m, nil
		}
		if m.plan == nil {
			return m, nil
		}
		switch key {
		case "d":
			return m, m.startRun(true)
		case "r":
			m.confirm = true
			return m, nil
		case "s":
			m.openSettings(stepPreview)
			return m, nil
		case "w":
			m.showWarnings = !m.showWarnings && len(m.plan.Warnings) > 0
			return m, nil
		case "e":
			m.step, m.enc.plan, m.enc.planErr, m.enc.confirm = stepEncodeSetup, nil, nil, false
			m.resetPicks()
			m.enc.ff = ffmpegState{}
			m.queue.err, m.queue.note = nil, ""
			m.serveDashboard()
			return m, tea.Batch(m.buildEncodePlan(), m.checkTools())
		}
		return m.forward(k)

	case stepRunning:
		if key == "esc" && m.cancel != nil {
			m.cancel()
		}
		return m, nil

	case stepDone:
		switch key {
		case "q":
			m.quitting = true
			return m, tea.Quit
		case "enter", "esc":
			m.step, m.plan, m.confirm = stepPreview, nil, false
			return m, m.buildPlan()
		}
		return m.forward(k)
	}
	return m, nil
}

func (m *Model) resize() {
	w := max(40, m.width)
	m.picker.maxRows = max(3, m.height-12)
	m.bar.SetWidth(min(80, w-4))
	m.fileBar.SetWidth(min(80, w-4))
	m.table.SetHeight(max(3, m.height-12))
	if m.plan != nil {
		m.fillTable()
	} else {
		m.layoutColumns()
	}
	m.report.SetWidth(w)
	m.report.SetHeight(max(3, m.height-14))
}

// tiny drops the Compression column, for windows under 75 columns.
func (m *Model) tiny() bool { return m.width < 75 }

func (m *Model) layoutColumns() {
	w := max(60, m.width)
	sizeW, compW, keepW := 10, 11, 17
	// The facts first, in fixed columns, and the file name last, where a
	// long path has room. No column for the kept copy's size or the saving:
	// Keep says which copy stays, so those only repeated Original or AV1,
	// and Compression or 0.
	cols := []table.Column{
		{Title: "Keep", Width: keepW},
		{Title: "Original", Width: sizeW},
		{Title: "AV1", Width: sizeW},
	}
	if !m.tiny() {
		cols = append(cols, table.Column{Title: "Compression", Width: compW})
	}
	used := 0
	for _, c := range cols {
		used += c.Width + 2 // cell padding
	}
	cols = append(cols, table.Column{Title: "File", Width: max(12, w-used-2)})
	// Rows must match the columns, so clear them before changing the layout.
	m.table.SetRows(nil)
	m.table.SetColumns(cols)
	m.table.SetWidth(w)
}

func keepLabel(d *engine.Decision) string {
	switch d.Status {
	case engine.KeepNew:
		return "AV1"
	case engine.KeepOriginal:
		return "original"
	case engine.MissingNew:
		if d.Winner != nil {
			return "original (no AV1)"
		}
		return "missing AV1"
	case engine.MissingOriginal:
		return "missing original"
	case engine.AlreadyDone:
		return "already in Output"
	}
	return "error"
}

func sizeCell(e *engine.FileEntry) string {
	if e == nil {
		return "–"
	}
	return engine.HumanSize(e.Size)
}

func (m *Model) fillTable() {
	m.layoutColumns()
	rows := make([]table.Row, 0, len(m.plan.Decisions))
	for _, d := range m.plan.Decisions {
		comp := "–"
		if c, ok := d.CompressionPercent(); ok {
			comp = fmt.Sprintf("%.1f%%", c)
		}
		row := table.Row{keepLabel(d), sizeCell(d.Original), sizeCell(d.New)}
		if !m.tiny() {
			row = append(row, comp)
		}
		rows = append(rows, append(row, d.Name()))
	}
	cursor := m.table.Cursor()
	m.table.SetRows(rows)
	m.table.SetCursor(min(cursor, max(0, len(rows)-1)))
}

func help(pairs ...string) string {
	var parts []string
	for i := 0; i+1 < len(pairs); i += 2 {
		parts = append(parts, keyStyle.Render(pairs[i])+" "+dimStyle.Render(pairs[i+1]))
	}
	return strings.Join(parts, dimStyle.Render(" · "))
}

func (m Model) foldersLine() string {
	return dimStyle.Render("Original: ") + m.dirs[0] + "\n" +
		dimStyle.Render("New:      ") + m.dirs[1] + "\n" +
		dimStyle.Render("Output:   ") + m.dirs[2]
}

// summaryLine lists the totals, wrapped between items to fit width
// (0 means no limit).
func summaryLine(s engine.Summary, width int) string {
	parts := []string{
		fmt.Sprintf("Pairs: %d", s.Pairs),
		fmt.Sprintf("AV1 compression: %.1f%%", s.CompressionPercent()),
		"AV1 kept: " + okStyle.Render(itoa(s.KeptNew)),
		fmt.Sprintf("original kept: %d", s.KeptOriginal),
		fmt.Sprintf("missing AV1: %d", s.MissingNew),
		fmt.Sprintf("missing original: %d", s.MissingOriginal),
		"errors: " + errCount(s.Errors+s.Failed+s.Cancelled),
		"skipped: " + warnCount(s.Warnings),
		fmt.Sprintf("saves %s of %s (%.1f%%)", engine.HumanSize(s.SavedBytes()), engine.HumanSize(s.OriginalBytes), s.SavedPercent()),
	}
	return joinWrapped(parts, " · ", width)
}

// joinWrapped joins parts with sep, starting a new line before a part that
// would run past width.
func joinWrapped(parts []string, sep string, width int) string {
	var b strings.Builder
	line := 0
	for i, p := range parts {
		w := lipgloss.Width(p)
		switch {
		case i == 0:
		case width > 0 && line+lipgloss.Width(sep)+w > width:
			b.WriteString("\n")
			line = 0
		default:
			b.WriteString(sep)
			line += lipgloss.Width(sep)
		}
		b.WriteString(p)
		line += w
	}
	return b.String()
}

func warnCount(n int) string {
	if n > 0 {
		return warnStyle.Render(itoa(n))
	}
	return "0"
}

func errCount(n int) string {
	label := itoa(n)
	if n > 0 {
		return errStyle.Render(label)
	}
	return label
}

// View implements tea.Model.
func (m Model) View() tea.View {
	v := tea.NewView(fitHeight(fitWidth(m.render(), m.width), m.width, m.height))
	v.AltScreen = true
	v.WindowTitle = m.appName()
	return v
}

// appName is "filecompare" and the release, e.g. "filecompare v0.4.6"
// ("filecompare dev" for a build that isn't a release).
func (m Model) appName() string {
	v := strings.TrimSpace(m.cfg.Version)
	switch {
	case v == "":
		return "filecompare"
	case v[0] >= '0' && v[0] <= '9':
		v = "v" + v
	}
	return "filecompare " + v
}

// fitWidth wraps every line wider than the terminal, at spaces where it
// can, keeping colours. The terminal doesn't wrap the app's screen itself:
// without this, the end of a long line (a path, the key help) is cut off.
func fitWidth(s string, width int) string {
	if width <= 0 {
		return s
	}
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		if lipgloss.Width(l) > width {
			lines[i] = lipgloss.Wrap(l, width, "")
		}
	}
	return strings.Join(lines, "\n")
}

// fitHeight keeps a screen taller than the terminal from pushing its
// bottom lines (the question being asked, the key help, progress bars) off
// screen: it keeps the first two lines (the app's title) and the last ones,
// and drops lines from the middle, marking the cut. The mark is cut to
// width so it takes one row however narrow the window is.
func fitHeight(s string, width, height int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if height < 4 || len(lines) <= height {
		return s
	}
	const top = 2
	keep := height - top - 1
	out := append([]string{}, lines[:top]...)
	mark := fmt.Sprintf("  … %d lines hidden (make the window taller to see them)", len(lines)-top-keep)
	if width > 0 {
		mark = ansi.Truncate(mark, width, "…")
	}
	out = append(out, dimStyle.Render(mark))
	out = append(out, lines[len(lines)-keep:]...)
	return strings.Join(out, "\n")
}

// reportView shows the report in the rows left between above and below,
// so the screen's heading stays in view however long the (wrapped) paths
// above the report are.
func (m Model) reportView(above, below string) string {
	if m.height > 0 {
		rows := m.height - linesTall(above, m.width) - linesTall(below, m.width) - 1
		m.report.SetHeight(max(3, min(rows, m.report.Height())))
	}
	return m.report.View()
}

// linesTall is how many terminal rows s takes once wrapped to width.
func linesTall(s string, width int) int {
	s = strings.TrimRight(s, "\n")
	if s == "" {
		return 0
	}
	return strings.Count(fitWidth(s, width), "\n") + 1
}

func (m Model) render() string {
	if m.quitting {
		return ""
	}
	var b strings.Builder
	b.WriteString(titleStyle.Render(m.appName()) + dimStyle.Render("  keep the smaller of each original / AV1 pair") + "\n\n")
	switch m.step {
	case stepOriginal, stepNew, stepOutput:
		if m.autoFolders {
			b.WriteString(titleStyle.Render(autoFolderTitle) + "\n")
			enc, merged := AutoFolders(m.picker.value())
			if m.picker.value() == "" {
				enc, merged = "–", "–"
			}
			b.WriteString(dimStyle.Render("  Encoded (New):     ") + enc + "\n")
			b.WriteString(dimStyle.Render("  Merged (Output):   ") + merged + "\n")
		} else {
			b.WriteString(titleStyle.Render(stepTitles[m.step]) + "\n")
		}
		for s := stepOriginal; s < m.step; s++ {
			b.WriteString(dimStyle.Render("  ✓ "+[]string{"Original", "New", "Output"}[s]+": ") + m.dirs[s] + "\n")
		}
		b.WriteString("\n" + m.picker.view() + "\n")
		if m.folderErr != "" {
			b.WriteString(errStyle.Render("  "+m.folderErr) + "\n\n")
		}
		back := "esc"
		if m.step == stepOriginal {
			back = ""
		}
		pairs := []string{"enter", "choose", "tab", "complete", "↑↓", "select", "→", "open", "←", "up a folder"}
		if back != "" {
			pairs = append(pairs, "esc", "back")
		}
		if m.step == stepOriginal {
			if m.autoFolders {
				pairs = append(pairs, "ctrl+t", "choose all 3 folders")
			} else {
				pairs = append(pairs, "ctrl+t", "make Encoded and Merged from Original")
			}
		}
		pairs = append(pairs, "ctrl+c", "quit")
		b.WriteString(help(pairs...))

	case stepPreview:
		b.WriteString(m.foldersLine() + "\n")
		cm := "off"
		if m.opts.IncludeMissing {
			cm = "on"
		}
		b.WriteString(dimStyle.Render(fmt.Sprintf("Rule: keep the original if it is within %g%% of the AV1 size · include originals with no AV1: %s", m.opts.ThresholdPercent, cm)) + "\n\n")
		switch {
		case m.planErr != nil:
			b.WriteString(errStyle.Render("Error: "+m.planErr.Error()) + "\n\n")
			b.WriteString(help("esc", "change folders", "q", "quit"))
			return b.String()
		case m.plan == nil:
			b.WriteString("Scanning folders…\n")
			return b.String()
		}
		s := engine.Summarize(m.plan)
		sum := summaryLine(s, m.width)
		b.WriteString(sum + "\n")
		if n := len(m.plan.Warnings); n > 0 {
			b.WriteString(warnStyle.Render(fmt.Sprintf("⚠ %d item(s) were skipped while scanning and will not be compared. Press w to %s them.",
				n, map[bool]string{false: "see", true: "hide"}[m.showWarnings])) + "\n")
		}
		if m.showWarnings {
			b.WriteString(m.warningsView(max(3, m.height-12)) + "\n")
		} else {
			// The summary may wrap; give the table what is left.
			t := m.table
			t.SetHeight(max(3, m.height-12-strings.Count(sum, "\n")))
			b.WriteString(t.View() + "\n")
		}
		if m.confirm {
			b.WriteString(warnStyle.Render(fmt.Sprintf("Move %d files (%s) into %s? The other copy of each stays where it is. Nothing is overwritten. y/n",
				s.Planned, engine.HumanSize(plannedBytes(m.plan)), m.dirs[2])))
		} else {
			pairs := []string{"↑↓", "scroll", "d", "dry run", "r", "run", "e", "encode missing AV1", "s", "settings"}
			if len(m.plan.Warnings) > 0 {
				pairs = append(pairs, "w", "skipped items")
			}
			b.WriteString(help(append(pairs, "esc", "folders", "q", "quit")...))
		}

	case stepRunning:
		verb := "Moving"
		if m.dryRun {
			verb = "Dry run"
		}
		e := m.last
		b.WriteString(m.foldersLine() + "\n\n")
		name := ""
		if e.Decision != nil {
			name = e.Decision.Name()
		}
		fmt.Fprintf(&b, "%s %d/%d  %s\n\n", verb, e.Index, e.Total, name)
		b.WriteString("Overall " + dimStyle.Render(fmt.Sprintf("%s / %s", engine.HumanSize(e.RunDone), engine.HumanSize(e.RunTotal))) + "\n")
		b.WriteString(m.bar.ViewAs(ratio(e.RunDone, e.RunTotal)) + "\n\n")
		if !m.dryRun {
			b.WriteString("This file " + dimStyle.Render(fmt.Sprintf("%s / %s", engine.HumanSize(e.FileDone), engine.HumanSize(e.FileTotal))) + "\n")
			b.WriteString(m.fileBar.ViewAs(ratio(e.FileDone, e.FileTotal)) + "\n\n")
		}
		b.WriteString(help("esc", "cancel (a file being copied across drives stays in its folder; nothing else is touched)"))

	case stepDone:
		r := m.result
		heading := okStyle.Render("Done.")
		switch {
		case errors.Is(r.err, context.Canceled):
			heading = warnStyle.Render("Cancelled.")
		case r.err != nil:
			heading = errStyle.Render("Stopped: " + r.err.Error())
		case m.dryRun:
			heading = okStyle.Render("Dry run finished. Nothing was moved.")
		}
		b.WriteString(heading + "\n\n")
		s := m.summary
		verb := "Moved"
		n := s.Moved + s.Copied
		if m.dryRun {
			verb, n = "Would move", s.Planned
		}
		fmt.Fprintf(&b, "%s %d files · skipped %d already in Output\n", verb, n, s.SkippedExists)
		b.WriteString(summaryLine(s, m.width) + "\n")
		if r.reportErr != nil {
			b.WriteString(errStyle.Render("Could not write report: "+r.reportErr.Error()) + "\n")
		} else {
			b.WriteString(dimStyle.Render("Report: ") + r.htmlPath + "\n" + dimStyle.Render("        ") + r.csvPath + "\n")
		}
		if r.logPath != "" {
			b.WriteString(dimStyle.Render("Log:    ") + r.logPath + "\n")
		}
		footer := help("↑↓", "scroll", "enter", "back to preview", "q", "quit")
		b.WriteString("\n" + m.reportView(b.String()+"\n", footer) + "\n")
		b.WriteString(footer)
	case stepEncodeSetup, stepEncoding, stepEncodeDone:
		m.renderEncode(&b)
	case stepSettings:
		m.renderSettings(&b)
	case stepQueue:
		m.renderQueue(&b)
	}
	return b.String()
}

func ratio(a, b int64) float64 {
	if b <= 0 {
		return 1
	}
	return float64(a) / float64(b)
}

func plannedBytes(p *engine.Plan) int64 {
	var n int64
	for _, d := range p.Decisions {
		if d.Outcome == engine.Planned {
			n += d.Winner.Size
		}
	}
	return n
}

func (m Model) warningsView(rows int) string {
	var lines []string
	for _, w := range m.plan.Warnings {
		lines = append(lines, warnStyle.Render(w.Folder+": ")+w.Rel+dimStyle.Render("  "+w.Message))
	}
	if len(lines) > rows {
		extra := len(lines) - rows + 1
		lines = append(lines[:rows-1], dimStyle.Render(fmt.Sprintf("… %d more (all are listed in the report)", extra)))
	}
	return strings.Join(lines, "\n")
}

// reportText lists what needs attention after a run.
func (m Model) reportText() string {
	var b strings.Builder
	section := func(title string, match func(*engine.Decision) bool) {
		var rows []string
		for _, d := range m.plan.Decisions {
			if match(d) {
				rows = append(rows, "  "+d.Name()+dimStyle.Render("  "+d.Note))
			}
		}
		if len(rows) == 0 {
			return
		}
		b.WriteString(titleStyle.Render(fmt.Sprintf("%s (%d)", title, len(rows))) + "\n")
		b.WriteString(strings.Join(rows, "\n") + "\n\n")
	}
	if len(m.plan.Warnings) > 0 {
		b.WriteString(titleStyle.Render(fmt.Sprintf("Skipped while scanning, not compared (%d)", len(m.plan.Warnings))) + "\n")
		for _, w := range m.plan.Warnings {
			b.WriteString("  " + w.Folder + ": " + w.Rel + dimStyle.Render("  "+w.Message) + "\n")
		}
		b.WriteString("\n")
	}
	section("Errors", func(d *engine.Decision) bool {
		return d.Status == engine.Error || d.Outcome == engine.Failed || d.Outcome == engine.Cancelled
	})
	section("Missing AV1 file", func(d *engine.Decision) bool { return d.Status == engine.MissingNew })
	section("Missing original", func(d *engine.Decision) bool { return d.Status == engine.MissingOriginal })
	section("Already in Output from an earlier run", func(d *engine.Decision) bool { return d.Status == engine.AlreadyDone })
	section("Originals kept", func(d *engine.Decision) bool { return d.Status == engine.KeepOriginal })
	section("Already in Output (not overwritten)", func(d *engine.Decision) bool { return d.Outcome == engine.SkippedExists })
	if b.Len() == 0 {
		return okStyle.Render("Every original had an AV1 file, and every AV1 file was kept.")
	}
	return b.String()
}

// Run starts the terminal UI and blocks until the user quits.
func Run(cfg Config, opts ...tea.ProgramOption) error {
	_, err := tea.NewProgram(New(cfg), opts...).Run()
	return err
}

// Dirs returns the chosen folders (for tests and callers).
func (m Model) Dirs() (original, newDir, output string) { return m.dirs[0], m.dirs[1], m.dirs[2] }

// Plan returns the current plan, if any.
func (m Model) Plan() *engine.Plan { return m.plan }
