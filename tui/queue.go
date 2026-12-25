package tui

import (
	"context"
	"errors"
	"fmt"
	"strings"

	tea "charm.land/bubbletea/v2"

	"github.com/philng/file-compare/engine"
)

// The encoding queue (engine.Queue): on the encode screen, a adds the
// folders with the settings shown to the end of the queue, and u opens the
// queue screen, which lists it, removes, retries and clears folders, and
// runs it here (enter). Running it, the app encodes each waiting folder in
// turn on the encoding screen, as if it had been chosen and started by
// hand, then moves on to the next, picking up folders added meanwhile
// (from another app, the command line or the dashboard). Stopping the
// encode puts the folder back to waiting and ends the run.

// queuePlanMsg is a claimed queue folder's plan.
type queuePlanMsg struct {
	entry engine.QueueEntry
	plan  *engine.EncodePlan
	err   error
}

// queueState is the part of Model used by the queue.
type queueState struct {
	entries []engine.QueueEntry
	cursor  int
	// err is the last queue action's error; note what it did.
	err  error
	note string
	// from is the screen u was pressed on, for esc.
	from step

	// Running the queue in the app: the runner lock's release, the folder
	// being encoded (and how many were waiting behind it), and the
	// folders finished this run.
	unlock   func()
	entry    engine.QueueEntry
	waiting  int
	finished int
	// ended says why the run ended, for the done screen; ran says the
	// done screen follows a queue run.
	ended string
	ran   bool
}

// queueRunning says whether the app is working through the queue.
func (m Model) queueRunning() bool { return m.queue.unlock != nil }

// addToQueue adds the encode screen's folders and settings to the queue.
func (m *Model) addToQueue() {
	m.queue.err, m.queue.note = nil, ""
	if m.cfg.Queue == nil {
		return
	}
	e, err := m.cfg.Queue.Add(engine.QueueAdd{Original: m.dirs[0], New: m.dirs[1], Output: m.dirs[2], Options: m.pickedOptions(), By: "app"})
	if err != nil {
		m.queue.err = err
		return
	}
	m.queue.note = fmt.Sprintf("Added to the queue as #%s (%d waiting). u shows the queue.", e.ID, m.cfg.Queue.Waiting())
}

// openQueue shows the queue screen.
func (m *Model) openQueue() {
	m.queue.from, m.step = m.step, stepQueue
	m.queue.err, m.queue.note = nil, ""
	m.reloadQueue()
}

func (m *Model) reloadQueue() {
	es, err := m.cfg.Queue.Entries()
	if err != nil {
		m.queue.err = err
	}
	m.queue.entries = es
	m.queue.cursor = min(m.queue.cursor, max(0, len(es)-1))
}

func (m Model) handleQueueKey(key string) (tea.Model, tea.Cmd) {
	q := m.cfg.Queue
	m.queue.err, m.queue.note = nil, ""
	sel := func() (engine.QueueEntry, bool) {
		if m.queue.cursor < len(m.queue.entries) {
			return m.queue.entries[m.queue.cursor], true
		}
		return engine.QueueEntry{}, false
	}
	switch key {
	case "q":
		m.quitting = true
		return m, tea.Quit
	case "esc":
		m.step = m.queue.from
		return m, nil
	case "up", "k":
		m.queue.cursor = max(0, m.queue.cursor-1)
	case "down", "j":
		m.queue.cursor = min(max(0, len(m.queue.entries)-1), m.queue.cursor+1)
	case "x", "delete":
		if e, ok := sel(); ok {
			if m.queue.err = q.Remove(e.ID); m.queue.err == nil {
				m.queue.note = "Removed #" + e.ID + "."
			}
		}
	case "r":
		if e, ok := sel(); ok {
			if m.queue.err = q.Retry(e.ID); m.queue.err == nil {
				m.queue.note = "#" + e.ID + " is waiting again."
			}
		}
	case "c":
		n, err := q.ClearFinished()
		m.queue.err, m.queue.note = err, fmt.Sprintf("Cleared %d finished folders.", n)
	case "enter":
		m.reloadQueue()
		if q.Waiting() == 0 {
			m.queue.note = "No folder is waiting."
			return m, nil
		}
		unlock, err := q.LockRunner()
		if err != nil {
			m.queue.err = err
			return m, nil
		}
		m.queue.unlock, m.queue.finished, m.queue.ended, m.queue.ran = unlock, 0, "", true
		return m, m.nextQueueFolder()
	}
	m.reloadQueue()
	return m, nil
}

