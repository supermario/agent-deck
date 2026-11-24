package web

// Turn-end voice pipeline: watches every Claude session and, when one hands back
// to the user with a NEW final turn, generates a spoken summary (OpenAI +
// OmniVoice) and sends an APNs push whose body is the summary and whose data
// deep-links the phone to that session and auto-plays the pre-generated audio.
//
// Gated on presence: proactive summaries+pushes only fire when the Mac is
// "away" (screen locked or lid closed/clamshell). While unlocked at the desk we
// suppress them - the user is right there. Nothing is generated on battery. Set AGENTDECK_VOICE_IGNORE_LOCK=1 to
// bypass the gate (e.g. testing a push while sitting at the desk).

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/logging"
	"github.com/asheshgoplani/agent-deck/internal/session"
)

var voiceLog = logging.ForComponent(logging.CompWeb)

// voiceAutoEnabled reports whether the turn-end pipeline runs. On by default;
// set AGENTDECK_VOICE_AUTO=0 to disable.
func voiceAutoEnabled() bool {
	return os.Getenv("AGENTDECK_VOICE_AUTO") != "0"
}

// startVoiceWatcher launches the background poller. Cancel ctx to stop.
func (s *Server) startVoiceWatcher(ctx context.Context) {
	go func() {
		w := newVoiceWatch()
		ticker := time.NewTicker(4 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
			}
			if voiceAutoEnabled() {
				s.voiceWatchTick(w, time.Now())
			}
		}
	}()
	voiceLog.Info("voice_watcher_started")
}

// voiceWatch is the watcher's memory between ticks.
//
// A turn ending always writes the session's transcript, so a tick first stats
// the transcripts it knows about and stops there when none changed: no
// snapshot, no tmux probes. A changed transcript marks its session pending,
// and pending sessions are checked against a snapshot each tick until they
// hand back (waiting or idle) or give up. Every voiceFullScan the watcher
// takes a snapshot anyway, to learn about new sessions and transcript paths.
type voiceWatch struct {
	seen     map[string]string    // session id -> last handled turn key
	paths    map[string]string    // session id -> transcript path
	lookedUp map[string]string    // session id -> Claude session id the path is for
	stamps   map[string]fileStamp // transcript path -> size and mtime last seen
	pending  map[string]time.Time // session id -> when its transcript changed
	lastFull time.Time
	// silenced: voice was off (flag file or battery) at the last tick. The
	// watcher does nothing then, and starts afresh when voice comes back.
	silenced bool
}

// voiceOffFlag is the switch DotfilesBar's Voice tile flips; OmniVoice reads
// the same file.
func voiceOffFlag() string {
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".config", "omnivoice", "voice-off")
}

// voiceSilenced reports whether no voice summary would be made now: the Voice
// switch is off, or the Mac is on battery (see deliverVoiceSummary).
// voiceSilencedNow is voiceSilenced, replaceable in tests so they don't
// depend on this machine's power or Voice switch.
var voiceSilencedNow = voiceSilenced

func voiceSilenced() bool {
	if flag := voiceOffFlag(); flag != "" {
		if _, err := os.Stat(flag); err == nil {
			return true
		}
	}
	return machineOnBattery() && os.Getenv("AGENTDECK_VOICE_ON_BATTERY") != "1"
}

type fileStamp struct {
	size int64
	mod  time.Time
}

const (
	voiceFullScan   = time.Minute
	voicePendingFor = 30 * time.Minute
)

func newVoiceWatch() *voiceWatch {
	return &voiceWatch{
		seen:     map[string]string{},
		paths:    map[string]string{},
		lookedUp: map[string]string{},
		stamps:   map[string]fileStamp{},
		pending:  map[string]time.Time{},
	}
}

// changed stats every known transcript and marks the sessions whose file moved.
func (w *voiceWatch) changed(now time.Time) {
	for id, path := range w.paths {
		fi, err := os.Stat(path)
		if err != nil {
			continue
		}
		stamp := fileStamp{size: fi.Size(), mod: fi.ModTime()}
		if prev, ok := w.stamps[path]; ok && prev != stamp {
			w.pending[id] = now
		}
		w.stamps[path] = stamp
	}
}

