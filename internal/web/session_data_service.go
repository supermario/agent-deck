package web

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"hash/fnv"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/fswatch"
	"github.com/asheshgoplani/agent-deck/internal/logging"
	"github.com/asheshgoplani/agent-deck/internal/session"
	"github.com/asheshgoplani/agent-deck/internal/tmux"
	"golang.org/x/sync/errgroup"
)

var hookStatusLog = logging.ForComponent(logging.CompWeb)

type storageLoader interface {
	LoadWithGroups() ([]*session.Instance, []*session.GroupData, error)
	GetUpdatedAt() (time.Time, error)
	Close() error
	// Profile returns the profile name actually opened — which, per the
	// #1790 guard inside NewStorageWithProfile, may differ from the raw
	// name requested (e.g. an unrecognized CLAUDE_CONFIG_DIR-inferred name
	// falls back to the configured default). See NewSessionDataService.
	Profile() string
}

type storageOpener func(profile string) (storageLoader, error)

// SessionDataService loads profile session data and transforms it into web-friendly DTOs.
type SessionDataService struct {
	// profileMu guards profile — LoadMenuSnapshot/LoadArchivedMenuSnapshot
	// can be called concurrently (HTTP handlers + the push-service poller
	// share one SessionDataService), and resolveAndOpenStorage writes the
	// resolved name back to profile on every call (#1822 F3 follow-up:
	// Codex found this was an unsynchronized data race).
	profileMu        sync.Mutex
	profile          string
	openStorage      storageOpener
	now              func() time.Time
	refreshLiveState bool
	loadHookStatuses func() map[string]*session.HookStatus
	// Test seams for the menu status pass; zero values mean the defaults
	// (refreshMenuTmuxCaches, menuCacheRefreshAge).
	refreshTmuxCaches func()
	cacheRefreshAge   time.Duration
	// quietStatus lets a reload skip the tmux probes of a session whose hook
	// says waiting/idle (or a non-Claude session with no hook record) and
	// whose pane has not moved (#3273).
	quietStatus quietStatusMemo

	// statusMu guards lastStatusRefresh, which records when each session last
	// had its live status re-read. See statusRefreshInterval.
	statusMu          sync.Mutex
	lastStatusRefresh map[string]time.Time
	// lastStatusActivity is the tmux window_activity seen at that re-read.
	// A pane with no output since then can't have changed state, so it waits
	// for statusQuietRecheck instead of statusRefreshInterval.
	lastStatusActivity map[string]int64
	// lastStatusHook is the hook record seen at the previous build: a change
	// in it makes a session's re-read due at once (hookMoved).
	lastStatusHook map[string]session.HookStatus

	// loadMu serializes LoadMenuSnapshot, which keeps the loaded sessions
	// between builds (see loadedReuseFor) and refreshes them in place.
	loadMu        sync.Mutex
	loaded        []*session.Instance
	loadedGroups  []*session.GroupData
	loadedRev     int64
	loadedProfile string
	loadedAt      time.Time

	// Status re-read tallies, logged once a minute (status_refresh_tally).
	tallyRan, tallyQuiet, tallyRecent, tallyNoActivity int
	// Quiet re-checks run, and how many of them found a different status:
	// the evidence for whether the quiet re-check is needed at all.
	tallyQuietRan, tallyQuietChanged int
	tallyAt                          time.Time
}

// loadedReuseFor bounds how long kept sessions are reused while the storage
// revision (last_modified) stands still: a safety net for any write that
// doesn't bump it. Reloading every session from the database on every build
// (every few seconds while the phone polls) was the largest idle cost left.
const loadedReuseFor = 30 * time.Second

// statusRefreshInterval bounds how often one session's live status is re-read
// during a snapshot build.
//
// UpdateStatus does real tmux work per session (measured at 50-85ms each on a
// deck with ~100 sessions). A snapshot build re-read every session every time,
// so a build cost 5-8 seconds, and since a build holds the menu snapshot mutex
// the whole time, everything reading that snapshot (the phone's session list)
// waited behind it.
//
// Spacing the re-reads per session takes that off the hot path without going
// stale where it matters: a session whose hooks are emitting has its status
// updated from that hook data on every build regardless of this, and it is the
// sessions nothing is happening in that wait longer to be re-examined.
const statusRefreshInterval = 15 * time.Second

