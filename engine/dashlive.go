package engine

import (
	"context"
	"fmt"
	"net"
	"net/http"
	"sync"
	"time"
)

// DashboardServer serves the dashboard of one New folder at a time, on
// this computer only, for front ends that start it themselves (the app's
// encode screens). The folder can change while it runs (SetRoot).
type DashboardServer struct {
	srv *http.Server
	url string

	opts DashboardServeOptions

	mu       sync.Mutex
	root     string
	handlers map[string]http.Handler
}

// DashboardPort is the port the dashboard is served on when it's free.
const DashboardPort = 8484

// StartDashboardServer starts serving on 127.0.0.1, on DashboardPort if
// it's free, else on any free port. Pause controls are on, as only this
// computer can reach it; opts adds the queue (Queue, QueueOptions).
func StartDashboardServer(opts DashboardServeOptions) (*DashboardServer, error) {
	opts.Control, opts.ControlOffNote = true, ""
	ln, err := net.Listen("tcp", fmt.Sprintf("127.0.0.1:%d", DashboardPort))
	if err != nil {
		if ln, err = net.Listen("tcp", "127.0.0.1:0"); err != nil {
			return nil, err
		}
	}
	d := &DashboardServer{url: "http://" + ln.Addr().String() + "/", opts: opts, handlers: map[string]http.Handler{}}
	d.srv = &http.Server{Handler: d, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = d.srv.Serve(ln) }()
	return d, nil
}

// URL is the dashboard's address, e.g. "http://127.0.0.1:8484/".
func (d *DashboardServer) URL() string { return d.url }

// SetRoot serves newRoot's dashboard from now on.
func (d *DashboardServer) SetRoot(newRoot string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.root = newRoot
	if d.handlers[newRoot] == nil {
		d.handlers[newRoot] = DashboardHandler(newRoot, d.opts)
	}
}

func (d *DashboardServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	d.mu.Lock()
	h := d.handlers[d.root]
	d.mu.Unlock()
	if h == nil {
		http.Error(w, "no folder chosen yet", http.StatusServiceUnavailable)
		return
	}
	h.ServeHTTP(w, r)
}

// Close stops serving.
func (d *DashboardServer) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	return d.srv.Shutdown(ctx)
}
