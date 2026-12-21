package engine

import (
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
)

func get(t *testing.T, url string) (int, string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// The app's dashboard server: this computer only, the folder can change,
// and a busy port falls back to a free one.
func TestDashboardServer(t *testing.T) {
	d, err := StartDashboardServer(DashboardServeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer d.Close()
	if !strings.HasPrefix(d.URL(), "http://127.0.0.1:") {
		t.Errorf("url %s", d.URL())
	}
	if code, _ := get(t, d.URL()); code != http.StatusServiceUnavailable {
		t.Errorf("no folder: %d", code)
	}
	a, b := t.TempDir(), t.TempDir()
	d.SetRoot(a)
	if code, body := get(t, d.URL()); code != 200 || !strings.Contains(body, a) {
		t.Errorf("folder a: %d", code)
	}
	d.SetRoot(b)
	if _, body := get(t, d.URL()); !strings.Contains(body, b) {
		t.Error("folder b not served")
	}
	// A second one can't have the same port: it gets another.
	d2, err := StartDashboardServer(DashboardServeOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer d2.Close()
	if d2.URL() == d.URL() {
		t.Error("two servers on one port")
	}
	host, _, _ := net.SplitHostPort(strings.TrimSuffix(strings.TrimPrefix(d2.URL(), "http://"), "/"))
	if host != "127.0.0.1" {
		t.Errorf("listens on %s", host)
	}
}
