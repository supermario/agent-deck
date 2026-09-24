package ui

import (
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// Remote sessions in the "/" search.
//
// The search filters []*session.Instance and a remote session is a
// RemoteSessionInfo kept in h.remoteSessions, so the two never met: "/" found
// this machine's sessions only. On a deck that pulls in other machines, that
// leaves most of the fleet out of the one place you go to find a session by
// name.
//
// A remote session enters the search as an Instance carrying the fields the
// search actually reads: Title, ProjectPath and Tool are what FilterByQuery
// matches on, Title and Tool are what a result row prints, and Status is what
// the waiting/running/idle filters compare. Doing it this way keeps the search
// component, its filter and its view untouched.
//
// The synthesised Instance is a search-list entry and nothing else. It is never
// stored, started or attached to; selecting one moves the cursor to the real
// remote row, which is what selecting a local result does too.

// remoteSearchIDPrefix marks a search entry as standing for a remote session.
const remoteSearchIDPrefix = "remote:"

// remoteSearchID is the id a remote session carries inside the search list.
// The "remote:<name>:<id>" shape is already how the TUI names remote sessions
// where one string has to identify one (the rename dialog builds the same).
func remoteSearchID(remoteName, sessionID string) string {
	return remoteSearchIDPrefix + remoteName + ":" + sessionID
}

// splitRemoteSearchID reports which remote session an id stands for. ok is
// false for a local session's id, which is what the caller branches on.
func splitRemoteSearchID(id string) (remoteName, sessionID string, ok bool) {
	rest, found := strings.CutPrefix(id, remoteSearchIDPrefix)
	if !found {
		return "", "", false
	}
	name, remoteID, found := strings.Cut(rest, ":")
	if !found || name == "" || remoteID == "" {
		return "", "", false
	}
	return name, remoteID, true
}

// remoteSearchInstance presents one remote session as a search entry.
//
// The title carries the remote's name the way remote sessions are written
// elsewhere in the TUI, so a fleet-wide result list says which machine each row
// is on, and typing a machine's name narrows the search to it.
func remoteSearchInstance(remoteName string, remote session.RemoteSessionInfo) *session.Instance {
	return &session.Instance{
		ID:          remoteSearchID(remoteName, remote.ID),
		Title:       remoteName + "/" + remote.Title,
		ProjectPath: remote.Path,
		GroupPath:   remote.Group,
		Tool:        remote.Tool,
		Status:      session.Status(remote.Status),
	}
}

// searchItems is everything "/" searches: this machine's sessions, then every
// remote session the deck currently knows about. Archived remote sessions are
// left out, matching the list itself.
func (h *Home) searchItems() []*session.Instance {
	items := make([]*session.Instance, 0, len(h.instances))
	items = append(items, h.instances...)

	h.remoteSessionsMu.RLock()
	defer h.remoteSessionsMu.RUnlock()
	for remoteName, remotes := range h.remoteSessions {
		for _, remote := range remotes {
			if remote.Archived {
				continue
			}
			items = append(items, remoteSearchInstance(remoteName, remote))
		}
	}
	return items
}

// focusRemoteSearchResult moves the cursor onto a remote session picked in the
// search, which is what picking a local session does.
//
// A remote row only exists in the flattened list while its remote header is
// open, so a result found inside a folded remote is reached by opening that
// remote's headers and looking again. Other remotes are left as they were.
func (h *Home) focusRemoteSearchResult(remoteName, sessionID string) {
	identity := selectedItemIdentity{
		windowIndex:     -1,
		remoteName:      remoteName,
		remoteSessionID: sessionID,
	}

	h.rebuildFlatItems()
	if h.restoreSelectedItemIdentity(identity) {
		h.syncViewport()
		return
	}

	opened := false
	for _, path := range h.remoteGroupPaths(remoteName) {
		if h.setRemoteGroupCollapsed(remoteName, path, false) {
			opened = true
		}
	}
	if !opened {
		return
	}
	h.rebuildFlatItems()
	if h.restoreSelectedItemIdentity(identity) {
		h.syncViewport()
	}
}
