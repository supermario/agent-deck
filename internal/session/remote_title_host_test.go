package session

import (
	"bytes"
	"testing"
)

func TestRemoteTitleHostRewrite(t *testing.T) {
	const title = "[workday-poc] workday-rmit-cred-check"
	tests := []struct {
		name string
		in   string
		want string
	}{
		{"osc 0 ended by BEL", "\x1b]0;" + title + "\x07", "\x1b]0;wbtmbp: " + title + "\x07"},
		{"osc 2 ended by ST", "\x1b]2;" + title + "\x1b\\", "\x1b]2;wbtmbp: " + title + "\x1b\\"},
		{"osc 1 icon name", "\x1b]1;" + title + "\x07", "\x1b]1;wbtmbp: " + title + "\x07"},
		{"title between output", "a\x1b[1mb\x1b]2;x\x07c", "a\x1b[1mb\x1b]2;wbtmbp: x\x07c"},
		{"two titles", "\x1b]2;one\x07\x1b]2;two\x07", "\x1b]2;wbtmbp: one\x07\x1b]2;wbtmbp: two\x07"},
		{"empty title left empty", "\x1b]2;\x07\x1b]0;\x1b\\", "\x1b]2;\x07\x1b]0;\x1b\\"},
		{"plain output", "hello world\r\n", "hello world\r\n"},
		{"other escapes", "\x1b[22;2t\x1b]52;c;aGk=\x07\x1b]7;file:///x\x07\x1bM", "\x1b[22;2t\x1b]52;c;aGk=\x07\x1b]7;file:///x\x07\x1bM"},
		{"double escape", "\x1b\x1b]2;t\x07", "\x1b\x1b]2;wbtmbp: t\x07"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := string(newRemoteTitleHost("wbtmbp").rewrite([]byte(tt.in))); got != tt.want {
				t.Fatalf("rewrite(%q) = %q, want %q", tt.in, got, tt.want)
			}
			// Chunk boundaries anywhere must not change the result.
			for cut := 0; cut <= len(tt.in); cut++ {
				h := newRemoteTitleHost("wbtmbp")
				got := string(h.rewrite([]byte(tt.in[:cut]))) + string(h.rewrite([]byte(tt.in[cut:])))
				if got != tt.want {
					t.Fatalf("split at %d: got %q, want %q", cut, got, tt.want)
				}
			}
		})
	}
}

func TestRemoteTitleHostEmptyName(t *testing.T) {
	if h := newRemoteTitleHost(""); h != nil {
		t.Fatalf("newRemoteTitleHost(\"\") = %+v, want nil", h)
	}
	if h := newRemoteTitleHost("bad\x1b]name"); string(h.prefix) != "bad ]name: " {
		t.Fatalf("control bytes kept in prefix %q", h.prefix)
	}
}

// The remote's tmux sets "[project] name" (set-titles-string); through a
// remote attach it reaches the terminal as "<remote>: [project] name", and a
// local attach (no remote name) passes it through unchanged.
func TestAttachOutputTitleNamesRemoteHost(t *testing.T) {
	const remoteTitle = "\x1b]0;[workday-poc] workday-rmit-cred-check\x07"

	var remote bytes.Buffer
	ro := &attachOutput{w: &remote, title: newRemoteTitleHost("wbtmbp")}
	if n, err := ro.Write([]byte(remoteTitle)); err != nil || n != len(remoteTitle) {
		t.Fatalf("Write = %d, %v", n, err)
	}
	if got, want := remote.String(), "\x1b]0;wbtmbp: [workday-poc] workday-rmit-cred-check\x07"; got != want {
		t.Fatalf("remote attach title = %q, want %q", got, want)
	}

	var local bytes.Buffer
	lo := &attachOutput{w: &local, title: newRemoteTitleHost("")}
	_, _ = lo.Write([]byte(remoteTitle))
	if got := local.String(); got != remoteTitle {
		t.Fatalf("attach without a remote name = %q, want %q unchanged", got, remoteTitle)
	}
}
