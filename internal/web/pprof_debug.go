package web

// Opt-in profiling for the web server: AGENTDECK_PPROF=127.0.0.1:6060 serves
// net/http/pprof on that address (loopback only), so a CPU spike can be
// profiled in place instead of guessed at from `sample`, which can't walk Go
// stacks. Off unless the variable is set.

import (
	"net/http"
	_ "net/http/pprof" // registers /debug/pprof on http.DefaultServeMux
	"os"
	"strings"
)

func init() {
	addr := strings.TrimSpace(os.Getenv("AGENTDECK_PPROF"))
	if addr == "" || !(strings.HasPrefix(addr, "127.0.0.1:") || strings.HasPrefix(addr, "localhost:")) {
		return
	}
	go func() { _ = http.ListenAndServe(addr, nil) }()
}
