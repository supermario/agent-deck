package session

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

// The sweep memoizes a transcript's successor by size and mtime, but a
// handoff appended later must still be seen.
func TestContinuedInSuccessorMemoSeesALaterHandoff(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "proj")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(dir, "11111111-1111-4111-8111-111111111111.jsonl")
	if err := os.WriteFile(p, []byte(`{"type":"user","message":{"role":"user","content":"hi"}}`+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := continuedInSuccessor(root, p); got != "" {
		t.Fatalf("no handoff yet, got %q", got)
	}
	f, err := os.OpenFile(p, os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	_, _ = f.WriteString(`{"type":"continued-in","continuedInSessionId":"22222222-2222-4222-8222-222222222222"}` + "\n")
	_ = f.Close()
	later := time.Now().Add(2 * time.Second)
	_ = os.Chtimes(p, later, later)
	if got := continuedInSuccessor(root, p); got != "22222222-2222-4222-8222-222222222222" {
		t.Fatalf("handoff appended after the first read was missed: %q", got)
	}
}
