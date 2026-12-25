package engine

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"html"
	"net/http"
	"strings"
	"time"

	"github.com/philng/file-compare/internal/safety"
)

// DashboardServeOptions control DashboardHandler.
type DashboardServeOptions struct {
	// Control shows the pause and resume buttons and accepts them. Off,
	// the page still says whether the encode is paused.
	Control bool
	// ControlOffNote says why Control is off, on the page.
	ControlOffNote string
	// Queue, if set, is shown under the run panel: every folder in it, and
	// with Control a form to add a folder (POST /queue/add) and buttons to
	// remove one (POST /queue/remove).
	Queue *Queue
	// QueueOptions are the settings a folder added from the page gets (the
	// app's saved settings); nil gives the defaults.
	QueueOptions func() EncodeOptions
}

// DashboardHandler serves newRoot's dashboard, reading its telemetry
// afresh on every request, so reloading the page shows the latest data,
// including a run that is still going. Above it, a panel says whether an
// encode is running into newRoot and paused, with buttons to pause it
// (POST /pause, mode "after-file" or "now") or carry on (POST /resume).
// Those need the page's own token, so another web page can't press them.
func DashboardHandler(newRoot string, opts DashboardServeOptions) http.Handler {
	var raw [16]byte
	_, _ = rand.Read(raw[:])
	token := hex.EncodeToString(raw[:])
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/" {
			http.NotFound(w, r)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		recs, err := ReadTelemetry(newRoot)
		if err != nil {
			http.Error(w, "reading the telemetry: "+err.Error(), http.StatusInternalServerError)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Cache-Control", "no-store")
		_, _ = w.Write([]byte(dashboardPage(recs, newRoot, time.Now(), runPanel(newRoot, opts, token)+queuePanel(opts, token))))
	})
	control := func(f func() error) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodPost {
				w.Header().Set("Allow", "POST")
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			if !opts.Control {
				http.Error(w, "controls are off: "+opts.ControlOffNote, http.StatusForbidden)
				return
			}
			if r.PostFormValue("token") != token {
				http.Error(w, "this page is out of date; reload it and try again", http.StatusForbidden)
				return
			}
			if err := f(); err != nil {
				http.Error(w, err.Error(), http.StatusBadRequest)
				return
			}
			http.Redirect(w, r, "/", http.StatusSeeOther)
		}
	}
	mux.HandleFunc("/pause", func(w http.ResponseWriter, r *http.Request) {
		control(func() error {
			if _, running := encodeRunning(newRoot); !running {
				return fmt.Errorf("no encode is running into %s", newRoot)
			}
			return RequestPause(newRoot, PauseMode(r.PostFormValue("mode")), "dashboard")
		})(w, r)
	})
	mux.HandleFunc("/resume", control(func() error { return ResumePause(newRoot) }))
	if opts.Queue != nil {
		mux.HandleFunc("/queue/add", func(w http.ResponseWriter, r *http.Request) {
			control(func() error {
				o := DefaultEncodeOptions()
				if opts.QueueOptions != nil {
					o = opts.QueueOptions()
				}
				_, err := opts.Queue.Add(QueueAdd{
					Original: strings.TrimSpace(r.PostFormValue("original")), New: strings.TrimSpace(r.PostFormValue("new")),
					Output: strings.TrimSpace(r.PostFormValue("output")), Options: o, By: "dashboard",
				})
				return err
			})(w, r)
		})
		mux.HandleFunc("/queue/remove", func(w http.ResponseWriter, r *http.Request) {
			control(func() error { return opts.Queue.Remove(r.PostFormValue("id")) })(w, r)
		})
	}
	return mux
}