// nextQueueFolder claims the queue's next waiting folder and plans it
// with its own settings, or ends the run when none is left.
func (m *Model) nextQueueFolder() tea.Cmd {
	e, err := m.cfg.Queue.Claim()
	if err != nil {
		if errors.Is(err, engine.ErrQueueEmpty) {
			err = nil
		}
		m.endQueueRun("", err)
		return nil
	}
	m.queue.entry, m.queue.waiting = e, m.cfg.Queue.Waiting()
	m.dirs = [3]string{e.Original, e.New, e.Output}
	opts := e.Options
	opts.FFmpeg, opts.FFprobe = m.enc.opts.FFmpeg, m.enc.opts.FFprobe
	m.enc.opts = opts
	// The encoding screen shows "Starting…" while the folder is scanned.
	m.step, m.enc.current, m.enc.steps, m.enc.index, m.enc.total = stepEncoding, nil, nil, 0, 0
	m.enc.estimate, m.enc.estimating = nil, false
	m.serveDashboard()
	return func() tea.Msg {
		p, err := engine.BuildEncodePlan(e.Original, e.New, e.Output, opts)
		return queuePlanMsg{e, p, err}
	}
}

// endQueueRun lets go of the queue. why says why it ended early ("" when
// it ran out of folders); err is a queue error.
func (m *Model) endQueueRun(why string, err error) {
	if m.queue.unlock != nil {
		m.queue.unlock()
		m.queue.unlock = nil
	}
	m.queue.ended = why
	if err != nil {
		m.queue.ended = "queue error: " + err.Error()
	}
	if m.step != stepEncodeDone {
		// Nothing was encoded (every folder failed to plan): show the queue.
		m.step = stepQueue
		m.reloadQueue()
		if m.queue.finished > 0 || err != nil {
			m.queue.note = m.queueRunLine()
		}
	}
}

func (m Model) updateQueue(msg tea.Msg) (Model, tea.Cmd, bool) {
	switch msg := msg.(type) {
	case queuePlanMsg:
		if msg.err != nil {
			_ = m.cfg.Queue.Finish(msg.entry.ID, engine.EncodeSummary{}, msg.err, false)
			m.queue.finished++
			return m, m.nextQueueFolder(), true
		}
		m.enc.plan, m.enc.planErr = msg.plan, nil
		return m, m.startEncode(), true
	}
	return m, nil, false
}

// queueEncodeDone records the folder the app just encoded for the queue,
// and starts the next one unless the encode was stopped.
func (m *Model) queueEncodeDone(runErr error) tea.Cmd {
	stopped := m.enc.stopped != "" || errors.Is(runErr, context.Canceled)
	err := m.cfg.Queue.Finish(m.queue.entry.ID, engine.SummarizeEncode(m.enc.plan), runErr, stopped)
	switch {
	case err != nil:
		m.endQueueRun("", err)
	case stopped:
		m.endQueueRun("stopped: #"+m.queue.entry.ID+" is waiting again and carries on where it left off", nil)
	case errors.Is(runErr, engine.ErrTools):
		m.endQueueRun("stopped: no suitable ffmpeg; the folders are still waiting", nil)
	default:
		m.queue.finished++
		return m.nextQueueFolder()
	}
	return nil
}

// queueRunLine sums up the app's queue run, for the done screen.
func (m Model) queueRunLine() string {
	line := fmt.Sprintf("Queue: %d folders finished this run", m.queue.finished)
	if m.queue.ended != "" {
		return line + "; " + m.queue.ended + "."
	}
	return line + "; none left waiting."
}

// queueLine is the encode screens' line about the queue: the folder being
// encoded for it, or the run going on elsewhere.
func (m Model) queueLine() string {
	if m.cfg.Queue == nil {
		return ""
	}
	if m.queueRunning() {
		more := ""
		if m.queue.waiting > 0 {
			more = fmt.Sprintf(" · %d more waiting", m.queue.waiting)
		}
		return infoStyle.Render(fmt.Sprintf("Queue folder %d: #%s%s", m.queue.finished+1, m.queue.entry.ID, more))
	}
	if h, ok := m.cfg.Queue.Runner(); ok {
		return dimStyle.Render(fmt.Sprintf("The queue is running in another filecompare (process %d on %s); a adds these folders to it.", h.PID, h.Host))
	}
	return ""
}

