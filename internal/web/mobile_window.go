package web

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// The phone opens a conversation on its last few exchanges rather than its
// whole history: a long session is thousands of records and megabytes of
// JSON, which froze the WebView. The window is counted in user messages
// (the "major turns" you scroll by), and the phone asks for more as you
// scroll up.

const compactRole = "compact"

// compactSummaryPrefix opens every summary Claude Code writes when it
// compacts. Used to spot one in a transcript parsed by a deck that predates
// the isCompactSummary check (a remote on an older build).
const compactSummaryPrefix = "This session is being continued from a previous conversation"

func compactTurn(ts string) mobileTurn {
	return mobileTurn{Role: compactRole, TS: ts, TsMs: parseTsMs(ts), Tools: []mobileToolRef{}}
}

// markCompactions turns any leftover summary (from a deck that predates the
// isCompactSummary check) into a marker. It never drops a turn: indexes are
// the remote's, and the phone asks for deltas by them.
func markCompactions(turns []mobileTurn) []mobileTurn {
	for i, t := range turns {
		if t.Role == "user" && strings.HasPrefix(strings.TrimSpace(t.Text), compactSummaryPrefix) {
			turns[i] = compactTurn(t.TS)
		}
	}
	return turns
}

// windowStart is the index of the tailUsers-th user message before end, so
// all[start:end] holds the last tailUsers exchanges. 0 when there are fewer.
func windowStart(all []mobileTurn, end, tailUsers int) int {
	seen := 0
	for i := end - 1; i >= 0; i-- {
		if all[i].Role == "user" {
			seen++
			if seen == tailUsers {
				return i
			}
		}
	}
	return 0
}

// applyMobileWindow narrows a full transcript response to a window. before > 0
// asks for the exchanges before that index (scrolling up); otherwise the tail.
// Offset is the index of the first returned turn, so the phone can keep asking
// for deltas by absolute index. A delta (afterIndex > 0) is left alone.
func applyMobileWindow(resp *mobileTranscriptResponse, afterIndex, before, tailUsers int) {
	if afterIndex > 0 || tailUsers <= 0 || resp.Offset != 0 {
		return
	}
	all := resp.Turns
	end := len(all)
	if before > 0 && before < end {
		end = before
	}
	start := windowStart(all, end, tailUsers)
	resp.Turns = all[start:end]
	resp.Offset = start
}

// capMobileWindow trims a windowed response to its last maxTurns turns, so a
// few tool-heavy exchanges (hundreds of assistant records) still open on a
// handful of messages. The phone asks for the rest by Offset as it scrolls
// up. A delta, an unwindowed response, or maxTurns <= 0 is left alone.
func capMobileWindow(resp *mobileTranscriptResponse, afterIndex, tailUsers, maxTurns int) {
	if afterIndex > 0 || tailUsers <= 0 || maxTurns <= 0 || len(resp.Turns) <= maxTurns {
		return
	}
	cut := len(resp.Turns) - maxTurns
	resp.Turns = resp.Turns[cut:]
	resp.Offset += cut
}

// mobileActivity says what the agent is doing right now, for the phone's
// "working" strip: the hook status (authoritative for running or waiting)
// plus the transcript's last record (which tool, or still thinking).
type mobileActivity struct {
	State   string `json:"state"`             // working, waiting, idle
	Label   string `json:"label,omitempty"`   // "Bash: go build", "Thinking", "Writing"
	SinceMs int64  `json:"sinceMs,omitempty"` // when the current turn started
	AtMs    int64  `json:"atMs,omitempty"`    // when the hook last reported
}

type hookSnapshot struct {
	Status string `json:"status"`
	Event  string `json:"event"`
	Ts     int64  `json:"ts"`
}

func readHookSnapshot(instanceID string) (hookSnapshot, bool) {
	var hs hookSnapshot
	if instanceID == "" || strings.ContainsAny(instanceID, `/\`) {
		return hs, false
	}
	data, err := os.ReadFile(filepath.Join(session.GetHooksDir(), instanceID+".json"))
	if err != nil || len(data) > 64*1024 || json.Unmarshal(data, &hs) != nil {
		return hs, false
	}
	return hs, true
}

// hookFreshness bounds how long a "running" hook sample is believed without a
// newer event. A turn that has made no tool call for this long is more likely
// a session that died mid-turn than one still working.
const hookFreshness = 30 * time.Minute

func buildMobileActivity(inst *session.Instance, all []mobileTurn) *mobileActivity {
	hs, ok := readHookSnapshot(inst.ID)
	status := strings.ToLower(string(inst.Status))
	atMs := int64(0)
	if ok {
		status = hs.Status
		atMs = hs.Ts * 1000
		if status == "running" && time.Since(time.Unix(hs.Ts, 0)) > hookFreshness {
			status = "idle"
		}
	}
	act := &mobileActivity{State: "idle", AtMs: atMs}
	// agent-deck says "waiting" for any finished turn (its "your move"), so
	// only a permission prompt counts as the agent waiting on Mario; a turn
	// that simply ended is idle.
	switch {
	case status == "running":
		act.State = "working"
	case status == "waiting" && ok && hs.Event == "PermissionRequest":
		act.State = "waiting"
	default:
		return act
	}

	var last *mobileTurn
	for i := len(all) - 1; i >= 0; i-- {
		if all[i].Role == "user" {
			act.SinceMs = all[i].TsMs
			break
		}
		if last == nil && all[i].Role == "assistant" {
			last = &all[i]
		}
	}
	if act.State == "waiting" {
		if ok && hs.Event == "PermissionRequest" && last != nil && len(last.Tools) > 0 {
			act.Label = "Needs permission: " + toolLabel(last.Tools[len(last.Tools)-1])
		}
		return act
	}
	switch {
	case ok && hs.Event == "UserPromptSubmit", last == nil:
		act.Label = "Thinking"
	case len(last.Tools) > 0 && (!ok || hs.Event == "PreToolUse"):
		act.Label = toolLabel(last.Tools[len(last.Tools)-1])
	case len(last.Tools) > 0:
		act.Label = "Thinking"
	default:
		act.Label = "Writing"
	}
	return act
}

func toolLabel(t mobileToolRef) string {
	if t.Summary == "" {
		return t.Name
	}
	return t.Name + ": " + t.Summary
}
