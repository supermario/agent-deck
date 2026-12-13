package web

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/logging"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

var mobileLog = logging.ForComponent(logging.CompWeb)

// Other machines' sessions on the phone.
//
// The mobile API serves this machine's sessions, which on a multi-machine deck
// is a fraction of what there is to answer. A remote session reaches the phone
// the same way it reaches the overlay: the controller asks each remote for the
// rows it would serve itself, over SSH, and merges them.
//
// The rows come from `agent-deck mobile-sessions --json` on the remote rather
// than from `list --json`, so idle seconds, cache TTL, needs-input and priority
// are computed there, by the same code that computes them here, against that
// machine's own transcripts and hook state. The wire type is identical; only
// Host and the id differ.
//
// Fetches never block a request. The phone's list is a cache read, refreshed in
// the background, because a slow or sleeping host must not be able to hold up
// the list of sessions on every other machine.

const (
	// How often a remote is re-asked for its sessions.
	remoteMobileInterval = 15 * time.Second
	// How long one fetch may take before it is abandoned.
	remoteMobileTimeout = 20 * time.Second
	// How long a remote's last good answer is still served. A laptop that
	// sleeps for a minute should not drop off the phone; one that is genuinely
	// gone should not linger forever.
	remoteMobileMaxStale = 5 * time.Minute
)

// remoteMobileIDPrefix marks a session id as belonging to another machine.
// Shared shape with the TUI's remote rows: "remote:<name>:<id>".
const remoteMobileIDPrefix = "remote:"

// remoteMobileID is how the phone addresses a session on another machine. Every
// mobile endpoint takes an id, so carrying the remote's name inside it is what
// lets a transcript request or a message find its way to the right host without
// a second parameter the client would have to know to send.
func remoteMobileID(remoteName, sessionID string) string {
	return remoteMobileIDPrefix + remoteName + ":" + sessionID
}

// splitRemoteMobileID reports which machine and session an id refers to. ok is
// false for a local session's id, which is what every handler branches on.
func splitRemoteMobileID(id string) (remoteName, sessionID string, ok bool) {
	rest, found := strings.CutPrefix(id, remoteMobileIDPrefix)
	if !found {
		return "", "", false
	}
	name, remoteID, found := strings.Cut(rest, ":")
	if !found || name == "" || remoteID == "" {
		return "", "", false
	}
	return name, remoteID, true
}

// buildMobileSessions turns this machine's session snapshot into the rows the
// mobile API serves. Extracted from the handler so the CLI verb a controller
// runs over SSH produces exactly the same rows, rather than a second rendering
// of the same idea that could drift from it.
func buildMobileSessions(menuData MenuDataLoader, hooks func() map[string]*session.HookStatus) ([]mobileSession, error) {
	if menuData == nil {
		return nil, fmt.Errorf("menu data is unavailable")
	}
	snapshot, err := menuData.LoadMenuSnapshot()
	if err != nil {
		return nil, err
	}
	refreshSnapshotHookStatuses(snapshot, hooks)

	priorities := sessionPriorities()
	now := time.Now()

	out := []mobileSession{}
	for _, item := range snapshot.Items {
		if item.Session == nil {
			continue
		}
		se := item.Session
		idle, ttl, active, needsInput := mobileSessionActivity(se, now)
		out = append(out, mobileSession{
			ID:          se.ID,
			Title:       se.Title,
			Group:       se.GroupPath,
			Tool:        se.Tool,
			Status:      string(se.Status),
			Substate:    se.Substate,
			IdleSeconds: idle,
			TTLSeconds:  ttl,
			IsActive:    active,
			NeedsInput:  needsInput,
			Priority:    priorities[se.ID],
		})
	}
	return out, nil
}

// BuildMobileSessionsJSON renders this machine's mobile rows for a controller
// asking over SSH. Same bytes the HTTP endpoint would serve for this machine.
func BuildMobileSessionsJSON(profile string) ([]byte, error) {
	sessions, err := buildMobileSessions(NewSessionDataService(profile), defaultLoadHookStatuses)
	if err != nil {
		return nil, err
	}
	return json.MarshalIndent(sessions, "", "  ")
}

type remoteMobileEntry struct {
	sessions  []mobileSession
	fetchedAt time.Time // last SUCCESSFUL fetch
	inFlight  bool
	lastTry   time.Time
	lastErr   string // last reported failure, logged on change only
}

