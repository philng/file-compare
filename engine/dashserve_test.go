package engine

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/philng/file-compare/internal/safety"
)

// Every request reads the telemetry again, so a reload shows new records.
func TestDashboardHandlerRereads(t *testing.T) {
	dir := t.TempDir()
	h := DashboardHandler(dir, DashboardServeOptions{})
	get := func(path, method string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(method, path, nil))
		return w
	}
	w := get("/", http.MethodGet)
	if w.Code != 200 || !strings.Contains(w.Body.String(), "No telemetry yet") || w.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("empty: %d %s", w.Code, w.Body.String())
	}
	tl := &telemetryLog{path: dir + "/" + TelemetryFile, runID: "encode-1", runKind: "encode", version: "0.9.0", machine: &MachineTelemetry{Host: "h"}}
	tl.write(TelemetryRecord{Kind: "file", When: time.Now(), File: &FileTelemetry{Rel: "first.mkv", Status: "encoded", TriesNew: 1, SearchSec: 3}})
	if b := get("/", http.MethodGet).Body.String(); !strings.Contains(b, "first.mkv") || !strings.Contains(b, "in progress") {
		t.Error("the reload doesn't show the run's first file as in progress")
	}
	tl.write(TelemetryRecord{Kind: "file", When: time.Now(), File: &FileTelemetry{Rel: "second.mkv", Status: "encoded", TriesNew: 1, SearchSec: 3}})
	if b := get("/", http.MethodGet).Body.String(); !strings.Contains(b, "second.mkv") {
		t.Error("the next reload doesn't show the second file")
	}
	if get("/other", http.MethodGet).Code != http.StatusNotFound || get("/", http.MethodPost).Code != http.StatusMethodNotAllowed {
		t.Error("only GET / is served")
	}
}

