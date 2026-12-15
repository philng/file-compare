package tui

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"

	"github.com/philng/file-compare/engine"
	"github.com/philng/file-compare/internal/fftools"
)

// The compare-presets screens: Original's videos are sorted into the batch
// groups encode uses, a typical file of each group is picked (adjustable),
// and the chosen presets are tried on samples of the picks, with an estimate for
// the whole folder. Clips to watch go into New/filecompare-clips.

// presetsMsg carries every message of the compare-presets screens.
type presetsMsg struct {
	probed, total int // grouping progress
	grouped       bool
	groups        []*engine.PresetGroup
	warnings      []engine.Warning
	started       string // a file whose test began
	result        *engine.PresetResult
	progress      *engine.PresetProgress
	done          bool
	err           error
}

type presetsState struct {
	groups        []*engine.PresetGroup
	warnings      []engine.Warning
	groupErr      error
	probed, total int
	cursor        int
	confirm       bool
	// presets are the presets to compare, chosen with 1, 2, 3.
	presets     []engine.EncodePreset
	cancel      context.CancelFunc
	events      chan tea.Msg
	current     string
	tested, all int
	results     []engine.PresetResult
	runErr      error
	// The current file: the CRFs tried, what is running and how much of
	// the file is done (0 to 1).
	started  time.Time
	tried    []engine.PresetProgress
	stage    engine.PresetProgress
	fileDone float64
}

func (m Model) clipsDir() string { return filepath.Join(m.dirs[1], engine.ClipsFolder) }

// startGrouping probes Original in the background.
func (m *Model) startGrouping() tea.Cmd {
	ctx, cancel := context.WithCancel(context.Background())
	m.pre = presetsState{cancel: cancel, presets: slices.Clone(engine.DefaultComparePresets)}
	m.step = stepPresetsSetup
	ch := make(chan tea.Msg, 64)
	m.pre.events = ch
	original, opts := m.dirs[0], m.enc.opts
	go func() {
		groups, warnings, err := engine.GroupOriginals(ctx, original, opts, func(done, total int) {
			select {
			case ch <- presetsMsg{probed: done, total: total}:
			default: // drop progress if the screen is behind
			}
		})
		ch <- presetsMsg{grouped: true, groups: groups, warnings: warnings, err: err}
	}()
	return waitFor(ch)
}

func (m *Model) startPresets() tea.Cmd {
	ctx, cancel := context.WithCancel(context.Background())
	files := engine.PickedFiles(m.pre.groups)
	m.pre.cancel, m.pre.results, m.pre.runErr, m.pre.current = cancel, nil, nil, ""
	m.pre.tested, m.pre.all = 0, len(files)
	m.pre.started = m.now()
	m.step = stepPresetsRunning
	ch := make(chan tea.Msg, 64)
	m.pre.events = ch
	po := engine.PresetCompareOptions{FFmpeg: m.enc.opts.FFmpeg, FFprobe: m.enc.opts.FFprobe, ClipsDir: m.clipsDir(), OriginalRoot: m.dirs[0],
		Presets: m.pre.presets}
	go func() {
		var err error
		var lastSent time.Time
		po.OnProgress = func(p engine.PresetProgress) {
			if p.Tried {
				ch <- presetsMsg{progress: &p}
				return
			}
			if time.Since(lastSent) < 200*time.Millisecond {
				return
			}
			select {
			case ch <- presetsMsg{progress: &p}:
				lastSent = time.Now()
			default: // drop progress if the screen is behind
			}
		}
		for _, f := range files {
			if ctx.Err() != nil {
				err = ctx.Err()
				break
			}
			ch <- presetsMsg{started: f}
			po.OnResult = func(r engine.PresetResult) { ch <- presetsMsg{result: &r} }
			if _, err = engine.ComparePresets(ctx, []string{f}, po); err != nil {
				break
			}
		}
		ch <- presetsMsg{done: true, err: err}
	}()
	return waitFor(ch)
}

func (m Model) updatePresets(msg presetsMsg) (Model, tea.Cmd) {
	switch {
	case msg.grouped:
		m.pre.groups, m.pre.warnings, m.pre.groupErr, m.pre.cancel = msg.groups, msg.warnings, msg.err, nil
		return m, nil
	case msg.total > 0 && m.step == stepPresetsSetup:
		m.pre.probed, m.pre.total = msg.probed, msg.total
	case msg.started != "":
		m.pre.current = msg.started
		m.pre.tested++
		m.pre.tried, m.pre.stage, m.pre.fileDone = nil, engine.PresetProgress{}, 0
	case msg.progress != nil:
		p := *msg.progress
		if p.Tried {
			m.pre.tried = append(m.pre.tried, p)
			m.pre.stage = engine.PresetProgress{}
		} else {
			m.pre.stage = p
		}
		m.pre.fileDone = max(m.pre.fileDone, p.Done)
	case msg.result != nil:
		m.pre.results = append(m.pre.results, *msg.result)
	case msg.done:
		m.pre.runErr, m.pre.cancel, m.step = msg.err, nil, stepPresetsDone
		m.report.SetContent(m.presetsReportText())
		m.resize()
		return m, nil
	}
	return m, waitFor(m.pre.events)
}

