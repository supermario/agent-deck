package web

// Opt-in profiling for the web server: AGENTDECK_PPROF=127.0.0.1:6060 serves
// net/http/pprof on that address (loopback only), so a CPU spike can be
// profiled in place instead of guessed at from `sample`, which can't walk Go
// stacks. Off unless the variable is set.

import (
	"net/http"
	_ "net/http/pprof" // #nosec G108 -- served only when AGENTDECK_PPROF names a loopback address
	"os"
	"strings"
	"time"
)

func init() {
	addr := strings.TrimSpace(os.Getenv("AGENTDECK_PPROF"))
	if addr == "" || !(strings.HasPrefix(addr, "127.0.0.1:") || strings.HasPrefix(addr, "localhost:")) {
		return
	}
	srv := &http.Server{Addr: addr, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.ListenAndServe() }()
}
