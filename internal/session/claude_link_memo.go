package session

import "sync"

// claudeLinkMemo remembers, for the life of the process, which Claude
// session id each instance's session_links row was last written for.
//
// Instance.linkedClaudeSessionID keeps confirmClaudeSessionLink to one write
// per id, but only for an instance that lives across hook events, as in the
// TUI. The headless web service rebuilds every instance from storage on each
// snapshot, so that marker always starts empty there, and every snapshot
// rewrote the row of every Claude session (40 or so SQLite upserts, through
// busy-retry, every few seconds). Keyed by instance id, this outlives the
// rebuilt instances.
var claudeLinkMemo sync.Map // instance id -> Claude session id

func claudeLinkRecorded(instanceID, sessionID string) bool {
	v, ok := claudeLinkMemo.Load(instanceID)
	return ok && v.(string) == sessionID
}

func rememberClaudeLink(instanceID, sessionID string) {
	if instanceID != "" && sessionID != "" {
		claudeLinkMemo.Store(instanceID, sessionID)
	}
}

func forgetClaudeLink(instanceID, sessionID string) {
	claudeLinkMemo.CompareAndDelete(instanceID, sessionID)
}
