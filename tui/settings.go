package tui

import (
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/philng/file-compare/engine"
)

// The settings page (s on the comparison and encode screens) holds every
// setting, so the other screens keep only actions. Each change is saved
// at once, for the app and as the command line's defaults.

// settingRow is one line of the settings page.
type settingRow struct {
	section string // printed above the row when it starts a section
	label   string
	value   func(m Model) string
	hint    func(m Model) string
	// change moves the value one step (dir +1 or -1); enter and space
	// pass +1.
	change func(m *Model, dir int)
	// off, if set, says the row doesn't apply right now (and why).
	off func(m Model) string
}

func onOff(v bool) string {
	if v {
		return "on"
	}
	return "off"
}

func searchOff(m Model) string {
	if m.enc.opts.TargetVMAF == 0 {
		return "quality search is off"
	}
	return ""
}

// stepF moves v by d within lo..hi.
func stepF(v, d, lo, hi float64) float64 { return min(hi, max(lo, v+d)) }

var settingRows = []settingRow{
	{
		section: "Comparing",
		label:   "Threshold",
		value:   func(m Model) string { return fmt.Sprintf("%g%%", m.opts.ThresholdPercent) },
		hint: func(Model) string {
			return "keep the original if it's within this much of the AV1 file's size; also how encoding judges a file not worth it"
		},
		change: func(m *Model, d int) { m.opts.ThresholdPercent = max(0, m.opts.ThresholdPercent+float64(d)) },
	},
	{
		label: "Originals with no AV1",
		value: func(m Model) string {
			if m.opts.IncludeMissing {
				return "moved too"
			}
			return "left in place"
		},
		hint:   func(Model) string { return "moved too: Output becomes a complete library" },
		change: func(m *Model, _ int) { m.opts.IncludeMissing = !m.opts.IncludeMissing },
	},
	{
		section: "Encoding",
		label:   "Preset",
		value:   func(m Model) string { return string(m.enc.preset) },
		hint: func(m Model) string {
			return m.enc.preset.Describe() + ". Changing it resets the settings below to the preset's"
		},
		change: func(m *Model, _ int) {
			m.enc.preset = nextPreset(m.enc.preset)
			m.applyPreset(m.presetOptions())
		},
	},
	{
		label: "Quality search",
		value: func(m Model) string { return onOff(m.enc.opts.TargetVMAF > 0) },
		hint: func(Model) string {
			return "on: each file gets the smallest file that reaches the VMAF target; off: every file at one CRF"
		},
		change: func(m *Model, _ int) {
			if m.enc.opts.TargetVMAF > 0 {
				m.enc.opts.TargetVMAF = 0
			} else {
				m.enc.opts.TargetVMAF = m.presetOptions().TargetVMAF
			}
		},
	},
	{
		label: "VMAF target",
		value: func(m Model) string { return fmt.Sprint(m.enc.opts.TargetVMAF) },
		hint: func(Model) string {
			return "the mean VMAF every file must reach (93 is hard to tell from the original on a TV)"
		},
		change: func(m *Model, d int) {
			m.enc.opts.TargetVMAF = stepF(m.enc.opts.TargetVMAF, 0.5*float64(d), 80, 99.5)
		},
		off: searchOff,
	},
	{
		label: "Worst 5% floor",
		value: func(m Model) string {
			o := m.enc.opts
			return fmt.Sprintf("%g (target − %g)", o.TargetVMAF-o.LowVMAFMargin, o.LowVMAFMargin)
		},
		hint: func(Model) string {
			return "the worst 5% of frames must reach this, so a bad scene can't hide in the mean"
		},
		// Raising the floor narrows the margin.
		change: func(m *Model, d int) {
			m.enc.opts.LowVMAFMargin = stepF(m.enc.opts.LowVMAFMargin, -0.5*float64(d), 0, 30)
		},
		off: searchOff,
	},
	{
		label: "CRF cap",
		value: func(m Model) string { return fmt.Sprint(m.enc.opts.MaxCRF) },
		hint:  func(Model) string { return "the highest CRF (smallest file) the search may pick" },
		change: func(m *Model, d int) {
			o := &m.enc.opts
			o.MaxCRF = min(63, max(o.MinCRF, o.MaxCRF+d))
		},
		off: searchOff,
	},
	{
		label: "Fixed CRF",
		value: func(m Model) string { return fmt.Sprint(m.enc.opts.CRF) },
		hint:  func(Model) string { return "every file's CRF with the search off; lower is better quality and bigger" },
		change: func(m *Model, d int) {
			m.enc.opts.CRF = min(63, max(1, m.enc.opts.CRF+d))
		},
		off: func(m Model) string {
			if m.enc.opts.TargetVMAF > 0 {
				return "quality search is on"
			}
			return ""
		},
	},
	{
		label: "Time budget per GB",
		value: func(m Model) string {
			if m.enc.opts.EncodeRatioPerGB == 0 {
				return "off (the cap for every file)"
			}
			return fmt.Sprintf("%g× the running time per GB", m.enc.opts.EncodeRatioPerGB)
		},
		hint: func(Model) string {
			return "a file's encode-time budget grows with its size, from 2.5× its running time up to the cap"
		},
		change: func(m *Model, d int) {
			m.enc.opts.EncodeRatioPerGB = stepF(m.enc.opts.EncodeRatioPerGB, 0.5*float64(d), 0, 20)
		},
		off: searchOff,
	},
	{
		label: "Time budget cap",
		value: func(m Model) string {
			if m.enc.opts.MaxEncodeRatio == 0 {
				return "off (no budget)"
			}
			return fmt.Sprintf("%g× the running time", m.enc.opts.MaxEncodeRatio)
		},
		hint: func(Model) string {
			return "the most any file may take; a file over its budget is encoded at a faster speed"
		},
		change: func(m *Model, d int) {
			m.enc.opts.MaxEncodeRatio = stepF(m.enc.opts.MaxEncodeRatio, 0.5*float64(d), 0, 50)
		},
		off: searchOff,
	},
	{
		label: "Speed",
		value: func(m Model) string {
			if !m.enc.opts.FixedSpeed {
				if m.enc.opts.TargetVMAF == 0 {
					return fmt.Sprintf("%d", m.enc.opts.Preset)
				}
				return fmt.Sprintf("%d, faster (up to 8) if over the budget", m.enc.opts.Preset)
			}
			return fmt.Sprintf("%d for every file", m.enc.opts.Preset)
		},
		hint: func(Model) string {
			return "SVT-AV1 speed: lower is slower and smaller at the same quality"
		},
		// Auto sits below 0 and above 13, so it is one step from either end.
		change: func(m *Model, d int) {
			o := &m.enc.opts
			switch {
			case !o.FixedSpeed && d > 0:
				o.Preset, o.FixedSpeed = 0, true
			case !o.FixedSpeed:
				o.Preset, o.FixedSpeed = 13, true
			case o.Preset+d < 0 || o.Preset+d > 13:
				o.Preset, o.FixedSpeed = m.presetOptions().Preset, false
			default:
				o.Preset += d
			}
		},
	},
	{
		label: "Film grain",
		value: func(m Model) string { return engine.GrainLabel(m.enc.opts.FilmGrain) },
		hint: func(Model) string {
			return "grain synthesis level 0–50, or keep the real grain (bigger files); a folder's .filecompare-batch grain= still wins"
		},
		// keep sits below 0.
		change: func(m *Model, d int) {
			o := &m.enc.opts
			switch {
			case o.FilmGrain == engine.FilmGrainKeep && d > 0:
				o.FilmGrain = 0
			case o.FilmGrain == engine.FilmGrainKeep:
			case o.FilmGrain+d < 0:
				o.FilmGrain = engine.FilmGrainKeep
			default:
				o.FilmGrain = min(50, o.FilmGrain+d)
			}
		},
	},
	{
		label: "Temporal filtering",
		value: func(m Model) string {
			if m.enc.opts.FilmGrain == engine.FilmGrainKeep {
				return "off (keeping the real grain)"
			}
			return onOff(m.enc.opts.TemporalFilter)
		},
		hint: func(Model) string {
			return "blends neighbouring frames: smaller files, but softer fine texture such as skin; turn it off for high-quality sources (a folder's .filecompare-batch temporal-filter= still wins)"
		},
		change: func(m *Model, _ int) { m.enc.opts.TemporalFilter = !m.enc.opts.TemporalFilter },
	},
	{
		label: "Batch similar files",
		value: func(m Model) string { return onOff(m.enc.opts.Batch) },
		hint: func(Model) string {
			return "start each file's search at the CRF its group (same source, size, frame rate) landed on"
		},
		change: func(m *Model, _ int) { m.enc.opts.Batch = !m.enc.opts.Batch },
		off:    searchOff,
	},
	{
		label: "Quality check",
		value: func(m Model) string {
			if m.enc.opts.CheckEvery == 0 {
				return "off"
			}
			return "whole file, " + engine.CheckStage(m.enc.opts.CheckEvery)
		},
		hint: func(Model) string {
			return "after each encode, score the whole file and flag it if it falls short of the target"
		},
		change: func(m *Model, d int) { m.enc.opts.CheckEvery = min(30, max(0, m.enc.opts.CheckEvery+d)) },
		off:    searchOff,
	},
	{
		label: "Also score VMAF v1",
		value: func(m Model) string { return onOff(m.enc.opts.CheckV1) },
		hint: func(Model) string {
			return "the quality check also records Netflix's newer VMAF v1, for comparison only; it makes the check a little slower"
		},
		change: func(m *Model, _ int) { m.enc.opts.CheckV1 = !m.enc.opts.CheckV1 },
		off:    searchOff,
	},
}