type remoteMobileCache struct {
	mu      sync.Mutex
	entries map[string]*remoteMobileEntry
}

func (c *remoteMobileCache) entry(name string) *remoteMobileEntry {
	if c.entries == nil {
		c.entries = map[string]*remoteMobileEntry{}
	}
	if c.entries[name] == nil {
		c.entries[name] = &remoteMobileEntry{}
	}
	return c.entries[name]
}

// remoteMobileSessions returns the cached rows for every configured remote and
// starts the refreshes that are due. It never waits on SSH: the phone's list
// must stay as fast as it is for this machine alone.
func (s *Server) remoteMobileSessions(ctx context.Context) []mobileSession {
	config, err := session.LoadUserConfig()
	if err != nil || config == nil || len(config.Remotes) == 0 {
		return nil
	}

	now := time.Now()
	var out []mobileSession

	s.remoteMobile.mu.Lock()
	defer s.remoteMobile.mu.Unlock()
	names := make([]string, 0, len(config.Remotes))
	for name := range config.Remotes {
		names = append(names, name)
	}
	sort.Strings(names)

	for _, name := range names {
		entry := s.remoteMobile.entry(name)
		if shouldRefreshRemoteMobile(entry, now) {
			entry.inFlight = true
			entry.lastTry = now
			go s.fetchRemoteMobile(ctx, name, config.Remotes[name])
		}
		if entry.fetchedAt.IsZero() || now.Sub(entry.fetchedAt) > remoteMobileMaxStale {
			continue
		}
		out = append(out, entry.sessions...)
	}
	return out
}

// shouldRefreshRemoteMobile reports whether a remote is due to be re-asked.
// Caller holds the cache lock.
func shouldRefreshRemoteMobile(entry *remoteMobileEntry, now time.Time) bool {
	if entry.inFlight {
		return false
	}
	if entry.lastTry.IsZero() {
		return true
	}
	return now.Sub(entry.lastTry) >= remoteMobileInterval
}

// fetchRemoteMobile asks one remote for its rows and stores them. Runs in its
// own goroutine; errors leave the previous answer in place until it goes stale.
func (s *Server) fetchRemoteMobile(ctx context.Context, name string, rc session.RemoteConfig) {
	fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), remoteMobileTimeout)
	defer cancel()

	sessions, err := fetchRemoteMobileSessions(fetchCtx, name, rc)

	s.remoteMobile.mu.Lock()
	defer s.remoteMobile.mu.Unlock()
	entry := s.remoteMobile.entry(name)
	entry.inFlight = false
	if err != nil {
		if msg := err.Error(); msg != entry.lastErr {
			entry.lastErr = msg
			mobileLog.Debug("remote_mobile_fetch_failed",
				slog.String("remote", name), slog.String("error", msg))
		}
		return
	}
	entry.lastErr = ""
	entry.sessions = sessions
	entry.fetchedAt = time.Now()
}

// fetchRemoteMobileSessions runs the mobile-sessions verb on one remote and
// relabels the rows with the name this controller knows that machine as.
func fetchRemoteMobileSessions(ctx context.Context, name string, rc session.RemoteConfig) ([]mobileSession, error) {
	runner := session.NewSSHRunner(name, rc)
	out, err := runner.Run(ctx, "mobile-sessions", "--json")
	if err == nil {
		sessions, parseErr := parseRemoteMobileSessions(out, name)
		if parseErr != nil {
			return nil, parseErr
		}
		if sessions != nil {
			return sessions, nil
		}
	}
	// No verb on that machine. A remote runs whatever version it updated
	// itself to overnight, and the fleet cannot require this fork of all of
	// them: when a work laptop took an official release, 21 sessions left the
	// phone with no symptom beyond rows quietly missing. Stock commands give a
	// thinner row (see mobile_remote_stock.go) and keep the machine present.
	listOut, listErr := runner.Run(ctx, "list", "--json")
	if listErr != nil {
		if err != nil {
			return nil, err
		}
		return nil, listErr
	}
	return parseRemoteListSessions(listOut, name, time.Now())
}

