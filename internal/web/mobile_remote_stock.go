package web

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// This file is the controller's answer to a remote that does not speak the
// mobile verbs.
//
// A remote updates itself on its own schedule, so the fleet cannot depend on
// every machine running this fork: a work laptop that took an official release
// overnight dropped 21 sessions off the phone, and the only symptom was rows
// quietly missing. Everything here is built from commands a stock agent-deck
// has always had - `list --json`, `session show` - plus reading the transcript
// file those commands point at. The rows are thinner than the verb's (a stock
// binary cannot tell us what it never computed), but the machine stays in the
// fleet and its sessions stay readable and repliable.

// remoteListRow is the part of `agent-deck list --json` this controller can
// turn into a phone row. Fields the stock listing does not carry (needs-input,
// overlay priority) are left at their zero value rather than guessed.
type remoteListRow struct {
	ID             string `json:"id"`
	Title          string `json:"title"`
	Group          string `json:"group"`
	Tool           string `json:"tool"`
	Status         string `json:"status"`
	Substate       string `json:"substate"`
	Archived       bool   `json:"archived"`
	LastActivityAt string `json:"last_activity_at"`
	Path           string `json:"path"`
}

// decodeRemoteListRows reads a stock session listing, dropping archived rows.
// Shared by the phone and the desktop overlay, which need the same rows and
// differ only in what they render from them.
func decodeRemoteListRows(out []byte, name string) ([]remoteListRow, error) {
	trimmed := strings.TrimSpace(string(out))
	if trimmed == "" {
		return nil, fmt.Errorf("empty session list from %s", name)
	}
	if trimmed[0] != '[' {
		return nil, fmt.Errorf("unreadable session list from %s", name)
	}
	var rows []remoteListRow
	if err := json.Unmarshal([]byte(trimmed), &rows); err != nil {
		return nil, fmt.Errorf("parse session list from %s: %w", name, err)
	}
	live := make([]remoteListRow, 0, len(rows))
	for _, row := range rows {
		if !row.Archived {
			live = append(live, row)
		}
	}
	return live, nil
}

// parseRemoteListSessions turns a stock session listing into phone rows,
// deriving idle time from last activity the way the local path derives it from
// a transcript. The derivation is coarser: last activity moves when the session
// is touched, not only when a turn completes, so a countdown built on it can
// read a little young.
func parseRemoteListSessions(out []byte, name string, now time.Time) ([]mobileSession, error) {
	rows, err := decodeRemoteListRows(out, name)
	if err != nil {
		return nil, err
	}

	sessions := make([]mobileSession, 0, len(rows))
	for _, row := range rows {
		m := mobileSession{
			ID:          remoteMobileID(name, row.ID),
			Title:       row.Title,
			Group:       row.Group,
			Tool:        row.Tool,
			Status:      row.Status,
			Substate:    row.Substate,
			Host:        name,
			TTLSeconds:  cacheTTL(mapToolName(row.Tool)),
			IdleSeconds: 1 << 30,
		}
		running := strings.EqualFold(row.Status, "running")
		ts, err := time.Parse(time.RFC3339, row.LastActivityAt)
		switch {
		case err == nil && !ts.IsZero():
			if since := now.Sub(ts); running && since < liveTurnWindow {
				m.IsActive, m.IdleSeconds = true, 0
			} else {
				m.IdleSeconds = int(since.Seconds())
			}
		case running:
			m.IsActive, m.IdleSeconds = true, 0
		default:
			// Same contract as the local path's unknown case: sort last, and
			// show no countdown rather than a made-up one.
			m.TTLSeconds = 0
		}
		sessions = append(sessions, m)
	}
	return sessions, nil
}

// claudeSessionIDPattern matches the id `session show` prints. Anchored and
// narrow because it is interpolated into a remote shell command below.
var claudeSessionIDPattern = regexp.MustCompile(`session_id=([0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12})`)

// parseSessionShow reads the fields this controller needs out of the stock
// `session show` output.
func parseSessionShow(out string) (title, status, claudeID string) {
	if m := claudeSessionIDPattern.FindStringSubmatch(out); len(m) == 2 {
		claudeID = m[1]
	}
	for _, line := range strings.Split(out, "\n") {
		field, value, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		value = strings.TrimSpace(value)
		switch strings.TrimSpace(field) {
		case "Session":
			title = value
		case "Status":
			// Printed with a spinner glyph ("◐ waiting"); the word is the part
			// the phone shares with a local row.
			fields := strings.Fields(value)
			if len(fields) > 0 {
				status = fields[len(fields)-1]
			}
		}
	}
	return title, status, claudeID
}

