package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/philng/file-compare/engine"
)

const dashboardUsage = `Usage: filecompare dashboard NEW

Rebuilds NEW/%s from the telemetry that every encode and estimate
into NEW records in NEW/%s: where the time goes (searching,
full encodes, quality checks), what searching each file saves over reusing
its batch group's CRF, and how close the estimates and the samples came
(size, encode time, and sampled VMAF against the whole file's). Encodes and
estimates rebuild it themselves; nothing leaves this machine.
`

func runDashboard(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("filecompare dashboard", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() { fmt.Fprintf(stderr, dashboardUsage, engine.DashboardFile, engine.TelemetryFile) }
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() != 1 {
		fs.Usage()
		return 2
	}
	dir := fs.Arg(0)
	if st, err := os.Stat(dir); err != nil || !st.IsDir() {
		fmt.Fprintf(stderr, "error: %s is not a folder\n", dir)
		return 1
	}
	path, err := engine.WriteDashboard(dir, time.Now())
	if err != nil {
		fmt.Fprintln(stderr, "error: writing the dashboard:", err)
		return 1
	}
	fmt.Fprintln(stdout, "Dashboard:", path)
	return 0
}
