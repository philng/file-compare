// Package tablestyle colours the encode search and estimate tables, for
// the command line and the terminal app alike.
package tablestyle

import (
	"strings"

	"charm.land/lipgloss/v2"

	"github.com/philng/file-compare/engine"
)

var (
	header = lipgloss.NewStyle().Bold(true)
	mark   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("10"))
	crf    = lipgloss.NewStyle().Bold(true)
	pickCR = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("10"))
	speed  = lipgloss.NewStyle().Foreground(lipgloss.Color("13"))
	vmaf   = lipgloss.NewStyle().Foreground(lipgloss.Color("14"))
	low    = lipgloss.NewStyle().Foreground(lipgloss.Color("6"))
	size   = lipgloss.NewStyle().Foreground(lipgloss.Color("10"))
	tm     = lipgloss.NewStyle().Foreground(lipgloss.Color("11"))
	file   = lipgloss.NewStyle().Bold(true)
	dim    = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	warn   = lipgloss.NewStyle().Foreground(lipgloss.Color("11"))
	good   = lipgloss.NewStyle().Foreground(lipgloss.Color("10"))
	pass   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("10"))
	fail   = lipgloss.NewStyle().Bold(true).Foreground(lipgloss.Color("9"))
)

// Styler colours each column: CRF bold (green on the pick), speed
// magenta, VMAF cyan, size green, time yellow, file names bold, notes dim,
// with time-budget notes and skips in yellow; a search row's result is
// green when the CRF passes and red when it fails, as is the score that
// fell short.
func Styler() engine.Styler {
	return func(col engine.Column, cell string, pick, skip bool) string {
		switch col {
		case engine.ColPass:
			return pass.Render(cell)
		case engine.ColFail:
			return fail.Render(cell)
		case engine.ColHeader:
			return header.Render(cell)
		case engine.ColMark:
			return mark.Render(cell)
		case engine.ColCRF:
			if pick {
				return pickCR.Render(cell)
			}
			return crf.Render(cell)
		case engine.ColSpeed:
			return speed.Render(cell)
		case engine.ColVMAF:
			return vmaf.Render(cell)
		case engine.ColLow:
			return low.Render(cell)
		case engine.ColSize, engine.ColPct:
			return size.Render(cell)
		case engine.ColTime, engine.ColRatio:
			return tm.Render(cell)
		case engine.ColFile:
			if skip {
				return dim.Render(cell)
			}
			return file.Render(cell)
		case engine.ColNote:
			switch {
			case skip || strings.Contains(cell, "budget"):
				return warn.Render(cell)
			case pick:
				return good.Render(cell)
			}
			return dim.Render(cell)
		}
		return cell
	}
}
