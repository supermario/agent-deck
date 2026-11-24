package web

import (
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

type countingLoader struct {
	calls atomic.Int32
	snap  *MenuSnapshot
}

func (l *countingLoader) LoadMenuSnapshot() (*MenuSnapshot, error) {
	l.calls.Add(1)
	return l.snap, nil
}

func TestSharedSnapshotReusesWithinTTL(t *testing.T) {
	loader := &countingLoader{snap: &MenuSnapshot{}}
	shared := newSharedSnapshot(loader, 4*time.Second)
	now := time.Unix(1000, 0)
	shared.now = func() time.Time { return now }

	for i := 0; i < 3; i++ {
		if _, err := shared.LoadMenuSnapshot(); err != nil {
			t.Fatal(err)
		}
	}
	if got := loader.calls.Load(); got != 1 {
		t.Fatalf("loads within ttl = %d, want 1", got)
	}
	now = now.Add(5 * time.Second)
	_, _ = shared.LoadMenuSnapshot()
	if got := loader.calls.Load(); got != 2 {
		t.Fatalf("loads after ttl = %d, want 2", got)
	}
}

// With nothing changing, the voice watcher must not take a snapshot (each one
// probes tmux for every session) between full scans.
func voiceOn(t *testing.T, on bool) {
	prev := voiceSilencedNow
	voiceSilencedNow = func() bool { return !on }
	t.Cleanup(func() { voiceSilencedNow = prev })
}

func TestVoiceWatchIdleTakesNoSnapshot(t *testing.T) {
	voiceOn(t, true)
	dir := t.TempDir()
	path := filepath.Join(dir, "t.jsonl")
	if err := os.WriteFile(path, []byte("{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	loader := &countingLoader{snap: &MenuSnapshot{Items: []MenuItem{{
		Type:    MenuItemTypeSession,
		Session: &MenuSession{ID: "s1", Title: "work", Tool: "claude", ClaudeSessionID: "c1", Status: "running"},
	}}}}
	s := &Server{menuData: loader}
	w := newVoiceWatch()
	w.paths["s1"] = path
	w.lookedUp["s1"] = "c1"

	start := time.Unix(1000, 0)
	s.voiceWatchTick(w, start) // first tick is a full scan
	base := loader.calls.Load()
	for i := 1; i <= 10; i++ {
		s.voiceWatchTick(w, start.Add(time.Duration(i)*4*time.Second))
	}
	if got := loader.calls.Load() - base; got != 0 {
		t.Fatalf("idle ticks took %d snapshots, want 0", got)
	}

	// A transcript write makes the next tick look.
	if err := os.WriteFile(path, []byte("{}\n{}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	s.voiceWatchTick(w, start.Add(48*time.Second))
	if got := loader.calls.Load() - base; got != 1 {
		t.Fatalf("after a transcript change: %d snapshots, want 1", got)
	}
}

func TestSharedSnapshotCallersGetTheirOwnRows(t *testing.T) {
	loader := &countingLoader{snap: &MenuSnapshot{Items: []MenuItem{{
		Type: MenuItemTypeSession, Session: &MenuSession{ID: "s1", Status: "running"},
	}}}}
	shared := newSharedSnapshot(loader, time.Minute)
	a, _ := shared.LoadMenuSnapshot()
	a.Items[0].Session.Status = "waiting"
	b, _ := shared.LoadMenuSnapshot()
	if b.Items[0].Session.Status != "running" {
		t.Fatalf("a caller's change leaked into the shared snapshot: %q", b.Items[0].Session.Status)
	}
}

// While voice is off (the switch or battery) the watcher takes no snapshots,
// and when voice comes back it forgets what it had seen, so the next scan
// seeds rather than replaying turns that ended in the meantime.
func TestVoiceWatchSilencedDoesNothingThenStartsFresh(t *testing.T) {
	voiceOn(t, false)
	loader := &countingLoader{snap: &MenuSnapshot{}}
	s := &Server{menuData: loader}
	w := newVoiceWatch()
	w.seen["s1"] = "old-turn"

	start := time.Unix(1000, 0)
	for i := 0; i < 5; i++ {
		s.voiceWatchTick(w, start.Add(time.Duration(i)*time.Minute))
	}
	if got := loader.calls.Load(); got != 0 {
		t.Fatalf("silenced ticks took %d snapshots, want 0", got)
	}
	if len(w.seen) != 0 {
		t.Fatalf("seen kept %d entries while silenced, want 0", len(w.seen))
	}

	voiceOn(t, true)
	s.voiceWatchTick(w, start.Add(10*time.Minute))
	if got := loader.calls.Load(); got != 1 {
		t.Fatalf("first tick with voice back: %d snapshots, want 1 (a full scan)", got)
	}
}