// statusQuietRecheck is how often a session whose pane has had no output since
// its last re-read is re-read anyway. Most of a large deck sits idle, and each
// re-read spawns tmux subprocesses; tmux's own window_activity (read from the
// cache refreshed once per build, no subprocess per session) says whether
// anything could have changed. Each session gets its own interval between
// statusQuietRecheck and 1.5x it (quietRecheckFor), so sessions that fell
// quiet together are not all re-read in one burst.
const statusQuietRecheck = 4 * time.Minute

// statusUnknownRecheck is the re-read interval for a session tmux's cache
// reports no window activity for.
const statusUnknownRecheck = time.Minute

// NewSessionDataService creates a SessionDataService for a profile.
//
// #1790/#1822 F3: profile is stored RAW (possibly empty/possibly a
// CLAUDE_CONFIG_DIR-inferred name) rather than pre-resolved via
// GetEffectiveProfile. Pre-resolving here and handing the concrete result to
// openStorage/NewStorageWithProfile would make it indistinguishable from an
// explicit -p selection, bypassing NewStorageWithProfile's own #1790 guard a
// second hop downstream — every caller of NewSessionDataService (web server
// bootstrap, the standalone test-server binary, internal/web.NewServer's
// fallback) inherited that hole. Real resolution, including the guard,
// happens once inside the shared storage layer when the profile is actually
// opened; s.profile is synced to the profile that was actually opened
// afterwards (see resolveAndOpenStorage), so Profile()/BuildMenuSnapshot
// still report the true effective name rather than the raw input.
func NewSessionDataService(profile string) *SessionDataService {
	return &SessionDataService{
		profile:          profile,
		openStorage:      defaultStorageOpener,
		now:              time.Now,
		refreshLiveState: true,
		loadHookStatuses: defaultLoadHookStatuses,
	}
}

func defaultStorageOpener(profile string) (storageLoader, error) {
	return session.NewStorageWithProfile(profile)
}

// Profile returns the effective profile this service reads from. Before the
// first successful Load*MenuSnapshot call this may be the raw (possibly
// empty/inferred) value passed to NewSessionDataService rather than the
// guard-resolved effective name — see NewSessionDataService.
func (s *SessionDataService) Profile() string {
	s.profileMu.Lock()
	defer s.profileMu.Unlock()
	return s.profile
}

// RefreshesLiveState reports that snapshots include tmux-derived process state,
// which can change without a persisted menu-data revision.
func (s *SessionDataService) RefreshesLiveState() bool {
	return s != nil && s.refreshLiveState
}

// resolveAndOpenStorage opens storage for the raw profile this service was
// constructed with (see NewSessionDataService) and syncs s.profile to
// whatever profile was actually opened, so callers built on Profile() and
// BuildMenuSnapshot's profile label observe the true effective name (post
// #1790 guard/fallback) rather than the raw input.
//
// profileMu guards the read-then-write below: LoadMenuSnapshot and
// LoadArchivedMenuSnapshot can run concurrently against one
// SessionDataService (HTTP handlers + the push-service poller share one
// instance), and without a lock two concurrent calls racing through this
// read-modify-write would trip Go's race detector and could interleave a
// stale profile into an error message or BuildMenuSnapshot call.
func (s *SessionDataService) resolveAndOpenStorage() (storageLoader, string, error) {
	s.profileMu.Lock()
	requested := s.profile
	s.profileMu.Unlock()

	storage, err := s.openStorage(requested)
	if err != nil {
		return nil, "", fmt.Errorf("open storage for profile %q: %w", requested, err)
	}
	resolved := requested
	if opened := storage.Profile(); opened != "" {
		resolved = opened
		s.profileMu.Lock()
		s.profile = opened
		s.profileMu.Unlock()
	}
	return storage, resolved, nil
}

