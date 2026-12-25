package tui

import (
	"fmt"
	"strings"

	"github.com/philng/file-compare/engine"
)

// Picking files on the encode screen: every file to encode starts ticked,
// space ticks or unticks the one under the cursor and c all of them. Only
// the ticked files are encoded, estimated or added to the queue. The ticks
// are kept while the app stays on the same Original, so the same files can
// be encoded again into another New folder with other settings.

// picksState is the part of encodeState that picks files.
type picksState struct {
	cursor int // row in the plan's Jobs
	// toFirst puts the cursor on the first file to encode once the folders
	// are scanned.
	toFirst bool
	// unticked holds the files left out, by FileEntry.Rel, of the Original
	// folder root.
	unticked map[string]bool
	root     string
	// estimated says how many files the last estimate was for, when some
	// were left out (0: the whole folder); changed says the ticks changed
	// since.
	estimated int
	changed   bool
}

// resetPicks goes back to the first file to encode, and ticks every file again
// if Original changed.
func (m *Model) resetPicks() {
	p := &m.enc.picks
	p.cursor, p.toFirst = 0, true
	if p.root != m.dirs[0] || p.unticked == nil {
		*p = picksState{toFirst: true, root: m.dirs[0], unticked: map[string]bool{}}
	}
}

// placeCursor puts the cursor on the first file to encode, once.
func (m *Model) placeCursor() {
	if m.enc.plan == nil || !m.enc.picks.toFirst {
		return
	}
	m.enc.picks.toFirst = false
	for i, j := range m.enc.plan.Jobs {
		if j.Status == engine.EncodeQueued {
			m.enc.picks.cursor = i
			return
		}
	}
}

// ticked is the files that would be encoded.
func (m Model) ticked() []*engine.EncodeJob {
	if m.enc.plan == nil {
		return nil
	}
	var out []*engine.EncodeJob
	for _, j := range m.enc.plan.Queued() {
		if !m.enc.picks.unticked[j.Source.Rel] {
			out = append(out, j)
		}
	}
	return out
}

// pickedPlan is the plan with only the ticked files, or the whole plan
// when none is left out.
func (m Model) pickedPlan() *engine.EncodePlan {
	if m.enc.plan == nil || len(m.ticked()) == len(m.enc.plan.Queued()) {
		return m.enc.plan
	}
	return m.enc.plan.Pick(func(rel string) bool { return !m.enc.picks.unticked[rel] })
}

// pickedOptions are the options shown, limited to the ticked files.
func (m Model) pickedOptions() engine.EncodeOptions {
	o := m.enc.opts
	o.Only = nil
	if p := m.pickedPlan(); p != nil {
		o.Only = p.Options.Only
	}
	return o
}

// pickKey handles the list's keys and says whether key was one.
func (m *Model) pickKey(key string) bool {
	if m.enc.plan == nil {
		return false
	}
	p, jobs := &m.enc.picks, m.enc.plan.Jobs
	last := max(0, len(jobs)-1)
	switch key {
	case "up", "k":
		p.cursor = max(0, p.cursor-1)
	case "down", "j":
		p.cursor = min(last, p.cursor+1)
	case "pgup":
		p.cursor = max(0, p.cursor-10)
	case "pgdown":
		p.cursor = min(last, p.cursor+10)
	case "home":
		p.cursor = 0
	case "end":
		p.cursor = last
	case "space", " ":
		if p.cursor < len(jobs) && jobs[p.cursor].Status == engine.EncodeQueued {
			m.tick(jobs[p.cursor:p.cursor+1], p.unticked[jobs[p.cursor].Source.Rel])
		}
	case "c":
		// Untick them all, or tick them all if any is left out.
		queued := m.enc.plan.Queued()
		m.tick(queued, len(m.ticked()) < len(queued))
	default:
		return false
	}
	return true
}

// tick ticks (on) or unticks jobs.
func (m *Model) tick(jobs []*engine.EncodeJob, on bool) {
	for _, j := range jobs {
		if on {
			delete(m.enc.picks.unticked, j.Source.Rel)
		} else {
			m.enc.picks.unticked[j.Source.Rel] = true
		}
	}
	m.enc.picks.changed = true
	m.queue.note, m.queue.err = "", nil // about the ticks as they were
}

// jobList is the encode screen's list in at most rows lines, around the
// cursor: whether each file is ticked, what happens to it, its size, after
// an estimate (t) its estimated encoding time, then its name (and why it's
// skipped).
func (m Model) jobList(rows int) string {
	est := m.enc.estimate
	jobs := m.enc.plan.Jobs
	if len(jobs) == 0 {
		return ""
	}
	cursor := min(m.enc.picks.cursor, len(jobs)-1)
	lines := make([]string, len(jobs))
	for i, j := range jobs {
		mark := "  "
		if i == cursor {
			mark = selStyle.Render("> ")
		}
		size := fmt.Sprintf("%10s", engine.HumanSize(j.Source.Size))
		switch {
		case j.Status != engine.EncodeQueued:
			if est != nil {
				size += "  " + fmt.Sprintf("%8s", "")
			}
			lines[i] = mark + "    " + warnStyle.Render("skip  ") + "  " + dimStyle.Render(size+"  "+j.Name()+"  "+j.Note)
		case m.enc.picks.unticked[j.Source.Rel]:
			if est != nil {
				size += "  " + fmt.Sprintf("%8s", "")
			}
			lines[i] = mark + dimStyle.Render("[ ] leave   "+size+"  "+j.Name())
		default:
			line := mark + okStyle.Render("[x] encode") + "  " + infoStyle.Render(size) + "  "
			if est != nil {
				line += fileTimeCell(est, j.Source.Rel) + "  "
			}
			lines[i] = line + j.Name()
		}
	}
	first, last := windowAround(lines, cursor, rows, m.width)
	if last-first+1 < len(lines) {
		// Leave room to say how many are out of sight.
		first, last = windowAround(lines, cursor, max(1, rows-2), m.width)
	}
	shown := append([]string(nil), lines[first:last+1]...)
	if first > 0 {
		shown = append([]string{dimStyle.Render(fmt.Sprintf("  … %d above", first))}, shown...)
	}
	if n := len(lines) - last - 1; n > 0 {
		shown = append(shown, dimStyle.Render(fmt.Sprintf("  … %d more", n)))
	}
	return strings.Join(shown, "\n")
}
