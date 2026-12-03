package web

import (
	"io"
	"os"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// The session data service also runs inside the TUI, where anything written to
// stderr is painted over the screen and the prompt. Its once-a-minute status
// tally and quiet-recheck lines must go to the log file, not stderr.
func TestStatusDiagnosticsNeverWriteToStderr(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	orig := os.Stderr
	os.Stderr = w
	defer func() { os.Stderr = orig }()

	s := &SessionDataService{}
	now := time.Now()
	s.tallyAt = now.Add(-2 * time.Minute)
	s.tallyRan = 3
	s.logStatusTallyLocked(now)
	s.noteQuietRecheck("inst-1", session.StatusIdle, session.StatusRunning)

	os.Stderr = orig
	_ = w.Close()
	out, _ := io.ReadAll(r)
	if len(out) > 0 {
		t.Fatalf("status diagnostics wrote to stderr: %q", out)
	}
}