// The panel above the served dashboard: pause buttons while an encode
// runs, the pause on its way or under way, and resume. A press needs the
// page's token.
func TestDashboardPauseControls(t *testing.T) {
	dir := t.TempDir()
	h := DashboardHandler(dir, DashboardServeOptions{Control: true})
	page := func() string {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
		return w.Body.String()
	}
	post := func(path string, form url.Values) int {
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	tokenRe := regexp.MustCompile(`name='token' value='([0-9a-f]+)'`)

	if p := page(); !strings.Contains(p, "No encode is running") || strings.Contains(p, "<button") {
		t.Errorf("no run: %s", p)
	}
	unlock, _, err := safety.Lock("filecompare encode", dir)
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	p := page()
	m := tokenRe.FindStringSubmatch(p)
	if m == nil || !strings.Contains(p, "Pause after this file") || strings.Contains(p, "Pause now") != PauseNowSupported {
		t.Fatalf("running: %s", p)
	}
	token := m[1]
	if code := post("/pause", url.Values{"mode": {"after-file"}}); code != http.StatusForbidden {
		t.Errorf("no token: %d", code)
	}
	if code := post("/pause", url.Values{"mode": {"after-file"}, "token": {"0000"}}); code != http.StatusForbidden {
		t.Errorf("wrong token: %d", code)
	}
	if req, _ := ReadPause(dir); req != nil {
		t.Fatal("paused without the token")
	}
	if code := post("/pause", url.Values{"mode": {"after-file"}, "token": {token}}); code != http.StatusSeeOther {
		t.Fatalf("pause: %d", code)
	}
	if req, _ := ReadPause(dir); req == nil || req.Mode != PauseAfterFile || req.By != "dashboard" {
		t.Fatalf("request %+v", req)
	}
	if p := page(); !strings.Contains(p, "Pausing once the file in progress is done") || !strings.Contains(p, ">Call off<") {
		t.Errorf("pending: %s", p)
	}
	// The run paused (it writes PausedFile); the file name is escaped.
	b, _ := json.Marshal(PauseState{Mode: PauseAfterFile, By: "dashboard", Since: time.Now(), Where: "between files", After: "<i>a.mkv"})
	if err := os.WriteFile(filepath.Join(dir, PausedFile), b, 0o644); err != nil {
		t.Fatal(err)
	}
	if p := page(); !strings.Contains(p, "<b>Paused</b> after &lt;i&gt;a.mkv") || !strings.Contains(p, ">Resume<") || !strings.Contains(p, "run paused") {
		t.Errorf("paused: %s", p)
	}
	if code := post("/resume", url.Values{"token": {token}}); code != http.StatusSeeOther {
		t.Fatalf("resume: %d", code)
	}
	if req, _ := ReadPause(dir); req != nil {
		t.Error("resume left the request")
	}
	if code := post("/pause", url.Values{"mode": {"soon"}, "token": {token}}); code != http.StatusBadRequest {
		t.Errorf("unknown mode: %d", code)
	}
	if w := httptest.NewRecorder(); true {
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/pause", nil))
		if w.Code != http.StatusMethodNotAllowed {
			t.Errorf("GET /pause: %d", w.Code)
		}
	}

	// Controls off: the state shows, the buttons don't, and presses fail.
	_ = os.WriteFile(filepath.Join(dir, PausedFile), b, 0o644)
	off := DashboardHandler(dir, DashboardServeOptions{ControlOffNote: "open to others"})
	w := httptest.NewRecorder()
	off.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
	if p := w.Body.String(); strings.Contains(p, "<button") || !strings.Contains(p, "Paused") || !strings.Contains(p, "Pause controls are off: open to others") {
		t.Errorf("controls off: %s", p)
	}
	r := httptest.NewRequest(http.MethodPost, "/resume", strings.NewReader("token="+token))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w = httptest.NewRecorder()
	off.ServeHTTP(w, r)
	if w.Code != http.StatusForbidden {
		t.Errorf("press with controls off: %d", w.Code)
	}
}

// With a queue, the served page lists it; with controls on it adds a
// folder (with QueueOptions' settings) and removes one, given the page's
// token; with controls off it only lists.
func TestDashboardQueue(t *testing.T) {
	dir := t.TempDir()
	base := queueFolders(t, "one", "two")
	q := OpenQueue(filepath.Join(t.TempDir(), "queue"))
	if _, err := q.Add(QueueAdd{Original: filepath.Join(base, "one"), New: filepath.Join(base, "one-av1"), Options: queueCRF(30)}); err != nil {
		t.Fatal(err)
	}
	h := DashboardHandler(dir, DashboardServeOptions{Control: true, Queue: q, QueueOptions: func() EncodeOptions { return queueCRF(41) }})
	page := func(h http.Handler) string {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/", nil))
		return w.Body.String()
	}
	post := func(path string, form url.Values) (int, string) {
		r := httptest.NewRequest(http.MethodPost, path, strings.NewReader(form.Encode()))
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code, w.Body.String()
	}
	p := page(h)
	for _, want := range []string{"Encoding queue", filepath.Join(base, "one"), "fixed CRF 30", "Not running", "Add to the queue", "Remove"} {
		if !strings.Contains(p, want) {
			t.Errorf("missing %q in %s", want, p)
		}
	}
	token := regexp.MustCompile(`name='token' value='([0-9a-f]+)'`).FindStringSubmatch(p)[1]
	add := url.Values{"original": {filepath.Join(base, "two")}, "new": {filepath.Join(base, "two-av1")}}
	if code, _ := post("/queue/add", add); code != http.StatusForbidden {
		t.Errorf("added without the token: %d", code)
	}
	add.Set("token", token)
	if code, body := post("/queue/add", add); code != http.StatusSeeOther {
		t.Fatalf("add: %d %s", code, body)
	}
	if code, body := post("/queue/add", add); code != http.StatusBadRequest || !strings.Contains(body, "already in the queue") {
		t.Errorf("added twice: %d %s", code, body)
	}
	es, _ := q.Entries()
	if len(es) != 2 || es[1].Options.CRF != 41 || es[1].AddedBy != "dashboard" {
		t.Fatalf("%+v", es)
	}
	if code, _ := post("/queue/remove", url.Values{"token": {token}, "id": {"1"}}); code != http.StatusSeeOther {
		t.Errorf("remove: %d", code)
	}
	if es, _ := q.Entries(); len(es) != 1 || es[0].ID != "2" {
		t.Errorf("after remove: %+v", es)
	}
	// The running folder has no remove button; the page says it's running.
	unlock, _ := q.LockRunner()
	defer unlock()
	if _, err := q.Claim(); err != nil {
		t.Fatal(err)
	}
	if p := page(h); strings.Contains(p, "Remove") || !strings.Contains(p, "Running (process") {
		t.Errorf("running: %s", p)
	}
	// Controls off: listed, no form.
	off := DashboardHandler(dir, DashboardServeOptions{ControlOffNote: "open to others", Queue: q})
	if p := page(off); !strings.Contains(p, filepath.Join(base, "two")) || strings.Contains(p, "Add to the queue") || !strings.Contains(p, "Adding and removing folders is off: open to others") {
		t.Errorf("controls off: %s", p)
	}
	// No queue: no panel.
	if p := page(DashboardHandler(dir, DashboardServeOptions{Control: true})); strings.Contains(p, "Encoding queue") {
		t.Error("queue panel without a queue")
	}
}