// LoadMenuSnapshot loads sessions/groups and returns a deterministic flattened menu DTO.
func (s *SessionDataService) LoadMenuSnapshot() (*MenuSnapshot, error) {
	if s == nil {
		return nil, fmt.Errorf("session data service is nil")
	}
	if s.openStorage == nil {
		return nil, fmt.Errorf("storage opener is not configured")
	}
	if s.now == nil {
		s.now = time.Now
	}

	storage, profile, err := s.resolveAndOpenStorage()
	if err != nil {
		return nil, err
	}
	defer func() { _ = storage.Close() }()

	s.loadMu.Lock()
	defer s.loadMu.Unlock()

	// Fork: reuse the sessions loaded last time while the storage revision
	// hasn't moved; live status and hook data are still refreshed below.
	var rev int64
	if ts, err := storage.GetUpdatedAt(); err == nil && !ts.IsZero() {
		rev = ts.UnixNano()
	}
	now := time.Now()
	instances, groupsData := s.loaded, s.loadedGroups
	reuse := instances != nil && rev != 0 && rev == s.loadedRev &&
		profile == s.loadedProfile && now.Sub(s.loadedAt) < loadedReuseFor
	if !reuse {
		instances, groupsData, err = storage.LoadWithGroups()
		if err != nil {
			return nil, fmt.Errorf("load sessions for profile %q: %w", profile, err)
		}
		s.loaded, s.loadedGroups = instances, groupsData
		s.loadedRev, s.loadedProfile, s.loadedAt = rev, profile, now
	}
	if s.refreshLiveState {
		s.refreshStatuses(instances)
	}

	active := session.FilterInstancesByArchive(instances, false)
	return BuildMenuSnapshot(profile, active, groupsData, s.now()), nil
}

// LiveStateFingerprint returns a cheap digest of live state that changes
// without a persisted menu revision: the storage revision plus the hook
// status records that the web overlay applies. It never polls tmux, so
// MemoryMenuData can check it on every request and skip a full LoadMenuSnapshot
// while nothing changed (#3657).
func (s *SessionDataService) LiveStateFingerprint() (string, error) {
	if s == nil {
		return "", fmt.Errorf("session data service is nil")
	}
	revision, err := s.MenuDataRevision()
	if err != nil {
		return "", err
	}
	loader := s.loadHookStatuses
	if loader == nil {
		loader = defaultLoadHookStatuses
	}
	return liveStateFingerprint(revision, loader()), nil
}

