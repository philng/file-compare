package engine

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// Every request reads the telemetry again, so a reload shows new records.
func TestDashboardHandlerRereads(t *testing.T) {
	dir := t.TempDir()
	h := DashboardHandler(dir)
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
