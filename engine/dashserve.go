package engine

import (
	"net/http"
	"time"
)

// DashboardHandler serves newRoot's dashboard, reading its telemetry
// afresh on every request, so reloading the page shows the latest data,
// including a run that is still going.
func DashboardHandler(newRoot string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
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
		_, _ = w.Write([]byte(DashboardPage(recs, newRoot, time.Now(), false)))
	})
}