// parseRemoteMobileSessions decodes one remote's reply, stamps each row with
// the machine it came from, and rewrites its id into the addressable form.
func parseRemoteMobileSessions(out []byte, name string) ([]mobileSession, error) {
	trimmed := strings.TrimSpace(string(out))
	if trimmed == "" {
		// Reported rather than swallowed: an empty reply is indistinguishable
		// from a transport that answered successfully with nothing, which is
		// exactly how a whole machine goes missing without anyone noticing.
		return nil, fmt.Errorf("empty session list from %s", name)
	}
	if trimmed[0] != '[' {
		// A remote too old for the verb prints usage, and a login shell can
		// prepend banners. Not an error: that machine contributes nothing until
		// it is updated.
		return nil, nil
	}
	var sessions []mobileSession
	if err := json.Unmarshal([]byte(trimmed), &sessions); err != nil {
		return nil, fmt.Errorf("parse session list from %s: %w", name, err)
	}
	for i := range sessions {
		sessions[i].Host = name
		sessions[i].ID = remoteMobileID(name, sessions[i].ID)
	}
	return sessions, nil
}

// remoteRunnerFor resolves the SSH runner for a remote by the name embedded in
// a session id, or reports that no such remote is configured.
func remoteRunnerFor(name string) (*session.SSHRunner, error) {
	config, err := session.LoadUserConfig()
	if err != nil || config == nil {
		return nil, fmt.Errorf("could not load the remote configuration")
	}
	rc, ok := config.Remotes[name]
	if !ok {
		return nil, fmt.Errorf("no remote named %q is configured", name)
	}
	return session.NewSSHRunner(name, rc), nil
}

// buildMobileTranscript renders one session's conversation in the shape the
// phone reads. Shared by the HTTP handler and the CLI verb a controller runs
// over SSH, so a remote conversation is rendered by the machine that owns the
// transcript rather than reconstructed from a copy of it.
func buildMobileTranscript(inst *session.Instance, afterIndex int) mobileTranscriptResponse {
	resp := mobileTranscriptResponse{
		ID:     inst.ID,
		Title:  inst.Title,
		Status: string(inst.Status),
		Turns:  []mobileTurn{},
	}

	// Resolve strictly by this session's own ID under its own config dir. We do
	// NOT fall back to "newest .jsonl in the cwd": sessions routinely share a
	// working directory, and newest-in-cwd collapses a just-opened session onto
	// whichever sibling was written most recently. If this session has no
	// resolvable transcript yet, an empty result is the honest answer, not a
	// sibling's history.
	path := inst.GetTranscriptPathForInstance()
	if path == "" {
		return resp
	}

	all, meta := cachedTranscript(path, inst.Tool)
	resp.Total = len(all)
	resp.Activity = buildMobileActivity(inst, all)
	if meta.ModelID != "" {
		resp.Model = modelDisplayName(meta.ModelID)
		resp.ContextTokens = meta.ContextTokens
		resp.ContextWindow = resolveContextWindow(meta, claudeSettingsModel(inst))
	}
	switch {
	case afterIndex <= 0:
		resp.Turns = all
	case afterIndex <= len(all):
		resp.Turns = all[afterIndex:]
	}
	// afterIndex > len(all): the client is ahead (a roll); leaving Turns empty
	// makes it refetch once it sees total below its own count.
	return resp
}

// loadInstanceForProfile finds one session in a profile's registry, for the CLI
// paths that have no Server to ask.
func loadInstanceForProfile(profile, id string) (*session.Instance, error) {
	storage, err := session.NewStorageWithProfile(session.GetEffectiveProfile(profile))
	if err != nil {
		return nil, err
	}
	defer func() { _ = storage.Close() }()

	instances, _, err := storage.LoadWithGroups()
	if err != nil {
		return nil, err
	}
	for _, inst := range instances {
		if inst.ID == id {
			return inst, nil
		}
	}
	return nil, nil
}

// BuildMobileTranscriptJSON renders one of this machine's conversations for a
// controller asking over SSH.
func BuildMobileTranscriptJSON(profile, id string, afterIndex int) ([]byte, error) {
	inst, err := loadInstanceForProfile(profile, id)
	if err != nil {
		return nil, err
	}
	if inst == nil {
		return nil, fmt.Errorf("no session %q on this machine", id)
	}
	inst.RefreshLiveSessionIDs()
	return json.Marshal(buildMobileTranscript(inst, afterIndex))
}

