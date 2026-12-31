package web

import "testing"

func turnsOf(roles ...string) []mobileTurn {
	out := make([]mobileTurn, len(roles))
	for i, r := range roles {
		out[i] = mobileTurn{Role: r}
	}
	return out
}

func TestApplyMobileWindowTail(t *testing.T) {
	all := turnsOf("user", "assistant", "user", "assistant", "assistant", "user", "assistant")
	resp := mobileTranscriptResponse{Turns: all, Total: len(all)}
	applyMobileWindow(&resp, 0, 0, 2)
	if resp.Offset != 2 || len(resp.Turns) != 5 {
		t.Fatalf("tail 2: offset %d len %d, want 2 and 5", resp.Offset, len(resp.Turns))
	}

	resp = mobileTranscriptResponse{Turns: all, Total: len(all)}
	applyMobileWindow(&resp, 0, 2, 2)
	if resp.Offset != 0 || len(resp.Turns) != 2 {
		t.Fatalf("before 2: offset %d len %d, want 0 and 2", resp.Offset, len(resp.Turns))
	}

	resp = mobileTranscriptResponse{Turns: all[3:], Total: len(all)}
	applyMobileWindow(&resp, 3, 0, 2)
	if resp.Offset != 0 || len(resp.Turns) != 4 {
		t.Fatalf("a delta must pass through untouched")
	}
}

func TestCompactSummaryBecomesMarker(t *testing.T) {
	line := []byte(`{"type":"user","timestamp":"2026-09-23T13:31:55.798Z","isCompactSummary":true,"message":{"role":"user","content":"This session is being continued from a previous conversation that ran out of context. Summary: lots"}}` + "\n")
	turn, ok := parseTurnLine(line)
	if !ok || turn.Role != compactRole || turn.Text != "" {
		t.Fatalf("got %+v ok=%v, want an empty compact marker", turn, ok)
	}
	old := markCompactions([]mobileTurn{{Role: "user", Text: compactSummaryPrefix + " that ran out"}, {Role: "assistant", Text: "hi"}})
	if old[0].Role != compactRole || len(old) != 2 {
		t.Fatalf("an older deck's summary should become a marker in place: %+v", old)
	}
}

func TestRequestBlobIsNotATurn(t *testing.T) {
	line := []byte(`{"type":"api-request-blob","hash":"x","message":{"role":"user","content":"This session is being continued from a previous conversation"}}` + "\n")
	if _, ok := parseTurnLine(line); ok {
		t.Fatal("an api-request-blob record must not become a turn")
	}
}

func TestAttentionConductorsAreNeverPushed(t *testing.T) {
	for _, title := range []string{"conductor-attention-work", "conductor-attention-personal", "conductor-attention-work (wbtmbp)"} {
		if !silentVoiceSession(title) {
			t.Errorf("%q should not push", title)
		}
	}
	if silentVoiceSession("Bento-agentdeck-mobile") {
		t.Error("an ordinary session should still push")
	}
}

func TestCapMobileWindow(t *testing.T) {
	all := turnsOf("user", "assistant", "assistant", "assistant", "assistant", "user", "assistant")
	resp := mobileTranscriptResponse{Turns: all, Total: len(all)}
	applyMobileWindow(&resp, 0, 0, 2)
	capMobileWindow(&resp, 0, 2, 3)
	if resp.Offset != 4 || len(resp.Turns) != 3 {
		t.Fatalf("cap 3: offset %d len %d, want 4 and 3", resp.Offset, len(resp.Turns))
	}

	// Scrolling up: the cap keeps the turns just before `before`.
	resp = mobileTranscriptResponse{Turns: all, Total: len(all)}
	applyMobileWindow(&resp, 0, 4, 2)
	capMobileWindow(&resp, 0, 2, 2)
	if resp.Offset != 2 || len(resp.Turns) != 2 {
		t.Fatalf("before 4 cap 2: offset %d len %d, want 2 and 2", resp.Offset, len(resp.Turns))
	}

	// No cap asked, or a delta: untouched.
	resp = mobileTranscriptResponse{Turns: all, Total: len(all)}
	capMobileWindow(&resp, 0, 2, 0)
	capMobileWindow(&resp, 3, 2, 1)
	if resp.Offset != 0 || len(resp.Turns) != len(all) {
		t.Fatalf("uncapped response changed")
	}
}
