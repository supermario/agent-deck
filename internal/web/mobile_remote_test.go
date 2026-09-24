package web

import (
	"testing"
	"time"
)

func TestRemoteMobileID_RoundTrips(t *testing.T) {
	name, id, ok := splitRemoteMobileID(remoteMobileID("wbtmbp", "fb4df1f0-1787901210"))
	if !ok || name != "wbtmbp" || id != "fb4df1f0-1787901210" {
		t.Fatalf("got %q, %q, %v", name, id, ok)
	}
}

// A local session id must never be read as remote: that would send a local
// request out over SSH to a machine that has never heard of it.
func TestSplitRemoteMobileID_RejectsLocalAndMalformed(t *testing.T) {
	for _, id := range []string{
		"c53088a8-1784146826", // an ordinary local id
		"",
		"remote:",
		"remote:wbtmbp",
		"remote::abc",
		"remote:wbtmbp:",
		"notremote:wbtmbp:abc",
	} {
		if _, _, ok := splitRemoteMobileID(id); ok {
			t.Errorf("splitRemoteMobileID(%q) accepted; it must stay local", id)
		}
	}
}

// Rows arrive carrying the remote's own local ids, which mean nothing to the
// phone. Each has to come back addressable and marked with its machine.
func TestParseRemoteMobileSessions_TagsHostAndRewritesIDs(t *testing.T) {
	out := []byte(`[
	  {"id":"abc","title":"launcher","tool":"claude","status":"waiting","idleSeconds":12},
	  {"id":"def","title":"other","tool":"claude","status":"idle","idleSeconds":99}
	]`)

	sessions, err := parseRemoteMobileSessions(out, "wbtmbp")
	if err != nil {
		t.Fatal(err)
	}
	if len(sessions) != 2 {
		t.Fatalf("got %d sessions, want 2", len(sessions))
	}
	if sessions[0].Host != "wbtmbp" || sessions[1].Host != "wbtmbp" {
		t.Errorf("rows must carry the machine they came from: %+v", sessions)
	}
	if sessions[0].ID != "remote:wbtmbp:abc" {
		t.Errorf("id = %q, want the addressable form", sessions[0].ID)
	}
	// Everything the phone renders must survive the trip.
	if sessions[0].Title != "launcher" || sessions[0].IdleSeconds != 12 || sessions[0].Status != "waiting" {
		t.Errorf("row lost fields in transit: %+v", sessions[0])
	}
}

// An empty reply is indistinguishable from a transport that succeeded with
// nothing, which is exactly how a whole machine disappears unnoticed.
func TestParseRemoteMobileSessions_EmptyReplyIsAnError(t *testing.T) {
	if _, err := parseRemoteMobileSessions([]byte("   "), "wbtmbp"); err == nil {
		t.Error("an empty reply must be reported, not read as no sessions")
	}
}

// A remote too old for the verb prints usage, and a login shell can prepend a
// banner. That machine contributes nothing until it is updated; it is not a
// failure worth surfacing.
func TestParseRemoteMobileSessions_NonJSONIsQuietlyEmpty(t *testing.T) {
	sessions, err := parseRemoteMobileSessions([]byte("Usage: agent-deck ...\n"), "wbtmbp")
	if err != nil {
		t.Errorf("unexpected error: %v", err)
	}
	if len(sessions) != 0 {
		t.Errorf("got %d sessions, want none", len(sessions))
	}
}

func TestShouldRefreshRemoteMobile(t *testing.T) {
	now := time.Now()

	if !shouldRefreshRemoteMobile(&remoteMobileEntry{}, now) {
		t.Error("a remote never asked must be asked")
	}
	if shouldRefreshRemoteMobile(&remoteMobileEntry{inFlight: true, lastTry: now.Add(-time.Hour)}, now) {
		t.Error("a fetch already running must not be started again")
	}
	if shouldRefreshRemoteMobile(&remoteMobileEntry{lastTry: now.Add(-time.Second)}, now) {
		t.Error("asked a moment ago, so not yet due")
	}
	if !shouldRefreshRemoteMobile(&remoteMobileEntry{lastTry: now.Add(-remoteMobileInterval - time.Second)}, now) {
		t.Error("past the interval, so due")
	}
}

// A machine that has gone quiet keeps its rows for a while (a sleeping laptop
// should not vanish mid-scroll) and then drops off rather than lingering.
func TestRemoteMobileStaleness(t *testing.T) {
	now := time.Now()
	fresh := &remoteMobileEntry{fetchedAt: now.Add(-time.Minute)}
	stale := &remoteMobileEntry{fetchedAt: now.Add(-remoteMobileMaxStale - time.Minute)}

	if now.Sub(fresh.fetchedAt) > remoteMobileMaxStale {
		t.Error("a minute-old answer must still be served")
	}
	if now.Sub(stale.fetchedAt) <= remoteMobileMaxStale {
		t.Error("an answer past the window must not be served")
	}
}