func (m Model) handlePresetsKey(key string) (tea.Model, tea.Cmd) {
	switch m.step {
	case stepPresetsSetup:
		if m.pre.confirm {
			m.pre.confirm = false
			if key == "y" || key == "Y" {
				return m, m.startPresets()
			}
			return m, nil
		}
		switch key {
		case "q":
			if m.pre.cancel != nil {
				m.pre.cancel()
			}
			m.quitting = true
			return m, tea.Quit
		case "esc":
			if m.pre.cancel != nil {
				m.pre.cancel()
			}
			m.step = stepEncodeSetup
			return m, nil
		}
		if p, ok := presetKey(key); ok {
			m.pre.presets = togglePreset(m.pre.presets, p)
			return m, nil
		}
		gs := m.pre.groups
		if len(gs) == 0 {
			return m, nil
		}
		g := gs[m.pre.cursor]
		switch key {
		case "up", "k":
			m.pre.cursor = max(0, m.pre.cursor-1)
		case "down", "j":
			m.pre.cursor = min(len(gs)-1, m.pre.cursor+1)
		case "space", " ":
			if len(g.Picks) > 0 {
				g.Picks = nil
			} else {
				g.PickTypical(1)
			}
		case "right", "l", "left", "h":
			// Try another file of the group.
			if len(g.Picks) == 0 {
				g.PickTypical(1)
			}
			step := 1
			if key == "left" || key == "h" {
				step = len(g.Files) - 1
			}
			g.Picks = []int{(g.Picks[0] + step) % len(g.Files)}
		case "enter", "r":
			if len(engine.PickedFiles(gs)) > 0 && len(m.pre.presets) > 0 {
				m.pre.confirm = true
			}
		}
		return m, nil

	case stepPresetsRunning:
		if key == "esc" && m.pre.cancel != nil {
			m.pre.cancel()
		}
		return m, nil

	case stepPresetsDone:
		switch key {
		case "q":
			m.quitting = true
			return m, tea.Quit
		case "1", "2", "3":
			m.enc.preset, _ = presetKey(key)
			m.applyPreset()
			m.save()
			m.step = stepEncodeSetup
			return m, m.buildEncodePlan()
		case "enter", "esc":
			m.step = stepEncodeSetup
			return m, nil
		}
	}
	return m, nil
}

func (m Model) presetsReportText() string {
	var b strings.Builder
	if len(m.pre.results) > 0 {
		// The whole folder first: the answer to "how long will it take".
		engine.WriteFolderEstimate(&b, m.dirs[0], engine.EstimateFolder(m.pre.groups, m.pre.results))
		b.WriteString("\nTested files:\n")
		engine.WritePresetTable(&b, m.pre.results, m.dirs[0])
		fmt.Fprintf(&b, "\nClips to watch (darkest and busiest 10 s of each file, original and each preset):\n%s\n", m.clipsDir())
	}
	return b.String()
}

