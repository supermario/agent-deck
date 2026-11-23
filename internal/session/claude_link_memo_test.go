package session

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The headless web service rebuilds every instance from storage on each
// snapshot. A rebuilt instance confirming the same Claude id must not write
// the session_links row again: the row is removed behind the process's back
// here, and a second, fresh instance with the same id must leave it removed.
func TestConfirmClaudeSessionLink_RebuiltInstanceDoesNotRewrite(t *testing.T) {
	const profile = "_test_recall_links_memo"
	_, storage := bootstrapDaemonProfile(t, profile)
	db := storage.GetDB()

	projDir := filepath.Join(os.Getenv("HOME"), "realproject")
	if err := os.MkdirAll(projDir, 0o755); err != nil {
		t.Fatal(err)
	}
	const minted = "44444444-4444-4444-8444-444444444444"
	fresh := func() *Instance {
		return &Instance{
			ID: "inst-recall-memo", Title: "memo", ProjectPath: projDir, GroupPath: DefaultGroupPath,
			Tool: "claude", Status: StatusRunning, CreatedAt: time.Now(), ClaudeSessionID: minted,
		}
	}
	first := fresh()
	if err := storage.SaveWithGroups([]*Instance{first}, nil); err != nil {
		t.Fatal(err)
	}
	first.UpdateHookStatus(&HookStatus{Status: "waiting", SessionID: minted, Event: "Stop", UpdatedAt: time.Now(), Cwd: projDir})
	if links, _ := db.ListSessionLinks(first.ID); len(links) != 1 {
		t.Fatalf("first confirmation: links = %+v, want one", links)
	}

	if _, err := db.RetractSessionLink(first.ID, "claude", minted); err != nil {
		t.Fatal(err)
	}
	second := fresh()
	second.UpdateHookStatus(&HookStatus{Status: "waiting", SessionID: minted, Event: "Stop", UpdatedAt: time.Now(), Cwd: projDir})
	if links, _ := db.ListSessionLinks(second.ID); len(links) != 0 {
		t.Fatalf("a rebuilt instance rewrote the link: %+v", links)
	}
}
