package tui

import (
	"os"
	"path/filepath"
	"sort"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
)

const sep = string(filepath.Separator)

// picker is a folder chooser: a path you can type or paste, with tab
// completion, and a list of matching subfolders you can move through.
type picker struct {
	input     textinput.Model
	entries   []string // subfolders of the typed folder that match the typed prefix
	cursor    int
	mustExist bool
	err       string
	maxRows   int
}

func newPicker(initial string, mustExist bool) picker {
	ti := textinput.New()
	ti.Prompt = "› "
	ti.Placeholder = "type or paste a folder path"
	ti.SetVirtualCursor(true)
	if initial == "" {
		if home, err := os.UserHomeDir(); err == nil {
			initial = home
		}
	}
	if initial != "" && !strings.HasSuffix(initial, sep) {
		initial += sep
	}
	ti.SetValue(initial)
	ti.CursorEnd()
	ti.Focus()
	p := picker{input: ti, mustExist: mustExist, maxRows: 10}
	p.refresh()
	return p
}

func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") || strings.HasPrefix(p, "~"+sep) {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, p[1:])
		}
	}
	return p
}

// split returns the folder being listed and the name prefix being typed.
func (p *picker) split() (dir, prefix string) {
	v := expandHome(p.input.Value())
	if v == "" {
		return "", ""
	}
	if strings.HasSuffix(v, sep) || strings.HasSuffix(v, "/") {
		return v, ""
	}
	return filepath.Dir(v), filepath.Base(v)
}

func (p *picker) refresh() {
	p.entries = nil
	dir, prefix := p.split()
	if dir == "" {
		return
	}
	list, err := os.ReadDir(dir)
	if err != nil {
		p.cursor = 0
		return
	}
	lp := strings.ToLower(prefix)
	for _, e := range list {
		name := e.Name()
		if strings.HasPrefix(name, ".") && !strings.HasPrefix(prefix, ".") {
			continue
		}
		if !isDir(filepath.Join(dir, name), e) {
			continue
		}
		if strings.HasPrefix(strings.ToLower(name), lp) {
			p.entries = append(p.entries, name)
		}
	}
	sort.Slice(p.entries, func(i, j int) bool { return strings.ToLower(p.entries[i]) < strings.ToLower(p.entries[j]) })
	if p.cursor >= len(p.entries) {
		p.cursor = max(0, len(p.entries)-1)
	}
}

func isDir(path string, e os.DirEntry) bool {
	if e.IsDir() {
		return true
	}
	if e.Type()&os.ModeSymlink != 0 {
		info, err := os.Stat(path)
		return err == nil && info.IsDir()
	}
	return false
}

func (p *picker) setValue(v string) {
	p.input.SetValue(v)
	p.input.CursorEnd()
	p.cursor = 0
	p.err = ""
	p.refresh()
}

// complete extends the typed name to the longest prefix shared by every
// matching subfolder, adding a separator when only one matches.
func (p *picker) complete() {
	dir, prefix := p.split()
	if len(p.entries) == 0 {
		return
	}
	if len(p.entries) == 1 {
		p.setValue(filepath.Join(dir, p.entries[0]) + sep)
		return
	}
	common := p.entries[0]
	for _, e := range p.entries[1:] {
		for !strings.HasPrefix(strings.ToLower(e), strings.ToLower(common)) {
			common = common[:len(common)-1]
		}
	}
	if len(common) >= len(prefix) && common != prefix {
		p.setValue(filepath.Join(dir, common))
	}
}

// value is the chosen folder, cleaned and with ~ expanded.
func (p *picker) value() string {
	v := strings.TrimSpace(expandHome(p.input.Value()))
	if v == "" {
		return ""
	}
	return filepath.Clean(v)
}

// validate checks the chosen folder and sets p.err if it is not usable.
func (p *picker) validate() bool {
	v := p.value()
	if v == "" {
		p.err = "Enter a folder"
		return false
	}
	info, err := os.Stat(v)
	switch {
	case err == nil && !info.IsDir():
		p.err = "That is a file, not a folder"
	case err != nil && p.mustExist:
		p.err = "Folder not found"
	default:
		p.err = ""
	}
	return p.err == ""
}

// update handles a key. accepted is true when Enter chose a valid folder.
func (p picker) update(msg tea.Msg) (picker, tea.Cmd, bool) {
	if k, ok := msg.(tea.KeyPressMsg); ok {
		switch k.String() {
		case "enter":
			return p, nil, p.validate()
		case "tab":
			p.complete()
			return p, nil, false
		case "up", "ctrl+p":
			if p.cursor > 0 {
				p.cursor--
			}
			return p, nil, false
		case "down", "ctrl+n":
			if p.cursor < len(p.entries)-1 {
				p.cursor++
			}
			return p, nil, false
		case "right":
			// Step into the highlighted folder, but only while browsing (text
			// cursor at the end), so → still moves the cursor while editing.
			if len(p.entries) > 0 && p.atEnd() {
				dir, _ := p.split()
				p.setValue(filepath.Join(dir, p.entries[p.cursor]) + sep)
				return p, nil, false
			}
		case "left":
			// Go up one folder while browsing a folder (path ends with a separator).
			if v := p.input.Value(); p.atEnd() && (strings.HasSuffix(v, sep) || strings.HasSuffix(v, "/")) {
				dir := filepath.Clean(expandHome(v))
				parent := filepath.Dir(dir)
				if parent != dir {
					if !strings.HasSuffix(parent, sep) {
						parent += sep
					}
					p.setValue(parent)
				}
				return p, nil, false
			}
		}
	}
	var cmd tea.Cmd
	before := p.input.Value()
	p.input, cmd = p.input.Update(msg)
	if p.input.Value() != before {
		p.err = ""
		p.refresh()
	}
	return p, cmd, false
}

func (p *picker) atEnd() bool {
	return p.input.Position() == len([]rune(p.input.Value()))
}

func (p picker) view() string {
	var b strings.Builder
	b.WriteString(p.input.View())
	b.WriteString("\n")
	if p.err != "" {
		b.WriteString(errStyle.Render("  " + p.err))
		b.WriteString("\n")
	}
	b.WriteString("\n")
	if len(p.entries) == 0 {
		b.WriteString(dimStyle.Render("  (no subfolders here)"))
		b.WriteString("\n")
		return b.String()
	}
	start := 0
	if p.cursor >= p.maxRows {
		start = p.cursor - p.maxRows + 1
	}
	end := min(len(p.entries), start+p.maxRows)
	for i := start; i < end; i++ {
		name := p.entries[i] + sep
		if i == p.cursor {
			b.WriteString(selStyle.Render("▸ " + name))
		} else {
			b.WriteString("  " + name)
		}
		b.WriteString("\n")
	}
	if more := len(p.entries) - end; more > 0 {
		b.WriteString(dimStyle.Render("  … " + itoa(more) + " more"))
		b.WriteString("\n")
	}
	return b.String()
}