// serveRemoteTranscript proxies a transcript request to the machine that owns
// the conversation and passes its answer straight through: the response is the
// same wire type either way, so the phone cannot tell the difference beyond the
// id it asked with.
//
// This one does block on SSH, unlike the session list. Opening a conversation
// is a deliberate act with a spinner behind it, and answering it from a cache
// would mean showing a conversation that has since moved on.
func (s *Server) serveRemoteTranscript(w http.ResponseWriter, r *http.Request, remoteName, remoteID, afterIndex string, window func(*mobileTranscriptResponse)) {
	runner, err := remoteRunnerFor(remoteName)
	if err != nil {
		writeMobileError(w, http.StatusNotFound, err.Error())
		return
	}

	args := remoteTranscriptArgs(remoteID, afterIndex)

	ctx, cancel := context.WithTimeout(r.Context(), remoteMobileTimeout)
	defer cancel()

	out, err := runner.Run(ctx, args...)
	trimmed := strings.TrimSpace(string(out))
	if err != nil || trimmed == "" || trimmed[0] != '{' {
		// Same reasoning as the session list: a remote without the verb should
		// still open, using only commands every version has.
		after := 0
		if afterIndex != "" {
			if n, convErr := strconv.Atoi(afterIndex); convErr == nil {
				after = n
			}
		}
		resp, stockErr := remoteTranscriptFromStockCLI(ctx, runner, remoteName, remoteID, after)
		if stockErr == nil {
			resp.ID = remoteMobileID(remoteName, remoteID)
			resp.Turns = markCompactions(resp.Turns)
			window(&resp)
			writeJSON(w, http.StatusOK, resp)
			return
		}
		detail := stockErr
		if err != nil {
			detail = err
		}
		mobileLog.Debug("remote_transcript_failed",
			slog.String("remote", remoteName), slog.String("error", detail.Error()))
		writeMobileError(w, http.StatusBadGateway, fmt.Sprintf("could not reach %s: %v", remoteName, detail))
		return
	}

	var resp mobileTranscriptResponse
	if err := json.Unmarshal([]byte(trimmed), &resp); err != nil {
		writeMobileError(w, http.StatusBadGateway, fmt.Sprintf("could not read %s's transcript: %v", remoteName, err))
		return
	}
	// The phone addresses this conversation by the id it asked with, so the id
	// that comes back has to be the addressable one, not the remote's local one.
	resp.ID = remoteMobileID(remoteName, resp.ID)
	resp.Turns = markCompactions(resp.Turns)
	window(&resp)
	writeJSON(w, http.StatusOK, resp)
}

// remoteTranscriptArgs is the remote deck's command for a transcript. --after
// goes before the id: Go's flag parsing stops at the first plain argument, so a
// flag after it is silently dropped, and the remote answered every poll with
// the whole conversation. The phone appended that to what it held, saw more
// turns than the total, took it for a /clear and reloaded, every few seconds.
func remoteTranscriptArgs(remoteID, afterIndex string) []string {
	if afterIndex == "" {
		return []string{"mobile-transcript", remoteID}
	}
	return []string{"mobile-transcript", "--after", afterIndex, remoteID}
}

// sendToRemoteSession hands a message to the deck that owns the session.
//
// That deck does the same work this one does for a local session: it restarts a
// dead session and waits for the agent to be ready before typing. Doing it
// there rather than reimplementing it here is the point; the controller only
// carries the text.
func (s *Server) sendToRemoteSession(w http.ResponseWriter, r *http.Request, remoteName, remoteID, text string) {
	runner, err := remoteRunnerFor(remoteName)
	if err != nil {
		writeMobileError(w, http.StatusNotFound, err.Error())
		return
	}

	// Acked immediately and delivered in the background, matching the local
	// path: the phone has already echoed the message, and waiting on a remote
	// restart would leave the composer hanging for seconds.
	go func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), remoteSendTimeout)
		defer cancel()
		if _, err := runner.RunCommand(ctx, "session", "send", remoteID, text); err != nil {
			mobileLog.Warn("remote_send_failed",
				slog.String("remote", remoteName),
				slog.String("session", remoteID),
				slog.String("error", err.Error()))
		}
	}()
	writeJSON(w, http.StatusOK, map[string]any{"ok": true, "host": remoteName})
}

// remoteSendTimeout bounds delivering one message to another machine. Longer
// than a list fetch: the remote may have to restart the session and wait for
// the agent to accept input before it can type.
const remoteSendTimeout = 2 * time.Minute
