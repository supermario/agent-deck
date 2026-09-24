package ui

import (
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

func TestRemoteSearchID_RoundTrips(t *testing.T) {
	id := remoteSearchID("wbtmbp", "1789-abc")
	name, sessionID, ok := splitRemoteSearchID(id)
	if !ok || name != "wbtmbp" || sessionID != "1789-abc" {
		t.Fatalf("split(%q) = %q, %q, %v", id, name, sessionID, ok)
	}
}

// A local session's id must never be mistaken for a remote one: that would
// send a local result down the remote path and lose the cursor move.
func TestSplitRemoteSearchID_RejectsLocalAndMalformed(t *testing.T) {
	for _, id := range []string{
		"1789715099-abc",            // an ordinary local id
		"",                          //
		"remote:",                   // no remote, no session
		"remote:wbtmbp",             // no session
		"remote::1789-abc",          // no remote name
		"remote:wbtmbp:",            // no session id
		"notremote:wbtmbp:1789-abc", //
	} {
		if _, _, ok := splitRemoteSearchID(id); ok {
			t.Errorf("splitRemoteSearchID(%q) accepted; it must not be treated as remote", id)
		}
	}
}

// The synthesised entry has to carry exactly the fields the search reads:
// FilterByQuery matches title/path/tool, the row prints title and tool, and the
// status filters compare Status.
func TestRemoteSearchInstance_CarriesTheFieldsSearchReads(t *testing.T) {
	got := remoteSearchInstance("wbtmbp", session.RemoteSessionInfo{
		ID:     "1789-abc",
		Title:  "atlas-item-4064",
		Path:   "/Users/mario/work",
		Group:  "work",
		Tool:   "claude",
		Status: "waiting",
	})

	if got.Title != "wbtmbp/atlas-item-4064" {
		t.Errorf("title = %q, want the remote's name in front of it", got.Title)
	}
	if got.ProjectPath != "/Users/mario/work" || got.Tool != "claude" || got.GroupPath != "work" {
		t.Errorf("fields the filter reads are wrong: %+v", got)
	}
	if got.Status != session.StatusWaiting {
		t.Errorf("status = %q, want waiting so status filters include remote rows", got.Status)
	}
	if _, _, ok := splitRemoteSearchID(got.ID); !ok {
		t.Errorf("id %q must be recognisable as remote", got.ID)
	}
}

// The point of the change: "/" searches the fleet, not just this machine.
func TestSearchItems_IncludesRemoteSessions(t *testing.T) {
	h := &Home{
		instances: []*session.Instance{{ID: "local-1", Title: "local-one", Tool: "claude"}},
		remoteSessions: map[string][]session.RemoteSessionInfo{
			"wbtmbp": {
				{ID: "r1", Title: "work-thing", Tool: "claude"},
				{ID: "r2", Title: "archived-thing", Tool: "claude", Archived: true},
			},
			"homeserver": {{ID: "r3", Title: "home-thing", Tool: "codex"}},
		},
	}

	titles := map[string]bool{}
	for _, item := range h.searchItems() {
		titles[item.Title] = true
	}

	for _, want := range []string{"local-one", "wbtmbp/work-thing", "homeserver/home-thing"} {
		if !titles[want] {
			t.Errorf("search list is missing %q: %v", want, titles)
		}
	}
	if titles["wbtmbp/archived-thing"] {
		t.Error("an archived remote session must not appear in the search list")
	}
}

// Typing a machine's name narrows the fleet-wide list to that machine, which is
// what putting the remote's name in the title buys.
func TestSearchItems_FilterByRemoteName(t *testing.T) {
	h := &Home{
		instances: []*session.Instance{{ID: "local-1", Title: "local-one", Tool: "claude"}},
		remoteSessions: map[string][]session.RemoteSessionInfo{
			"wbtmbp":     {{ID: "r1", Title: "work-thing", Tool: "claude"}},
			"homeserver": {{ID: "r3", Title: "home-thing", Tool: "codex"}},
		},
	}

	got := session.FilterByQuery(h.searchItems(), "wbtmbp")
	if len(got) != 1 || got[0].Title != "wbtmbp/work-thing" {
		t.Fatalf("filtering by the remote's name gave %d results: %+v", len(got), got)
	}
}
