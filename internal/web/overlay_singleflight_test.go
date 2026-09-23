package web

import (
	"context"
	"sync"
	"testing"
	"time"
)

// slowMenuData makes every snapshot build take a known moment and records how
// many ran at once. Concurrency here is the whole point: a build holds the menu
// snapshot mutex, so two at once means every reader of that snapshot waits for
// both.
type slowMenuData struct {
	delay time.Duration

	mu       sync.Mutex
	inFlight int
	maxSeen  int
	loads    int
}

func (s *slowMenuData) LoadMenuSnapshot() (*MenuSnapshot, error) {
	s.mu.Lock()
	s.inFlight++
	s.loads++
	if s.inFlight > s.maxSeen {
		s.maxSeen = s.inFlight
	}
	s.mu.Unlock()

	time.Sleep(s.delay)

	s.mu.Lock()
	s.inFlight--
	s.mu.Unlock()
	return &MenuSnapshot{}, nil
}

func (s *slowMenuData) counts() (loads, maxInFlight int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.loads, s.maxSeen
}

// newTestPusher builds a pusher that cannot reach anything real: an isolated
// HOME (so no configured remote is probed) and a dead endpoint (so a test can
// never push into the running DotfilesBar on the real overlay port).
func newTestPusher(t *testing.T, data MenuDataLoader) *overlayPusher {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	o := newOverlayPusher(data)
	o.endpoint = "http://127.0.0.1:1/push"
	o.client.Timeout = 200 * time.Millisecond
	return o
}

// waitForOverlayQuiet waits until no new build has started for quiet. It reads
// only the fake's counter, never the pusher's internals, so this test compiles
// and runs against the pre-single-flight code too and genuinely fails there.
func waitForOverlayQuiet(t *testing.T, data *slowMenuData, quiet, limit time.Duration) {
	t.Helper()
	deadline := time.Now().Add(limit)
	last, _ := data.counts()
	stableSince := time.Now()
	for time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
		n, _ := data.counts()
		if n != last {
			last = n
			stableSince = time.Now()
			continue
		}
		if time.Since(stableSince) >= quiet {
			return
		}
	}
	t.Fatal("pushes never settled")
}

// The regression: every menu mutation fires a trigger, and one push per trigger
// piled up unbounded. Because a push rebuilds the snapshot under the menu mutex,
// the phone's session list waited behind the entire queue (seconds, growing with
// the backlog) instead of behind one rebuild.
func TestOverlayTriggerAsync_CollapsesConcurrentTriggers(t *testing.T) {
	data := &slowMenuData{delay: 40 * time.Millisecond}
	pusher := newTestPusher(t, data)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	for i := 0; i < 25; i++ {
		pusher.triggerAsync(ctx)
	}
	waitForOverlayQuiet(t, data, 300*time.Millisecond, 20*time.Second)

	loads, maxInFlight := data.counts()
	if loads == 0 {
		t.Fatal("no push ran at all")
	}
	if maxInFlight != 1 {
		t.Errorf("%d snapshot builds ran concurrently, want 1", maxInFlight)
	}
	if loads > 2 {
		t.Errorf("%d builds for 25 triggers, want at most 2 (the one running plus a single coalesced follow-up)", loads)
	}
}

// Coalescing must not lose a change: a trigger that lands while a push is in
// flight still gets a run afterwards, because that push may have read the state
// before the change landed.
func TestOverlayTriggerAsync_PendingTriggerStillRuns(t *testing.T) {
	data := &slowMenuData{delay: 60 * time.Millisecond}
	pusher := newTestPusher(t, data)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	pusher.triggerAsync(ctx)
	time.Sleep(20 * time.Millisecond) // land squarely inside the first build
	pusher.triggerAsync(ctx)

	waitForOverlayQuiet(t, data, 300*time.Millisecond, 20*time.Second)

	loads, maxInFlight := data.counts()
	if loads != 2 {
		t.Errorf("builds = %d, want exactly 2: the in-flight one and the follow-up for the late trigger", loads)
	}
	if maxInFlight != 1 {
		t.Errorf("%d builds ran concurrently, want 1", maxInFlight)
	}
}

// The gate has to reopen, or the overlay would go stale after the first burst.
func TestOverlayTriggerAsync_GateReopensAfterSettling(t *testing.T) {
	data := &slowMenuData{delay: 10 * time.Millisecond}
	pusher := newTestPusher(t, data)

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	pusher.triggerAsync(ctx)
	waitForOverlayQuiet(t, data, 200*time.Millisecond, 20*time.Second)
	first, _ := data.counts()

	pusher.triggerAsync(ctx)
	waitForOverlayQuiet(t, data, 200*time.Millisecond, 20*time.Second)
	second, _ := data.counts()

	if second <= first {
		t.Errorf("builds went %d -> %d; a trigger after settling must start a fresh push", first, second)
	}
}
