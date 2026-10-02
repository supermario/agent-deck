package web

import (
	"testing"
	"time"
)

func TestClaudeProjectDir_FlattensSeparatorsAndDots(t *testing.T) {
	cases := map[string]string{
		"/Users/mario/work":                           "-Users-mario-work",
		"/Users/mario/work/.atlas-agent/atlas-item-1": "-Users-mario-work--atlas-agent-atlas-item-1",
		"/Users/me/p/.worktrees/feature-x":            "-Users-me-p--worktrees-feature-x",
		"":                                            "",
	}
	for cwd, want := range cases {
		if got := claudeProjectDir(cwd); got != want {
			t.Errorf("claudeProjectDir(%q) = %q, want %q", cwd, got, want)
		}
	}
}

func TestRemoteRowIdle_PrefersTranscriptOverLastActivity(t *testing.T) {
	now := time.Date(2026, 10, 2, 14, 0, 0, 0, time.UTC)
	row := remoteListRow{
		Path: "/Users/mario/work",
		// The deck's own stamp moves when a session is touched through the
		// deck, so it can sit days behind an agent that is actively writing.
		LastActivityAt: now.Add(-9 * 24 * time.Hour).Format(time.RFC3339),
	}
	mtimes := remoteStockIdleSource{"-Users-mario-work": now.Add(-30 * time.Minute)}

	idle, known := remoteRowIdle(row, mtimes, now)
	if !known {
		t.Fatal("a row with a transcript must report a known idle time")
	}
	if idle != 1800 {
		t.Errorf("idle = %ds, want 1800 (from the transcript, not the 9-day-old stamp)", idle)
	}
}

func TestRemoteRowIdle_FallsBackToLastActivityWithoutTranscript(t *testing.T) {
	now := time.Date(2026, 10, 2, 14, 0, 0, 0, time.UTC)
	row := remoteListRow{Path: "/Users/mario/elsewhere", LastActivityAt: now.Add(-time.Hour).Format(time.RFC3339)}

	idle, known := remoteRowIdle(row, remoteStockIdleSource{}, now)
	if !known || idle != 3600 {
		t.Errorf("idle = %ds known=%v, want 3600 known=true", idle, known)
	}
}

func TestRemoteRowIdle_UnknownWhenNothingDatesTheSession(t *testing.T) {
	now := time.Now()
	if _, known := remoteRowIdle(remoteListRow{Path: "/nope"}, remoteStockIdleSource{}, now); known {
		t.Error("a session with neither a transcript nor a stamp must report unknown, not zero idle")
	}
}