// queuePanel is the served page's list of the encoding queue, with the
// form to add a folder and buttons to remove one when controls are on.
func queuePanel(opts DashboardServeOptions, token string) string {
	q := opts.Queue
	if q == nil {
		return ""
	}
	esc := html.EscapeString
	var b strings.Builder
	b.WriteString("<div class='queue'><h2>Encoding queue</h2>\n")
	es, err := q.Entries()
	if err != nil {
		fmt.Fprintf(&b, "<p class='note'>Couldn't read the queue: %s</p></div>\n", esc(err.Error()))
		return b.String()
	}
	if h, ok := q.Runner(); ok {
		fmt.Fprintf(&b, "<p>Running (process %d on %s, since %s): one folder at a time, in order. Reload to see it move on.</p>\n", h.PID, esc(h.Host), h.Started.Local().Format("Jan 2 15:04"))
	} else if q.Waiting() > 0 {
		b.WriteString("<p>Not running. Start it with <code>filecompare queue run</code> or from the app's queue screen.</p>\n")
	}
	if len(es) == 0 {
		b.WriteString("<p class='note'>The queue is empty.</p>\n")
	} else {
		b.WriteString("<table><tr><th>#</th><th>Status</th><th>Folders</th><th>Settings</th><th></th></tr>\n")
		for _, e := range es {
			folders := esc(e.Original) + "<br>→ " + esc(e.New)
			if e.Output != "" {
				folders += "<br>Output: " + esc(e.Output)
			}
			mode := esc(e.Mode)
			if t := e.Options.OnlyText(); t != "" {
				mode += "<br>" + esc(t)
			}
			remove := ""
			if opts.Control && e.Status != QueueRunning {
				remove = "<form method='post' action='/queue/remove'><input type='hidden' name='token' value='" + token + "'>" +
					"<input type='hidden' name='id' value='" + esc(e.ID) + "'><button type='submit'>Remove</button></form>"
			}
			fmt.Fprintf(&b, "<tr class='%s'><td>%s</td><td>%s</td><td>%s</td><td class='note'>%s</td><td>%s</td></tr>\n",
				esc(string(e.Status)), esc(e.ID), esc(e.StatusText()), folders, mode, remove)
		}
		b.WriteString("</table>\n")
	}
	if opts.Control {
		b.WriteString("<form class='add' method='post' action='/queue/add'><input type='hidden' name='token' value='" + token + "'>" +
			"<label>Original <input name='original' required size='40'></label> " +
			"<label>New <input name='new' required size='40'></label> " +
			"<label>Output (optional) <input name='output' size='30'></label> " +
			"<button type='submit'>Add to the queue</button></form>\n" +
			"<p class='note'>Folders added here get the settings saved in the app. For other settings, use <code>filecompare queue add</code>.</p>\n")
	} else if opts.ControlOffNote != "" {
		fmt.Fprintf(&b, "<p class='note'>Adding and removing folders is off: %s</p>\n", esc(opts.ControlOffNote))
	}
	b.WriteString("</div>\n")
	return b.String()
}

// encodeRunning says whether an encode holds newRoot's lock.
func encodeRunning(newRoot string) (safety.Holder, bool) {
	h, ok := safety.Holding(newRoot)
	return h, ok && h.What == "filecompare encode"
}

// runPanel is the served page's panel on the encode running into newRoot.
func runPanel(newRoot string, opts DashboardServeOptions, token string) string {
	esc := html.EscapeString
	h, running := encodeRunning(newRoot)
	if !running {
		return "<div class='run'><span>No encode is running into this folder.</span></div>\n"
	}
	req, st := ReadPause(newRoot)
	button := func(action, mode, label string) string {
		if !opts.Control {
			return ""
		}
		m := ""
		if mode != "" {
			m = "<input type='hidden' name='mode' value='" + mode + "'>"
		}
		return "<form method='post' action='/" + action + "'><input type='hidden' name='token' value='" + token + "'>" + m +
			"<button type='submit'>" + esc(label) + "</button></form>"
	}
	from := func(by string) string {
		if by == "" {
			return ""
		}
		return " (asked from the " + esc(by) + ")"
	}
	var b strings.Builder
	switch {
	case st != nil:
		b.WriteString("<div class='run paused'><span><b>Paused</b> ")
		switch {
		case st.After != "":
			fmt.Fprintf(&b, "after %s", esc(st.After))
		case st.Where == "search":
			b.WriteString("in the quality search")
		default:
			fmt.Fprintf(&b, "with the %s frozen where it was", esc(st.Where))
		}
		fmt.Fprintf(&b, " since %s%s.</span>", st.Since.Local().Format("15:04"), from(st.By))
		b.WriteString(button("resume", "", "Resume"))
	case req != nil:
		b.WriteString("<div class='run'><span>Encode running. ")
		if req.Mode == PauseNow {
			fmt.Fprintf(&b, "<b>Pausing now</b>%s; a quality search finishes its sample first.", from(req.By))
		} else {
			fmt.Fprintf(&b, "<b>Pausing once the file in progress is done</b>%s.", from(req.By))
		}
		b.WriteString(" Reload to see it.</span>")
		b.WriteString(button("resume", "", "Call off"))
	default:
		fmt.Fprintf(&b, "<div class='run'><span>Encode running (started %s).</span>", h.Started.Local().Format("Jan 2 15:04"))
		b.WriteString(button("pause", string(PauseAfterFile), "Pause after this file"))
		if PauseNowSupported {
			b.WriteString(button("pause", string(PauseNow), "Pause now"))
		}
	}
	if !opts.Control && opts.ControlOffNote != "" {
		fmt.Fprintf(&b, "<span class='note'>Pause controls are off: %s</span>", esc(opts.ControlOffNote))
	}
	b.WriteString("</div>\n")
	return b.String()
}

// ShellArg is path as a command-line argument to copy and paste: as it
// is when it needs no quoting, else in double quotes, which bash, zsh,
// PowerShell and cmd all read the same way for a path.
func ShellArg(path string) string {
	plain := func(r rune) bool {
		return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_./:\\-+=,@", r)
	}
	if path != "" && strings.IndexFunc(path, func(r rune) bool { return !plain(r) }) < 0 {
		return path
	}
	return `"` + strings.ReplaceAll(path, `"`, `\"`) + `"`
}