// openSettings shows the settings page; esc goes back to from.
func (m *Model) openSettings(from step) {
	m.settingsFrom, m.step = from, stepSettings
}

func (m Model) handleSettingsKey(key string) (tea.Model, tea.Cmd) {
	switch key {
	case "q":
		m.quitting = true
		return m, tea.Quit
	case "esc", "s":
		m.step = m.settingsFrom
		if m.step == stepPreview {
			m.plan, m.planErr, m.confirm = nil, nil, false
			return m, m.buildPlan()
		}
		m.enc.plan, m.enc.planErr, m.enc.confirm = nil, nil, false
		m.enc.estimate, m.enc.estimateErr = nil, nil
		m.enc.ff = ffmpegState{}
		return m, tea.Batch(m.buildEncodePlan(), m.checkTools())
	case "up", "k":
		m.settingsRow = (m.settingsRow + len(settingRows) - 1) % len(settingRows)
	case "down", "j", "tab":
		m.settingsRow = (m.settingsRow + 1) % len(settingRows)
	case "right", "l", "+", "=", "enter", "space", " ":
		m.changeSetting(1)
	case "left", "h", "-", "_":
		m.changeSetting(-1)
	case "d":
		m.applyPreset(m.presetOptions())
		m.save()
	}
	return m, nil
}