func (m Model) renderQueue(b *strings.Builder) {
	b.WriteString(titleStyle.Render("Encoding queue") + dimStyle.Render("  whole folders, encoded one after another with the settings each was added with") + "\n\n")
	running := false
	if h, ok := m.cfg.Queue.Runner(); ok {
		running = true
		fmt.Fprintf(b, "%s\n\n", infoStyle.Render(fmt.Sprintf("Running in another filecompare (process %d on %s, since %s); folders added are picked up in turn.", h.PID, h.Host, h.Started.Local().Format("Jan 2 15:04"))))
	}
	if len(m.queue.entries) == 0 {
		b.WriteString(dimStyle.Render("The queue is empty. On the encode screen, a adds its folders with the settings shown.") + "\n")
	}
	var blocks []string
	for i, e := range m.queue.entries {
		var eb strings.Builder
		mark, style := "  ", dimStyle
		switch e.Status {
		case engine.QueueWaiting:
			style = okStyle
		case engine.QueueRunning:
			style = infoStyle
		case engine.QueueFailed:
			style = errStyle
		}
		if i == m.queue.cursor {
			mark = selStyle.Render("> ")
		}
		fmt.Fprintf(&eb, "%s#%-3s %s\n", mark, e.ID, style.Render(e.StatusText()))
		fmt.Fprintf(&eb, "      %s\n      %s %s\n", e.Original, dimStyle.Render("→"), e.New)
		if e.Output != "" {
			fmt.Fprintf(&eb, "      %s %s\n", dimStyle.Render("Output:"), e.Output)
		}
		fmt.Fprintf(&eb, "      %s\n", dimStyle.Render(e.Mode))
		if t := e.Options.OnlyText(); t != "" {
			fmt.Fprintf(&eb, "      %s\n", dimStyle.Render(t))
		}
		blocks = append(blocks, eb.String())
	}
	// Show the folders around the chosen one that fit above the keys.
	room := max(5, m.height-linesTall(b.String(), m.width)-4)
	first, last := windowAround(blocks, m.queue.cursor, room, m.width)
	if len(blocks) > 0 {
		if first > 0 {
			b.WriteString(dimStyle.Render(fmt.Sprintf("  … %d above", first)) + "\n")
		}
		b.WriteString(strings.Join(blocks[first:last+1], ""))
		if last+1 < len(blocks) {
			b.WriteString(dimStyle.Render(fmt.Sprintf("  … %d below", len(blocks)-last-1)) + "\n")
		}
	}
	b.WriteString("\n")
	switch {
	case m.queue.err != nil:
		b.WriteString(errStyle.Render("Error: "+m.queue.err.Error()) + "\n")
	case m.queue.note != "":
		b.WriteString(m.queue.note + "\n")
	}
	var keys []string
	if len(m.queue.entries) > 0 {
		keys = append(keys, "↑↓", "choose")
	}
	if !running {
		keys = append(keys, "enter", "run the queue here")
	}
	if len(m.queue.entries) > 0 {
		keys = append(keys, "x", "remove", "r", "retry", "c", "clear finished")
	}
	keys = append(keys, "esc", "back", "q", "quit")
	b.WriteString(help(keys...))
}

// windowAround picks the blocks around the one at cursor that fit in room
// lines, once wrapped to width: blocks[first:last+1].
func windowAround(blocks []string, cursor, room, width int) (first, last int) {
	first, last = cursor, cursor
	if len(blocks) == 0 {
		return first, last
	}
	tall := func(i int) int { return max(1, linesTall(blocks[i], width)) }
	used := tall(cursor)
	for grew := true; grew; {
		grew = false
		if last+1 < len(blocks) {
			if h := tall(last + 1); used+h <= room {
				last, used, grew = last+1, used+h, true
			}
		}
		if first > 0 {
			if h := tall(first - 1); used+h <= room {
				first, used, grew = first-1, used+h, true
			}
		}
	}
	return first, last
}

// queueSetupLines is the encode screen's line about the queue (the run
// going on elsewhere, or what a did), above its keys, or "".
func (m Model) queueSetupLines() string {
	var lines []string
	if l := m.queueLine(); l != "" {
		lines = append(lines, l)
	}
	switch {
	case m.queue.err != nil:
		lines = append(lines, errStyle.Render("Queue: "+m.queue.err.Error()))
	case m.queue.note != "":
		lines = append(lines, okStyle.Render(m.queue.note))
	}
	if len(lines) == 0 {
		return ""
	}
	return strings.Join(lines, "\n") + "\n"
}
