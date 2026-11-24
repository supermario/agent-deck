package web

import (
	"os"
	"sync"
	"time"
)

// The overlay push (every few seconds) and the phone's session list ask, for
// every session, where its transcript is and when its last turn was. Finding
// the file can glob every project directory, and the timestamp reads the last
// MB of the file, so on a deck of ~50 sessions the answers are remembered: the
// path for transcriptPathTTL, the timestamp until the file's size or mtime moves.

const (
	transcriptPathTTL     = time.Minute
	transcriptPathMissTTL = 15 * time.Second
)

type transcriptPathMemo struct {
	path string
	ok   bool
	at   time.Time
}

type lastTurnMemo struct {
	size int64
	mod  time.Time
	ts   time.Time
	ok   bool
}

var (
	transcriptMemoMu   sync.Mutex
	transcriptPathSeen = map[string]transcriptPathMemo{}
	lastTurnSeen       = map[string]lastTurnMemo{}
)

// cachedSessionTranscriptPath is sessionTranscriptPath, remembered a while.
func cachedSessionTranscriptPath(cwd, claudeSessionID string) (string, bool) {
	if claudeSessionID == "" {
		return "", false
	}
	key := cwd + "\x00" + claudeSessionID
	now := time.Now()
	transcriptMemoMu.Lock()
	m, seen := transcriptPathSeen[key]
	transcriptMemoMu.Unlock()
	if seen {
		ttl := transcriptPathTTL
		if !m.ok {
			ttl = transcriptPathMissTTL
		}
		if now.Sub(m.at) < ttl {
			return m.path, m.ok
		}
	}
	path, ok := sessionTranscriptPath(cwd, claudeSessionID)
	transcriptMemoMu.Lock()
	transcriptPathSeen[key] = transcriptPathMemo{path: path, ok: ok, at: now}
	transcriptMemoMu.Unlock()
	return path, ok
}

// cachedLastTurnTimestamp is lastTurnTimestamp, re-read only when the file
// has changed size or mtime since the last read.
func cachedLastTurnTimestamp(path string) (time.Time, bool) {
	fi, err := os.Stat(path)
	if err != nil {
		return time.Time{}, false
	}
	transcriptMemoMu.Lock()
	m, seen := lastTurnSeen[path]
	transcriptMemoMu.Unlock()
	if seen && m.size == fi.Size() && m.mod.Equal(fi.ModTime()) {
		return m.ts, m.ok
	}
	ts, ok := lastTurnTimestamp(path)
	transcriptMemoMu.Lock()
	lastTurnSeen[path] = lastTurnMemo{size: fi.Size(), mod: fi.ModTime(), ts: ts, ok: ok}
	transcriptMemoMu.Unlock()
	return ts, ok
}
