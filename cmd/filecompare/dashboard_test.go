package main

import (
	"bytes"
	"context"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/philng/file-compare/engine"
)

// --serve reads the telemetry on every reload and writes no page.
func TestDashboardServe(t *testing.T) {
	dir := t.TempDir()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	var out bytes.Buffer
	done := make(chan error, 1)
	go func() { done <- serveDashboard(ctx, ln, dir, engine.DashboardServeOptions{Control: true}, &out) }()
	url := "http://" + ln.Addr().String() + "/"
	get := func() string {
		t.Helper()
		resp, err := http.Get(url)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		return string(b)
	}
	if !strings.Contains(get(), "No telemetry yet") {
		t.Error("empty folder")
	}
	line := `{"kind":"file","run_id":"encode-1","run_kind":"encode","when":"2026-12-16T10:00:00Z","version":"0.9.0","file":{"rel":"live.mkv","status":"encoded","tries_new":1,"search_seconds":4}}` + "\n"
	if err := os.WriteFile(filepath.Join(dir, engine.TelemetryFile), []byte(line), 0o644); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(get(), "live.mkv") {
		t.Error("the reload doesn't show the new record")
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "Dashboard: "+url) {
		t.Errorf("output %q", out.String())
	}
	if _, err := os.Stat(filepath.Join(dir, engine.DashboardFile)); !os.IsNotExist(err) {
		t.Error("--serve wrote a page")
	}
}

// Flags work after the folder too; a bad address fails at once.
func TestDashboardServeFlags(t *testing.T) {
	dir := t.TempDir()
	var stdout, stderr bytes.Buffer
	if code := run([]string{"dashboard", dir, "--serve", "--addr", "127.0.0.1:99999"}, &stdout, &stderr); code != 1 || !strings.Contains(stderr.String(), "error:") {
		t.Errorf("bad address: exit %d, %s", code, stderr.String())
	}
	if code := run([]string{"dashboard", dir, dir}, &stdout, &stderr); code != 2 {
		t.Errorf("two folders: exit %d", code)
	}
}

func TestDisplayAddr(t *testing.T) {
	for in, want := range map[string]string{"0.0.0.0:8484": "localhost:8484", "[::]:80": "localhost:80", "127.0.0.1:1": "127.0.0.1:1"} {
		a, _ := net.ResolveTCPAddr("tcp", in)
		if got := displayAddr(a); got != want {
			t.Errorf("%s: %s, want %s", in, got, want)
		}
	}
}

// Pause buttons only where only this computer can reach the page, unless
// allowed.
func TestControlOptions(t *testing.T) {
	for _, tc := range []struct {
		addr  string
		allow bool
		want  bool
	}{{"127.0.0.1:8484", false, true}, {"[::1]:8484", false, true}, {"0.0.0.0:8484", false, false}, {"192.168.1.5:80", false, false}, {"0.0.0.0:8484", true, true}} {
		a, _ := net.ResolveTCPAddr("tcp", tc.addr)
		o := controlOptions(a, tc.allow)
		if o.Control != tc.want || (!o.Control && !strings.Contains(o.ControlOffNote, "--allow-control")) {
			t.Errorf("%s allow %v: %+v", tc.addr, tc.allow, o)
		}
	}
}

// The app's dashboard is started once and follows the New folder.
func TestAppDashboard(t *testing.T) {
	serve := appDashboard()
	a, b := t.TempDir(), t.TempDir()
	u1, err := serve(a)
	if err != nil {
		t.Fatal(err)
	}
	u2, err := serve(b)
	if err != nil || u2 != u1 {
		t.Fatalf("second: %s %v (first %s)", u2, err, u1)
	}
	resp, err := http.Get(u1)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), b) {
		t.Error("doesn't follow the folder")
	}
}