func (m *Model) changeSetting(dir int) {
	r := settingRows[m.settingsRow]
	if r.off != nil && r.off(*m) != "" {
		return
	}
	r.change(m, dir)
	m.enc.opts.ThresholdPercent = m.opts.ThresholdPercent
	m.save()
}

func (m Model) renderSettings(b *strings.Builder) {
	b.WriteString(titleStyle.Render("Settings") + dimStyle.Render("  saved at once; the command line starts from them too, and its flags override them") + "\n\n")
	for i, r := range settingRows {
		if r.section != "" {
			if i > 0 {
				b.WriteString("\n")
			}
			b.WriteString(keyStyle.Render(r.section) + "\n")
		}
		cursor := "  "
		label := fmt.Sprintf("%-22s", r.label)
		value := settingStyle.Render(r.value(m))
		off := ""
		if r.off != nil {
			off = r.off(m)
		}
		switch {
		case off != "":
			value = dimStyle.Render(r.value(m) + "  (" + off + ")")
			label = dimStyle.Render(label)
		case i == m.settingsRow:
			label = selStyle.Render(label)
		}
		if i == m.settingsRow {
			cursor = selStyle.Render("› ")
		}
		b.WriteString(cursor + label + value + "\n")
	}
	r := settingRows[m.settingsRow]
	b.WriteString("\n" + dimStyle.Render(r.hint(m)) + "\n\n")
	b.WriteString(help("↑↓", "choose", "←→", "change", "d", "preset defaults", "esc", "back", "q", "quit"))
}
