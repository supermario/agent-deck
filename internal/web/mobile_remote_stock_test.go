package web

import (
	"fmt"
	"testing"
	"time"
)

func TestParseRemoteListSessions_MapsStockListingToPhoneRows(t *testing.T) {
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	body := fmt.Sprintf(`[
	  {"id":"abc-1","title":"launcher","group":"my-sessions","tool":"claude",
	   "status":"waiting","substate":"idle-at-empty-prompt","archived":false,
	   "last_activity_at":%q},
	  {"id":"def-2","title":"archived one","tool":"claude","status":"waiting","archived":true,
	   "last_activity_at":%q}
	]`, now.Add(-10*time.Minute).Format(time.RFC3339), now.Format(time.RFC3339))

	got, err := parseRemoteListSessions([]byte(body), "wbtmbp", now)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if len(got) != 1 {
		t.Fatalf("archived rows must be dropped, got %d rows", len(got))
	}
	row := got[0]
	if row.ID != "remote:wbtmbp:abc-1" {
		t.Errorf("id must be addressable from the phone, got %q", row.ID)
	}
	if row.Host != "wbtmbp" {
		t.Errorf("host = %q, want wbtmbp", row.Host)
	}
	if row.IdleSeconds != 600 {
		t.Errorf("idle seconds = %d, want 600 (derived from last activity)", row.IdleSeconds)
	}
	if row.IsActive {
		t.Error("a waiting session is not mid-turn")
	}
	if row.TTLSeconds == 0 {
		t.Error("a row with known activity should carry its tool's cache TTL")
	}
	if row.NeedsInput {
		t.Error("stock listings cannot report needs-input; it must not be invented")
	}
}

func TestParseRemoteListSessions_RunningSessionIsActiveWithoutIdleTime(t *testing.T) {
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	body := fmt.Sprintf(`[{"id":"abc-1","title":"busy","tool":"claude","status":"running",
	  "last_activity_at":%q}]`, now.Add(-5*time.Second).Format(time.RFC3339))

	got, err := parseRemoteListSessions([]byte(body), "wbtmbp", now)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if !got[0].IsActive || got[0].IdleSeconds != 0 {
		t.Errorf("a session mid-turn must read active with no idle time, got active=%v idle=%d",
			got[0].IsActive, got[0].IdleSeconds)
	}
}

func TestParseRemoteListSessions_UnknownActivitySortsLastWithoutCountdown(t *testing.T) {
	now := time.Date(2026, 10, 1, 12, 0, 0, 0, time.UTC)
	body := `[{"id":"abc-1","title":"never ran","tool":"claude","status":"waiting","last_activity_at":""}]`

	got, err := parseRemoteListSessions([]byte(body), "wbtmbp", now)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if got[0].IdleSeconds != 1<<30 {
		t.Errorf("unknown activity must use the sentinel so the row sorts last, got %d", got[0].IdleSeconds)
	}
	if got[0].TTLSeconds != 0 {
		t.Error("a row with no known activity must show no countdown")
	}
}

func TestParseRemoteListSessions_RejectsNonListing(t *testing.T) {
	now := time.Now()
	for _, body := range []string{"", "Usage: agent-deck list", "{}"} {
		if _, err := parseRemoteListSessions([]byte(body), "wbtmbp", now); err == nil {
			t.Errorf("a reply that is not a session list must be reported, not read as empty: %q", body)
		}
	}
}

func TestParseSessionShow_ExtractsTitleStatusAndTranscriptID(t *testing.T) {
	out := `Session: launcher
Profile: 
ID:      fb4df1f0-1787901210
Status:  ◐ waiting
Path:    ~/work
Group:   my-sessions
Tool:    claude
Claude:  session_id=000a271c-e594-44da-90aa-f3bd193627c0 (can fork: yes)
Created: 2026-08-28 17:13:30`

	title, status, claudeID := parseSessionShow(out)
	if title != "launcher" {
		t.Errorf("title = %q, want launcher", title)
	}
	if status != "waiting" {
		t.Errorf("status = %q, want waiting (the glyph is not part of it)", status)
	}
	if claudeID != "000a271c-e594-44da-90aa-f3bd193627c0" {
		t.Errorf("claude session id = %q", claudeID)
	}
}

func TestParseSessionShow_NoTranscriptIDWhenSessionNeverRan(t *testing.T) {
	out := "Session: fresh\nStatus:  waiting\nTool:    claude\n"
	_, _, claudeID := parseSessionShow(out)
	if claudeID != "" {
		t.Errorf("a session with no transcript must report no id, got %q", claudeID)
	}
}
