package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"time"

	"github.com/philng/file-compare/engine"
)

const dashboardUsage = `Usage: filecompare dashboard [--serve [--addr HOST:PORT]] NEW

Rebuilds NEW/%s from the telemetry that every encode and estimate
into NEW records in NEW/%s: where the time goes (searching,
full encodes, quality checks), what searching each file saves over reusing
its batch group's CRF, and how close the estimates and the samples came
(size, encode time, and sampled VMAF against the whole file's). Encodes and
estimates rebuild it themselves, after every file; nothing leaves this machine.

With --serve it writes nothing: it serves the dashboard at
http://HOST:PORT/ and reads the telemetry again on every reload, so
refreshing the page always shows the latest, also while an encode runs.
Stop it with Ctrl+C. The default address only takes connections from this
computer; use --addr 0.0.0.0:%d to open it from others (on a headless
server, say).

`

// defaultDashPort is the port --serve listens on unless told otherwise.
const defaultDashPort = 8484

func runDashboard(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("filecompare dashboard", flag.ContinueOnError)
	fs.SetOutput(stderr)
	serve := fs.Bool("serve", false, "serve the dashboard, re-reading the telemetry on every reload, instead of writing it")
	addr := fs.String("addr", fmt.Sprintf("127.0.0.1:%d", defaultDashPort), "with --serve, the address to listen on")
	fs.Usage = func() {
		fmt.Fprintf(stderr, dashboardUsage, engine.DashboardFile, engine.TelemetryFile, defaultDashPort)
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		return 2
	}
	// Flags may come after NEW too.
	var dirs []string
	for fs.NArg() > 0 {
		dirs = append(dirs, fs.Arg(0))
		if err := fs.Parse(fs.Args()[1:]); err != nil {
			return 2
		}
	}
	if len(dirs) != 1 {
		fs.Usage()
		return 2
	}
	dir := dirs[0]
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		fmt.Fprintf(stderr, "error: %s is not a folder\n", dir)
		return 1
	}
	if *serve {
		ln, err := net.Listen("tcp", *addr)
		if err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
		defer stop()
		if err := serveDashboard(ctx, ln, dir, stdout); err != nil {
			fmt.Fprintln(stderr, "error:", err)
			return 1
		}
		return 0
	}
	path, err := engine.WriteDashboard(dir, time.Now())
	if err != nil {
		fmt.Fprintln(stderr, "error: writing the dashboard:", err)
		return 1
	}
	fmt.Fprintln(stdout, "Dashboard:", path)
	return 0
}

// serveDashboard serves dir's dashboard on ln until ctx ends.
func serveDashboard(ctx context.Context, ln net.Listener, dir string, stdout io.Writer) error {
	srv := &http.Server{Handler: engine.DashboardHandler(dir), ReadHeaderTimeout: 10 * time.Second}
	fmt.Fprintf(stdout, "Dashboard: http://%s/  (reload the page for the latest; Ctrl+C to stop)\n", displayAddr(ln.Addr()))
	done := make(chan error, 1)
	go func() { done <- srv.Serve(ln) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	shut, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = srv.Shutdown(shut)
	if err := <-done; err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

// displayAddr is a listening address as a browser can open it: a
// wildcard host shows as localhost.
func displayAddr(a net.Addr) string {
	host, port, err := net.SplitHostPort(a.String())
	if err != nil {
		return a.String()
	}
	if ip := net.ParseIP(host); ip != nil && ip.IsUnspecified() {
		host = "localhost"
	}
	return net.JoinHostPort(host, port)
}
