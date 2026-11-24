package web

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func claudeLine(role, text string) string {
	return fmt.Sprintf(`{"type":%q,"timestamp":"2026-11-24T00:00:00Z","message":{"role":%q,"content":[{"type":"text","text":%q}]}}`+"\n", role, role, text)
}

func TestLastAssistantTextTailMatchesFullParse(t *testing.T) {
	dir := t.TempDir()
	cases := map[string]string{
		"short": claudeLine("user", "hi") + claudeLine("assistant", "first") +
			claudeLine("user", "again") + claudeLine("assistant", "latest reply"),
		// The last assistant text sits behind more than one window of user records.
		"buried": claudeLine("assistant", "buried reply") +
			strings.Repeat(claudeLine("user", strings.Repeat("x", 1000)), 600),
		// A record still being written at the end is ignored, as the full parse does.
		"partial": claudeLine("assistant", "done reply") + `{"type":"assistant","message":{"role":"assis`,
		"none":    claudeLine("user", "only the user"),
		"empty":   "",
	}
	for name, body := range cases {
		path := filepath.Join(dir, name+".jsonl")
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		want := lastAssistantText(cachedTranscriptTurns(path, "claude"))
		if got := lastAssistantTextTail(path, "claude"); got != want {
			t.Errorf("%s: tail %q, full parse %q", name, got, want)
		}
	}
}