func (m Model) renderPresets(b *strings.Builder) {
	switch m.step {
	case stepPresetsSetup:
		b.WriteString(titleStyle.Render("Compare presets") + dimStyle.Render("  tries the presets on samples of a typical file from each batch group") + "\n")
		b.WriteString(m.foldersLine() + "\n\n")
		switch {
		case m.pre.groupErr != nil:
			b.WriteString(errStyle.Render("Error: "+m.pre.groupErr.Error()) + "\n\n")
			b.WriteString(help("esc", "back", "q", "quit"))
			return
		case m.pre.groups == nil:
			fmt.Fprintf(b, "Reading the videos in Original to group them… %d/%d\n\n", m.pre.probed, m.pre.total)
			b.WriteString(help("esc", "back"))
			return
		case len(m.pre.groups) == 0:
			b.WriteString("No videos to encode in Original.\n\n")
			b.WriteString(help("esc", "back", "q", "quit"))
			return
		}
		picked := len(engine.PickedFiles(m.pre.groups))
		fmt.Fprintf(b, "%d batch groups · testing %s files\n", len(m.pre.groups), okStyle.Render(itoa(picked)))
		b.WriteString("Presets:")
		for i, p := range engine.EncodePresets {
			mark := "[ ]"
			if slices.Contains(m.pre.presets, p) {
				mark = "[x]"
			}
			fmt.Fprintf(b, "  %s %s %s", keyStyle.Render(itoa(i+1)), mark, settingStyle.Render(string(p)))
		}
		b.WriteString("\n\n")
		rows := max(3, m.height-14)
		first := max(0, min(m.pre.cursor-rows/2, len(m.pre.groups)-rows))
		// Two columns: the group (files, size, what they have in common),
		// then the file tested from it.
		var infos []string
		keyW := 0
		for _, g := range m.pre.groups {
			keyW = max(keyW, lipgloss.Width(g.Key))
		}
		for _, g := range m.pre.groups {
			infos = append(infos, fmt.Sprintf("%9s %10s  %-*s", plural(len(g.Files), "file"), engine.HumanSize(g.Bytes()), keyW, g.Key))
		}
		for i := first; i < min(len(m.pre.groups), first+rows); i++ {
			g := m.pre.groups[i]
			mark, pick := "[ ]", dimStyle.Render("not tested")
			if len(g.Picks) > 0 {
				mark, pick = "[x]", g.Files[g.Picks[0]].Rel
			}
			cur := "  "
			if i == m.pre.cursor {
				cur = keyStyle.Render("> ")
			}
			fmt.Fprintf(b, "%s%s %s  %s\n", cur, mark, infoStyle.Render(infos[i]), pick)
		}
		if n := len(m.pre.warnings); n > 0 {
			b.WriteString(warnStyle.Render(fmt.Sprintf("⚠ %d file(s) could not be read and are left out", n)) + "\n")
		}
		b.WriteString("\n")
		if m.pre.confirm {
			b.WriteString(warnStyle.Render(fmt.Sprintf("Test %s on %d files? It takes a few minutes per file and preset. Clips go to %s. y/n", plural(len(m.pre.presets), "preset"), picked, m.clipsDir())))
			return
		}
		b.WriteString(help("↑↓", "group", "space", "test on/off", "←→", "other file", "1-"+itoa(len(engine.EncodePresets)), "presets", "enter", "start", "esc", "back", "q", "quit"))

	case stepPresetsRunning:
		b.WriteString(titleStyle.Render("Comparing presets") + "\n\n")
		if m.pre.current != "" {
			name := m.pre.current
			if rel, err := filepath.Rel(m.dirs[0], name); err == nil {
				name = filepath.ToSlash(rel)
			}
			fmt.Fprintf(b, "%d/%d  %s\n\n", m.pre.tested, m.pre.all, name)
		}
		for _, r := range m.pre.results {
			line := fmt.Sprintf("%s · %s: %s", filepath.Base(r.File), r.Preset, r.Summary())
			b.WriteString(okStyle.Render("✓ ") + dimStyle.Render(line) + "\n")
		}
		for _, t := range m.pre.tried {
			b.WriteString(dimStyle.Render(fmt.Sprintf("  %s: tried CRF %d: VMAF %.2f, about %.0f%% of original", t.Preset, t.CRF, t.VMAF, t.SizePercent)) + "\n")
		}
		if st := m.pre.stage; st.Stage != "" {
			what := st.Stage
			if st.Preset != "" {
				what = string(st.Preset) + " · " + what
			}
			fmt.Fprintf(b, "\n%s\n", what)
			b.WriteString(m.fileBar.ViewAs(st.Percent/100) + "\n")
		}
		done := float64(max(0, m.pre.tested-1))
		if m.pre.current != "" {
			done += m.pre.fileDone
		}
		frac := done / float64(max(1, m.pre.all))
		b.WriteString("\nOverall " + dimStyle.Render(fmt.Sprintf("%d files", m.pre.all)+etaText(m.now().Sub(m.pre.started), frac)) + "\n")
		b.WriteString(m.bar.ViewAs(frac) + "\n\n")
		b.WriteString(help("esc", "stop"))

	case stepPresetsDone:
		switch {
		case m.pre.runErr == context.Canceled:
			b.WriteString(warnStyle.Render("Stopped. Results so far:") + "\n\n")
		case m.pre.runErr != nil:
			b.WriteString(errStyle.Render("Error: "+m.pre.runErr.Error()) + "\n")
			if errors.Is(m.pre.runErr, engine.ErrTools) {
				b.WriteString(dimStyle.Render(fftools.FixHint()) + "\n")
			}
			b.WriteString("\n")
		default:
			b.WriteString(okStyle.Render("Presets compared.") + "\n\n")
		}
		b.WriteString(m.report.View() + "\n")
		b.WriteString(help("↑↓", "scroll", "1", "encode with small", "2", "strict", "enter", "back", "q", "quit"))
	}
}

// presetKey maps 1, 2, 3 to the presets in engine.EncodePresets.
func presetKey(key string) (engine.EncodePreset, bool) {
	if len(key) == 1 && key[0] >= '1' && int(key[0]-'1') < len(engine.EncodePresets) {
		return engine.EncodePresets[key[0]-'1'], true
	}
	return "", false
}

// togglePreset adds p to the list or takes it out, keeping the list in
// the order of engine.EncodePresets.
func togglePreset(list []engine.EncodePreset, p engine.EncodePreset) []engine.EncodePreset {
	on := !slices.Contains(list, p)
	var out []engine.EncodePreset
	for _, q := range engine.EncodePresets {
		if (q == p && on) || (q != p && slices.Contains(list, q)) {
			out = append(out, q)
		}
	}
	return out
}

// plural is "1 preset" or "2 presets".
func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}
