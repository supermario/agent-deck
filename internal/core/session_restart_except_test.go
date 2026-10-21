package core

import (
	"context"
	"fmt"
	"os/exec"
	"sort"
	"testing"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// restart --all --except leaves the named sessions running and untouched,
// matching by id or by title, and still restarts everything else. A blank
// entry (a stray comma on the command line) must not exclude anything.
func TestSessionRestartAllExceptLeavesNamedSessionsAlone(t *testing.T) {
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Skip("tmux not available")
	}
	byTitle := session.NewInstanceWithTool("launcher", t.TempDir(), "shell")
	byID := session.NewInstanceWithTool("home", t.TempDir(), "shell")
	worker := session.NewInstanceWithTool("worker", t.TempDir(), "shell")
	profile := fmt.Sprintf("_restart_except_%d", time.Now().UnixNano())
	seedStore(t, profile, nil, byTitle, byID, worker)
	t.Cleanup(func() {
		for _, saved := range loadStore(t, profile) {
			if tm := saved.GetTmuxSession(); tm != nil {
				_ = tm.Kill()
			}
		}
	})

	registry := testRegistry(t, Deps{})
	for _, inst := range []*session.Instance{byTitle, byID, worker} {
		if res := registry.Run(context.Background(), IDSessionStart, SessionStartIn{Profile: profile, Session: inst.ID, NoWait: true}); res.Err != nil {
			t.Fatalf("start %s: %v", inst.Title, res.Err)
		}
	}

	var skipped []string
	ctx := WithObserver(context.Background(), func(ev Event) {
		if ev.Kind == EventRestartSkipped && ev.Message == "excluded" {
			skipped = append(skipped, ev.Title)
		}
	})
	out, res := Invoke[SessionRestartOut](ctx, registry, IDSessionRestart, SessionRestartIn{
		Profile: profile,
		All:     true,
		Except:  []string{"launcher", byID.ID, " "},
	})
	if res.Err != nil {
		t.Fatal(res.Err)
	}
	if out.All == nil {
		t.Fatalf("out = %+v, want a restart --all result", out)
	}
	if out.All.Total != 1 || out.All.Restarted != 1 {
		t.Errorf("total=%d restarted=%d, want only the worker counted", out.All.Total, out.All.Restarted)
	}
	var attempted []string
	for _, row := range out.All.Sessions {
		attempted = append(attempted, row.Title)
	}
	if len(attempted) != 1 || attempted[0] != "worker" {
		t.Errorf("attempted %v, want only [worker]", attempted)
	}
	sort.Strings(skipped)
	if fmt.Sprint(skipped) != "[home launcher]" {
		t.Errorf("excluded events for %v, want [home launcher]", skipped)
	}
	for _, saved := range loadStore(t, profile) {
		if saved.Title != "worker" && !saved.Exists() {
			t.Errorf("%s was excluded but is no longer running", saved.Title)
		}
	}
}