func (s *Server) voiceWatchTick(w *voiceWatch, now time.Time) {
	// While voice is off nothing would be said, so don't watch at all. Coming
	// back, forget what was seen: the next full scan seeds every session
	// without firing, so turns that ended while voice was off aren't replayed.
	if voiceSilencedNow() {
		if !w.silenced {
			w.silenced = true
			w.seen = map[string]string{}
			w.pending = map[string]time.Time{}
			w.stamps = map[string]fileStamp{}
		}
		return
	}
	if w.silenced {
		w.silenced = false
		w.lastFull = time.Time{}
	}
	w.changed(now)
	full := now.Sub(w.lastFull) >= voiceFullScan
	if !full && len(w.pending) == 0 {
		return
	}

	loader := MenuDataLoader(s.menuData)
	if s.background != nil {
		loader = s.background
	}
	snapshot, err := loader.LoadMenuSnapshot()
	if err != nil {
		return
	}
	if full {
		w.lastFull = now
	}

	live := map[string]bool{}
	for _, item := range snapshot.Items {
		if item.Type != MenuItemTypeSession || item.Session == nil {
			continue
		}
		se := item.Session
		if !session.IsClaudeCompatible(se.Tool) || silentVoiceSession(se.Title) {
			continue
		}
		live[se.ID] = true

		// The path lookup can glob every project directory, so it is done
		// once per conversation, not every tick.
		path, known := w.paths[se.ID]
		if !known || w.lookedUp[se.ID] != se.ClaudeSessionID {
			p, ok := cachedSessionTranscriptPath(se.ProjectPath, se.ClaudeSessionID)
			if !ok {
				delete(w.paths, se.ID)
				continue
			}
			path = p
			w.paths[se.ID] = p
			w.lookedUp[se.ID] = se.ClaudeSessionID
		}

		since, isPending := w.pending[se.ID]
		_, seenBefore := w.seen[se.ID]
		if seenBefore && !isPending {
			continue
		}
		if isPending && now.Sub(since) > voicePendingFor {
			delete(w.pending, se.ID)
			continue
		}

		// Fire only on a genuine hand-back: waiting (needs input) or idle
		// (acknowledged). Running (mid-turn) stays pending for a later tick.
		status := strings.ToLower(string(se.Status))
		if status != "waiting" && status != "idle" {
			continue
		}
		delete(w.pending, se.ID)

		text := lastAssistantTextTail(path, se.Tool)
		if strings.TrimSpace(text) == "" {
			continue
		}
		key := voiceTurnKey(se.ClaudeSessionID, text)

		prev, known := w.seen[se.ID]
		if !known {
			// First observation: seed without firing, so the watcher doesn't
			// blast a push for every already-idle session on startup.
			w.seen[se.ID] = key
			continue
		}
		if prev == key {
			continue
		}
		w.seen[se.ID] = key
		go s.deliverVoiceSummary(se.ID, se.Title, text, key)
	}

	if full {
		for id := range w.paths {
			if !live[id] {
				delete(w.stamps, w.paths[id])
				delete(w.paths, id)
				delete(w.lookedUp, id)
				delete(w.pending, id)
			}
		}
	}
}

// silentVoiceSession reports sessions whose turns never warrant a push: the
// attention conductors (conductor-attention-work, -personal) finish a turn
// every few minutes doing bookkeeping nobody needs to hear about.
func silentVoiceSession(title string) bool {
	return strings.HasPrefix(strings.ToLower(strings.TrimSpace(title)), "conductor-attention")
}

// deliverVoiceSummary generates the summary+audio for a completed turn, caches
// it (so the phone can fetch it without regenerating), and pushes it. Runs in
// its own goroutine (generation takes seconds).
func (s *Server) deliverVoiceSummary(sessionID, title, text, turnKey string) {
	// Generating a summary runs the OmniVoice model on this Mac, which is
	// heavy: never on battery (a closed lid on battery also reads as "away",
	// so this fired all through a flight). The turn is still marked handled,
	// so plugging back in doesn't replay it. AGENTDECK_VOICE_ON_BATTERY=1
	// allows it anyway.
	if machineOnBattery() && os.Getenv("AGENTDECK_VOICE_ON_BATTERY") != "1" {
		voiceLog.Info("voice_push_suppressed",
			slog.String("session", sessionID),
			slog.String("reason", "on battery"))
		return
	}
	if os.Getenv("AGENTDECK_VOICE_IGNORE_LOCK") != "1" {
		if want, reason := machineWantsPush(); !want {
			voiceLog.Info("voice_push_suppressed",
				slog.String("session", sessionID),
				slog.String("reason", reason))
			return
		}
	}
	gen, err := requestVoiceGeneration(text)
	if err != nil {
		voiceLog.Warn("voice_generate_failed", slog.String("session", sessionID), slog.String("error", err.Error()))
		return
	}
	storeVoiceLatest(sessionID, gen.Summary, gen.AudioFile, turnKey)
	cfg, err := loadAPNsConfig()
	if err != nil {
		voiceLog.Warn("voice_apns_config_failed", slog.String("error", err.Error()))
		return
	}
	if strings.TrimSpace(title) == "" {
		title = "Claude"
	}
	n, err := sendAPNsPush(cfg, title, gen.Summary, map[string]any{
		"kind":       "voice_summary",
		"session_id": sessionID,
		"audio_file": gen.AudioFile,
	})
	if err != nil {
		voiceLog.Warn("voice_push_failed", slog.String("session", sessionID), slog.String("error", err.Error()))
		return
	}
	voiceLog.Info("voice_push_sent",
		slog.String("session", sessionID),
		slog.Int("devices", n),
		slog.String("audio", gen.AudioFile))
}