// remoteTranscriptMirrorDir holds local copies of remote transcripts. They are
// mirrors of files owned elsewhere, so they live in the temp dir and may be
// deleted at any time; the next read refetches whatever is missing.
func remoteTranscriptMirrorDir() string {
	return filepath.Join(os.TempDir(), "agent-deck-remote-transcripts")
}

// mirrorRemoteTranscript keeps a local copy of one remote transcript and
// returns its path.
//
// The copy is kept at a stable path so the existing transcript cache treats it
// exactly like a local file: it parses the new bytes and nothing else. Only
// the bytes this machine does not have are fetched, which is what keeps an
// open conversation cheap to poll - these files reach tens of megabytes, and
// re-reading one every few seconds over SSH would not be viable.
//
// Appending assumes the remote file only ever grows, which is how agent
// transcripts are written. A file that came back shorter is taken whole, so a
// rolled or replaced transcript corrects itself rather than being spliced onto
// the stale copy.
func mirrorRemoteTranscript(ctx context.Context, runner *session.SSHRunner, remoteName, claudeID, remotePath string) (string, error) {
	dir := remoteTranscriptMirrorDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	local := filepath.Join(dir, remoteName+"-"+claudeID+".jsonl")

	var have int64
	if fi, err := os.Stat(local); err == nil {
		have = fi.Size()
	}

	quoted := session.ShellQuote(remotePath)
	sizeOut, err := runner.RunShell(ctx, "wc -c < "+quoted)
	if err != nil {
		return "", err
	}
	remoteSize, err := strconv.ParseInt(strings.TrimSpace(string(sizeOut)), 10, 64)
	if err != nil {
		return "", fmt.Errorf("transcript size on %s: %w", remoteName, err)
	}

	switch {
	case have > 0 && remoteSize == have:
		return local, nil
	case have > 0 && remoteSize > have:
		data, err := runner.RunShell(ctx, fmt.Sprintf("tail -c +%d %s", have+1, quoted))
		if err != nil {
			return "", err
		}
		f, err := os.OpenFile(local, os.O_WRONLY|os.O_APPEND, 0o600)
		if err != nil {
			return "", err
		}
		defer func() { _ = f.Close() }()
		if _, err := f.Write(data); err != nil {
			return "", err
		}
		return local, nil
	default:
		data, err := runner.RunShell(ctx, "cat "+quoted)
		if err != nil {
			return "", err
		}
		if err := os.WriteFile(local, data, 0o600); err != nil {
			return "", err
		}
		return local, nil
	}
}

// remoteTranscriptFromStockCLI renders a remote conversation using only
// commands every agent-deck version has, for a remote without the mobile verb.
func remoteTranscriptFromStockCLI(ctx context.Context, runner *session.SSHRunner, remoteName, remoteID string, afterIndex int) (mobileTranscriptResponse, error) {
	resp := mobileTranscriptResponse{ID: remoteID, Turns: []mobileTurn{}}

	showOut, err := runner.Run(ctx, "session", "show", remoteID)
	if err != nil {
		return resp, err
	}
	title, status, claudeID := parseSessionShow(string(showOut))
	resp.Title, resp.Status = title, status
	if claudeID == "" {
		// No agent transcript to read (never started, or a non-Claude tool).
		// An empty conversation is the honest answer; the session still opens
		// and can still be replied to.
		return resp, nil
	}

	// The remote knows where its own transcripts live; asking it to find the
	// file beats reconstructing the path from a tilde-abbreviated cwd, and it
	// covers both the personal and work config dirs.
	//
	// find, not a glob: the remote's login shell runs this, and zsh aborts the
	// whole command when any glob matches nothing ("no matches found"). A
	// machine with no work config dir would therefore report no transcript for
	// every session on it, including the ones sitting right there in the
	// personal dir. find just skips a directory it cannot read.
	find := fmt.Sprintf(
		"find ~/.claude/projects ~/.claude-work/projects -maxdepth 2 -name %s 2>/dev/null | head -1",
		session.ShellQuote(claudeID+".jsonl"))
	pathOut, err := runner.RunShell(ctx, find)
	if err != nil {
		return resp, err
	}
	remotePath := strings.TrimSpace(string(pathOut))
	if remotePath == "" {
		return resp, nil
	}

	local, err := mirrorRemoteTranscript(ctx, runner, remoteName, claudeID, remotePath)
	if err != nil {
		return resp, err
	}

	all, meta := cachedTranscript(local, "claude")
	resp.Total = len(all)
	if meta.ModelID != "" {
		resp.Model = modelDisplayName(meta.ModelID)
		resp.ContextTokens = meta.ContextTokens
		resp.ContextWindow = resolveContextWindow(meta, "")
	}
	switch {
	case afterIndex <= 0:
		resp.Turns = all
	case afterIndex <= len(all):
		resp.Turns = all[afterIndex:]
	}
	return resp, nil
}