// liveStateFingerprint hashes the storage revision and the hook fields that
// feed the opaque hook overlay / status derivation. Field values are
// length-prefixed so distinct hook records cannot hash to the same stream.
func liveStateFingerprint(revision int64, hooks map[string]*session.HookStatus) string {
	h := sha256.New()
	fmt.Fprintf(h, "revision=%d\n", revision)
	ids := make([]string, 0, len(hooks))
	for id := range hooks {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		hs := hooks[id]
		if hs == nil {
			continue
		}
		hashValue(h, id)
		hashValue(h, hs.Status)
		hashValue(h, hs.SessionID)
		hashValue(h, hs.Event)
		fmt.Fprintf(h, "%d|%d|", hs.UpdatedAt.UnixNano(), hs.ReceivedAt.UnixNano())
		hashValue(h, hs.CodexStartedGeneration)
		hashValue(h, hs.CodexCompletedGeneration)
		hashValue(h, hs.CodexReplyFrom)
		hashValue(h, hs.CodexReplyText)
		hashValue(h, hs.CodexStartedSessionID)
		hashValue(h, hs.CodexCompletedSessionID)
		fmt.Fprintf(h, "%d|%d|", hs.CodexStartedSequence, hs.CodexCompletedSequence)
		hashValue(h, hs.HookGeneration)
		fmt.Fprintf(h, "%d|", hs.Sequence)
		hashValue(h, hs.LaunchToken)
		hashValue(h, hs.PiSettleTurnID)
		hashValue(h, hs.PiSettleSessionID)
		fmt.Fprintf(h, "%d|%d|", hs.PiSettledAt, hs.PiOrphanCount)
		hashValue(h, hs.PiRunID)
		if hs.Settles {
			_, _ = h.Write([]byte("1;"))
		} else {
			_, _ = h.Write([]byte("0;"))
		}
		hashValue(h, hs.DoneStatus)
		hashValue(h, hs.DoneSummary)
		hashValue(h, hs.TranscriptPath)
		hashValue(h, hs.Cwd)
		hashValue(h, hs.Platform)
		fmt.Fprintf(h, "%d|", hs.TurnSeq)
		hashValue(h, hs.ClientType)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func hashValue(h hash.Hash, value string) {
	fmt.Fprintf(h, "%d:%s", len(value), value)
}

// ResolveMenuSession reads the active session from storage without refreshing live status.
func (s *SessionDataService) ResolveMenuSession(id string) (*MenuSession, string, error) {
	if s == nil {
		return nil, "", fmt.Errorf("session data service is nil")
	}
	if s.openStorage == nil {
		return nil, "", fmt.Errorf("storage opener is not configured")
	}

	storage, profile, err := s.resolveAndOpenStorage()
	if err != nil {
		return nil, "", err
	}
	defer func() { _ = storage.Close() }()

	instances, _, err := storage.LoadWithGroups()
	if err != nil {
		return nil, "", fmt.Errorf("load sessions for profile %q: %w", profile, err)
	}
	for _, inst := range instances {
		if inst != nil && inst.ID == id && !inst.IsArchived() {
			return toMenuSession(inst), profile, nil
		}
	}
	return nil, profile, nil
}

// MenuDataRevision returns the storage revision that changes after a persisted mutation.
func (s *SessionDataService) MenuDataRevision() (int64, error) {
	if s == nil {
		return 0, fmt.Errorf("session data service is nil")
	}
	if s.openStorage == nil {
		return 0, fmt.Errorf("storage opener is not configured")
	}

	storage, profile, err := s.resolveAndOpenStorage()
	if err != nil {
		return 0, err
	}
	defer func() { _ = storage.Close() }()

	updatedAt, err := storage.GetUpdatedAt()
	if err != nil {
		return 0, fmt.Errorf("load menu data revision for profile %q: %w", profile, err)
	}
	if updatedAt.IsZero() {
		return 0, nil
	}
	return updatedAt.UnixNano(), nil
}

// LoadArchivedMenuSnapshot returns a menu containing only archived sessions.
func (s *SessionDataService) LoadArchivedMenuSnapshot() (*MenuSnapshot, error) {
	if s == nil {
		return nil, fmt.Errorf("session data service is nil")
	}
	if s.openStorage == nil {
		return nil, fmt.Errorf("storage opener is not configured")
	}
	if s.now == nil {
		s.now = time.Now
	}

	storage, profile, err := s.resolveAndOpenStorage()
	if err != nil {
		return nil, err
	}
	defer func() { _ = storage.Close() }()

	instances, groupsData, err := storage.LoadWithGroups()
	if err != nil {
		return nil, fmt.Errorf("load sessions for profile %q: %w", profile, err)
	}
	archived := session.FilterInstancesByArchive(instances, true)
	return BuildMenuSnapshot(profile, archived, groupsData, s.now()), nil
}

type rawHookStatus struct {
	Status                   string `json:"status"`
	SessionID                string `json:"session_id"`
	Event                    string `json:"event"`
	Timestamp                int64  `json:"ts"`
	CodexStartedGeneration   string `json:"codex_started_generation"`
	CodexCompletedGeneration string `json:"codex_completed_generation"`
	CodexStartedSessionID    string `json:"codex_started_session_id"`
	CodexCompletedSessionID  string `json:"codex_completed_session_id"`
	// Cwd and Platform mirror the session-package readers. Platform must
	// survive this path: refreshStatuses feeds every instance through
	// UpdateHookStatus, and a Hermes delegate (platform "subagent") event
	// must be recognised there or it rebinds the entry (#2582).
	Cwd      string `json:"cwd"`
	Platform string `json:"platform"`
	// PriorWaitingNS is the turn a restart or "dead" record replaced
	// (session.RestartPriorWaitingNS), for the seen check.
	PriorWaitingNS int64 `json:"prior_waiting_ns"`
	// ExitDisposition qualifies a SessionEnd's legacy status (issue #3603,
	// session.HookRecordStatus).
	ExitDisposition string `json:"exit_disposition"`
	// ReceivedAtNS orders two records written in the same second and dates
	// the record to the nanosecond, so a clean exit can be told apart from
	// a restart begun in the same second.
	ReceivedAtNS int64 `json:"received_at_ns"`
}

var hookListing fswatch.Listing

func defaultLoadHookStatuses() map[string]*session.HookStatus {
	hooksByInstance := make(map[string]*session.HookStatus)
	hooksDir := session.GetHooksDir()

	entries, err := hookListing.ReadDir(hooksDir)
	if err != nil {
		// ENOENT is benign — directory simply hasn't been created yet
		// because no hook event has fired in this profile. Anything else
		// (perm denied, IO error) is a real signal worth surfacing.
		if !errors.Is(err, os.ErrNotExist) {
			hookStatusLog.Warn("hook_status_dir_read_failed",
				slog.String("dir", hooksDir),
				slog.String("error", err.Error()),
			)
		}
		return hooksByInstance
	}

	for _, entry := range entries {
		if entry.IsDir() || filepath.Ext(entry.Name()) != ".json" {
			continue
		}

		instanceID := strings.TrimSuffix(entry.Name(), ".json")
		if instanceID == "" {
			continue
		}

		path := filepath.Join(hooksDir, entry.Name())
		raw, err := os.ReadFile(path)
		if err != nil {
			hookStatusLog.Warn("hook_status_read_failed",
				slog.String("file", entry.Name()),
				slog.String("instance", instanceID),
				slog.String("error", err.Error()),
			)
			continue
		}

		var parsed rawHookStatus
		if err := json.Unmarshal(raw, &parsed); err != nil {
			hookStatusLog.Warn("hook_status_unmarshal_failed",
				slog.String("file", entry.Name()),
				slog.String("instance", instanceID),
				slog.String("error", err.Error()),
			)
			continue
		}
		if parsed.Status == "" {
			continue
		}

		updatedAt := time.Unix(parsed.Timestamp, 0)
		if parsed.Timestamp <= 0 {
			if info, err := os.Lstat(path); err == nil {
				updatedAt = info.ModTime()
			}
		}

		hooksByInstance[instanceID] = &session.HookStatus{
			Status:                   session.HookRecordStatus(parsed.Status, parsed.ExitDisposition),
			SessionID:                parsed.SessionID,
			Event:                    parsed.Event,
			UpdatedAt:                updatedAt,
			CodexStartedGeneration:   parsed.CodexStartedGeneration,
			CodexCompletedGeneration: parsed.CodexCompletedGeneration,
			CodexStartedSessionID:    parsed.CodexStartedSessionID,
			CodexCompletedSessionID:  parsed.CodexCompletedSessionID,
			Cwd:                      parsed.Cwd,
			Platform:                 parsed.Platform,
		}
		if parsed.ReceivedAtNS > 0 {
			hooksByInstance[instanceID].ReceivedAt = time.Unix(0, parsed.ReceivedAtNS)
		}
		// A clean exit decides through the shared terminal verdict, which
		// needs the record's launch: take it from the canonical reader, with
		// its generation checks (issue #3603). A refused record is none.
		if hooksByInstance[instanceID].Status == session.HookStatusExited {
			if canonical := session.ReadHookStatusFile(instanceID); canonical != nil {
				hooksByInstance[instanceID] = canonical
			} else {
				delete(hooksByInstance, instanceID)
			}
		}
		if parsed.PriorWaitingNS > 0 && hooksByInstance[instanceID] != nil {
			hooksByInstance[instanceID].PriorWaitingAt = time.Unix(0, parsed.PriorWaitingNS)
		}
	}

	return hooksByInstance
}

// menuStatusWorkers bounds the concurrent per-session status checks in one
// menu load. Same pool size as the TUI sweep (ui/home.go): the tmux server
// serializes commands, so more workers do not help.
const menuStatusWorkers = 10

// menuCacheRefreshAge re-lists tmux sessions and panes during a long pass, well
// inside their TTL (2 s for sessions), so late rows still read the shared
// cache instead of probing tmux one session at a time.
const menuCacheRefreshAge = time.Second

// refreshMenuTmuxCaches re-lists tmux sessions, window activity, and panes in
// a single `tmux list-panes -a -F ...` call (issue #3419).
func refreshMenuTmuxCaches() {
	tmux.RefreshSessionAndPaneCaches()
}

func (s *SessionDataService) refreshStatuses(instances []*session.Instance) {
	// One config.toml check for the whole pass (session.HoldUserConfig).
	defer session.HoldUserConfig()()
	nowFn := s.now
	if nowFn == nil {
		nowFn = time.Now
	}
	// Keep tmux caches warm so per-instance status checks reflect current pane state.
	refreshCaches := refreshMenuTmuxCaches
	if s.refreshTmuxCaches != nil {
		refreshCaches = s.refreshTmuxCaches
	}
	refreshAge := menuCacheRefreshAge
	if s.cacheRefreshAge > 0 {
		refreshAge = s.cacheRefreshAge
	}
	refreshCaches()
	cachesAt := time.Now()

	var hooksByInstance map[string]*session.HookStatus
	if s.loadHookStatuses != nil {
		hooksByInstance = s.loadHookStatuses()
	}

	// Each check spawns tmux/ps subprocesses and waits on them. Run them on a
	// bounded pool like the TUI sweep does, instead of one after another: a
	// serial pass over hundreds of sessions took seconds, and once it outlived
	// the tmux session cache TTL (2 s) every later row fell back to its own
	// has-session/display-message probes, so the cost grew faster than N.
	// Each instance is touched by exactly one worker, and StatusUpdatePass is
	// safe for concurrent workers.
	var statusPass session.StatusUpdatePass
	if cfg := statusPass.UserConfig(); cfg != nil {
		s.quietStatus.setMinAge(cfg.Web.GetQuietRecheckInterval())
	}
	var g errgroup.Group
	g.SetLimit(menuStatusWorkers)
	seen := make(map[string]bool, len(instances))
	for _, inst := range instances {
		if inst == nil {
			continue
		}
		if time.Since(cachesAt) >= refreshAge {
			refreshCaches()
			cachesAt = time.Now()
		}
		seen[inst.ID] = true
		g.Go(func() error {
			var hs *session.HookStatus
			if hooksByInstance != nil {
				hs = hooksByInstance[inst.ID]
			}
			now := nowFn()
			// Read before the hook and the check below change inst.
			quietKey, quiet := quietStatusKeyFor(inst, hs, now)
			haveHookStatus := false
			if hs != nil {
				inst.UpdateHookStatus(hs)
				haveHookStatus = true
			}

			// Without fresh hook data, force a full tmux status check for Claude
			// sessions. This avoids staying in stale idle state when hooks are not
			// emitting for an existing long-running session.
			if inst.GetToolThreadSafe() == "claude" && !haveHookStatus {
				inst.ForceNextStatusCheck()
			}

			if inst.GetTmuxSession() == nil {
				s.quietStatus.forget(inst.ID)
				return nil
			}
			// A quiet session (hook waiting/idle, or a shell) is upstream's
			// memo's: it reuses the verdict until any evidence moves and
			// re-checks on its own backoff (#3273, #3419).
			var quietRecheck bool
			if quiet {
				if s.quietStatus.reuse(inst, quietKey, now) {
					return nil
				}
				// Fork: a kept session's tmux handle still holds the pane
				// state it last judged; changed evidence must be captured.
				if s.quietStatus.keyMoved(inst.ID, quietKey) {
					inst.GetTmuxSession().MarkStatusCaptureDue()
				}
			} else {
				// Fork: any other session whose pane and hook record have not
				// moved since its last re-read waits statusRefreshInterval, and
				// statusQuietRecheck once its pane has stayed still.
				var run bool
				run, quietRecheck = s.refreshDecisionFor(inst.ID, inst.GetTmuxSession().GetCachedWindowActivity(), s.hookMoved(inst.ID, hs))
				if !run {
					return nil
				}
			}
			before := inst.GetStatusThreadSafe()
			if quiet && s.quietStatus.prepareUnchangedRecheck(inst, quietKey) {
				_ = statusPass.UpdateStatusOnly(inst)
			} else {
				_ = statusPass.UpdateStatus(inst)
			}
			if quietRecheck {
				s.noteQuietRecheck(inst.ID, before, inst.GetStatusThreadSafe())
			}
			if quiet {
				s.quietStatus.record(inst, quietKey, nowFn())
			} else {
				s.quietStatus.forget(inst.ID)
			}
			return nil
		})
	}
	_ = g.Wait()
	s.quietStatus.keepOnly(seen)
}

// shouldRefreshStatus reports whether this session's live status is due a
// re-read, and records the decision. A session seen for the first time is
// always due, so a newly added session is never shown with no status at all.
func (s *SessionDataService) shouldRefreshStatus(id string) bool {
	return s.shouldRefreshStatusAt(id, -1)
}

// shouldRefreshStatusAt is shouldRefreshStatus given the pane's tmux
// window_activity (0 when tmux's cache has none, -1 when not asked): a session re-read at most every
// statusRefreshInterval, and one whose pane is unchanged since its last
// re-read only every statusQuietRecheck.
func (s *SessionDataService) shouldRefreshStatusAt(id string, activity int64) bool {
	run, _ := s.refreshDecision(id, activity)
	return run
}

// quietRecheckFor is this session's quiet re-check interval: statusQuietRecheck
// plus up to half again, fixed per session by a hash of its id.
func quietRecheckFor(id string) time.Duration {
	h := fnv.New32a()
	_, _ = h.Write([]byte(id))
	return statusQuietRecheck + time.Duration(h.Sum32()%1000)*statusQuietRecheck/2000
}

// noteQuietRecheck counts a quiet re-check, and logs one that found the
// status changed (something hooks and pane output both missed).
func (s *SessionDataService) noteQuietRecheck(id string, before, after session.Status) {
	s.statusMu.Lock()
	s.tallyQuietRan++
	if before != after {
		s.tallyQuietChanged++
	}
	s.statusMu.Unlock()
	if before != after {
		hookStatusLog.Info("status quiet recheck changed",
			slog.String("instance", id), slog.String("from", string(before)), slog.String("to", string(after)))
	}
}

// refreshDecision is shouldRefreshStatusAt, also saying whether a due re-read
// is a quiet re-check (pane unchanged since the last one).
func (s *SessionDataService) refreshDecision(id string, activity int64) (run, quietRecheck bool) {
	return s.refreshDecisionFor(id, activity, false)
}

// hookMoved reports whether id's hook record differs from the one seen on the
// previous call (a record appearing or going counts), and remembers this one.
func (s *SessionDataService) hookMoved(id string, hs *session.HookStatus) bool {
	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	if s.lastStatusHook == nil {
		s.lastStatusHook = make(map[string]session.HookStatus)
	}
	prev, had := s.lastStatusHook[id]
	if hs == nil {
		delete(s.lastStatusHook, id)
		return had
	}
	s.lastStatusHook[id] = *hs
	return !had || prev != *hs
}

// refreshDecisionFor is refreshDecision; evidence (a changed hook record)
// makes the re-read due at once.
func (s *SessionDataService) refreshDecisionFor(id string, activity int64, evidence bool) (run, quietRecheck bool) {
	if id == "" {
		return true, false
	}
	now := time.Now()
	if s.now != nil {
		now = s.now()
	}

	s.statusMu.Lock()
	defer s.statusMu.Unlock()
	if s.lastStatusRefresh == nil {
		s.lastStatusRefresh = make(map[string]time.Time)
	}
	if s.lastStatusActivity == nil {
		s.lastStatusActivity = make(map[string]int64)
	}
	s.logStatusTallyLocked(now)
	last, seen := s.lastStatusRefresh[id]
	if seen && !evidence {
		// New pane output is evidence too: the status is re-read at once, as
		// upstream re-checks any pane that moved. Only a pane with nothing
		// new waits.
		if moved := activity > 0 && activity != s.lastStatusActivity[id]; !moved {
			since := now.Sub(last)
			if since < statusRefreshInterval {
				s.tallyRecent++
				return false, false
			}
			quiet := activity > 0
			if quiet && since < quietRecheckFor(id) {
				s.tallyQuiet++
				return false, false
			}
			quietRecheck = quiet
			// No activity from tmux's cache (a stopped session, or one on
			// another socket): nothing says it changed, so a minute, not 15 s.
			if activity == 0 && since < statusUnknownRecheck {
				s.tallyQuiet++
				return false, false
			}
		}
	}
	if activity <= 0 {
		s.tallyNoActivity++
	}
	s.tallyRan++
	s.lastStatusRefresh[id] = now
	s.lastStatusActivity[id] = activity
	return true, quietRecheck
}

// logStatusTallyLocked logs, once a minute, how many live status re-reads ran
// and why the others were skipped. Caller holds statusMu.
func (s *SessionDataService) logStatusTallyLocked(now time.Time) {
	if s.tallyAt.IsZero() {
		s.tallyAt = now
		return
	}
	if now.Sub(s.tallyAt) < time.Minute {
		return
	}
	// To the log file, never stderr: this service also runs inside the TUI, where
	// a stray stderr line is painted over the screen and the prompt.
	hookStatusLog.Info("status refresh (last minute)",
		slog.Int("ran", s.tallyRan), slog.Int("no_tmux_activity", s.tallyNoActivity),
		slog.Int("quiet_rechecks", s.tallyQuietRan), slog.Int("quiet_changed", s.tallyQuietChanged),
		slog.Int("skipped_quiet", s.tallyQuiet), slog.Int("skipped_recent", s.tallyRecent))
	s.tallyRan, s.tallyQuiet, s.tallyRecent, s.tallyNoActivity = 0, 0, 0, 0
	s.tallyQuietRan, s.tallyQuietChanged = 0, 0
	s.tallyAt = now
}
