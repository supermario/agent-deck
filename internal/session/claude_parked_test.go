package session

import (
	"os"
	"path/filepath"
	"testing"
)

func writeParkRecord(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "sessions"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "sessions", name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestParkedClaudeSessionID(t *testing.T) {
	old := parkedPIDAliveFn
	parkedPIDAliveFn = func(pid int) bool { return pid != 999 }
	t.Cleanup(func() { parkedPIDAliveFn = old })

	dir := t.TempDir()
	writeParkRecord(t, dir, "10.json", `{"pid":10,"kind":"interactive","sessionId":"aaaa","tmux":"agentdeck_mine_1:@6.%6","parkedJobId":"42e9"}`)
	writeParkRecord(t, dir, "11.json", `{"pid":11,"kind":"bg","sessionId":"42e94d9d-ac6a","jobId":"42e9"}`)
	writeParkRecord(t, dir, "12.json", `{"pid":12,"kind":"interactive","sessionId":"bbbb","tmux":"agentdeck_other_2:@1.%1","parkedJobId":"77"}`)
	writeParkRecord(t, dir, "13.json", `{"pid":13,"kind":"bg","sessionId":"7777","jobId":"77"}`)

	if got := parkedClaudeSessionID([]string{dir}, "agentdeck_mine_1"); got != "42e94d9d-ac6a" {
		t.Fatalf("parked id = %q, want the job's session", got)
	}
	// Another pane's parked job is never ours; a prefix of our name isn't us.
	if got := parkedClaudeSessionID([]string{dir}, "agentdeck_mine"); got != "" {
		t.Fatalf("prefix matched: %q", got)
	}
	// A dead worker is not where the conversation lives.
	writeParkRecord(t, dir, "11.json", `{"pid":999,"kind":"bg","sessionId":"42e94d9d-ac6a","jobId":"42e9"}`)
	if got := parkedClaudeSessionID([]string{dir}, "agentdeck_mine_1"); got != "" {
		t.Fatalf("dead worker credited: %q", got)
	}
	if got := parkedClaudeSessionID([]string{dir}, ""); got != "" {
		t.Fatalf("empty tmux name matched: %q", got)
	}
}
