package web

import (
	"context"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// The desktop overlay's version of mobile_remote_stock.go: rows for a remote
// that does not have the overlay-snapshot command, built from stock output.
//
// The snapshot verb exists because several fields can only be computed on the
// machine itself, and that is still true - a stock remote cannot report its
// pane counts, its needs-input markers or its own attention priorities, and
// none of those are guessed here. What it can do is say which sessions exist
// and when each one's agent last wrote, which is what decides whether a row
// appears at all.

// remoteStockIdleSource is the transcript mtimes of one remote, keyed by the
// project directory Claude stores them under.
type remoteStockIdleSource map[string]time.Time

// findRemoteTranscriptMTimes asks a remote for the modification time of every
// agent transcript it holds, in one round trip.
//
// The BSD and GNU forms of stat take different flags, so both are attempted;
// the remotes here are macOS, but a Linux box joining the fleet should not
// silently lose its idle times.
const findRemoteTranscriptMTimes = `find ~/.claude/projects ~/.claude-work/projects -maxdepth 2 -name '*.jsonl' -print0 2>/dev/null | ` +
	`(xargs -0 stat -f '%m %N' 2>/dev/null || xargs -0 stat -c '%Y %n' 2>/dev/null)`

// remoteTranscriptMTimes returns, per project directory, the newest transcript
// write time on that remote.
//
// Newest-in-directory rather than per-session is deliberate: it is exactly what
// this overlay already does for local rows, so a remote row ages the same way
// a local one does. The phone needs the stricter per-session reading (sessions
// share a working directory, and it lists them all), which is why it resolves
// a specific transcript instead.
func remoteTranscriptMTimes(ctx context.Context, runner *session.SSHRunner) remoteStockIdleSource {
	out, err := runner.RunShell(ctx, findRemoteTranscriptMTimes)
	if err != nil {
		// Best effort: without this the rows fall back to last-activity, which
		// is coarser but still shows the machine.
		return nil
	}
	newest := remoteStockIdleSource{}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		secs, path, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		epoch, convErr := strconv.ParseInt(strings.TrimSpace(secs), 10, 64)
		if convErr != nil {
			continue
		}
		dir := filepath.Base(filepath.Dir(strings.TrimSpace(path)))
		if dir == "" {
			continue
		}
		when := time.Unix(epoch, 0)
		if cur, seen := newest[dir]; !seen || when.After(cur) {
			newest[dir] = when
		}
	}
	return newest
}

// claudeProjectDir is the directory name Claude stores a working directory's
// transcripts under: the absolute path with each separator and dot flattened to
// a dash, so /Users/me/work/.atlas-agent/x becomes -Users-me-work--atlas-agent-x.
func claudeProjectDir(cwd string) string {
	if cwd == "" {
		return ""
	}
	return strings.NewReplacer("/", "-", ".", "-").Replace(cwd)
}

// remoteRowIdle reports how long a remote session has been idle, preferring the
// transcript write time over the deck's own last-activity stamp.
//
// last_activity_at moves when a session is touched through the deck, not when
// its agent writes, so it lags badly: a work session written to an hour ago
// read as three days idle, which is past every retention window the overlay
// has. Rows that pass the filter on that basis are the ones a person was just
// working in, so getting it wrong empties the list of exactly what matters.
func remoteRowIdle(row remoteListRow, mtimes remoteStockIdleSource, now time.Time) (int, bool) {
	if dir := claudeProjectDir(row.Path); dir != "" {
		if when, ok := mtimes[dir]; ok {
			return int(now.Sub(when).Seconds()), true
		}
	}
	if ts, err := time.Parse(time.RFC3339, row.LastActivityAt); err == nil && !ts.IsZero() {
		return int(now.Sub(ts).Seconds()), true
	}
	return 0, false
}

// fetchRemoteOverlaySessionsStock builds overlay rows for a remote without the
// snapshot command, using only `list --json` and the transcript mtimes above.
func fetchRemoteOverlaySessionsStock(ctx context.Context, runner *session.SSHRunner, name string, now time.Time) ([]overlaySession, error) {
	listOut, err := runner.Run(ctx, "list", "--json")
	if err != nil {
		return nil, err
	}
	rows, err := decodeRemoteListRows(listOut, name)
	if err != nil {
		return nil, err
	}
	mtimes := remoteTranscriptMTimes(ctx, runner)

	sessions := make([]overlaySession, 0, len(rows))
	for _, row := range rows {
		idle, known := remoteRowIdle(row, mtimes, now)
		isActive := strings.EqualFold(row.Status, "running") &&
			known && time.Duration(idle)*time.Second < liveTurnWindow
		switch {
		case !known:
			// Nothing to date this session by. Showing it would put a row with
			// no countdown at the top of a list ordered by recency.
			continue
		case !isActive && time.Duration(idle)*time.Second > remoteOverlayMaxIdle:
			continue
		}
		if isActive {
			idle = 0
		}
		tool := mapToolName(row.Tool)
		sessions = append(sessions, overlaySession{
			SessionID: row.ID,
			Tool:      tool,
			CWD:       row.Path,
			IdleSecs:  idle,
			TTLSecs:   cacheTTL(tool),
			Summary:   row.Title,
			IsActive:  isActive,
			Host:      name,
			// OpenCmd, NeedsInput, pane counts and Priority stay zero: a stock
			// listing carries none of them, and the overlay reads an empty open
			// command as "not clickable" rather than running something wrong.
		})
	}
	return sessions, nil
}
