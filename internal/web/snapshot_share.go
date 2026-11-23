package web

// sharedSnapshot lets the server's background loops share one menu snapshot.
//
// A snapshot is not cheap: with no TUI feeding the in-memory store (the
// headless `web --no-tui` service), every LoadMenuSnapshot reopens storage,
// reloads every instance and probes tmux for each one. The overlay pusher (every
// 5 s) and the voice watcher each did that on their own schedule, about 48
// tmux probes a couple of times every five seconds, which held the service near
// a full core all day. Through this they share one: a snapshot younger than ttl
// is reused, and callers that arrive while one is being built wait for it
// rather than starting their own.
//
// Only the background loops use it. Request handlers keep reading the loader
// directly, so whatever Mario does on the phone is answered from fresh state.

import (
	"sync"
	"time"
)

type sharedSnapshot struct {
	loader MenuDataLoader
	ttl    time.Duration
	now    func() time.Time

	mu       sync.Mutex
	snap     *MenuSnapshot
	at       time.Time
	building *sharedBuild
}

type sharedBuild struct {
	done chan struct{}
	snap *MenuSnapshot
	err  error
}

func newSharedSnapshot(loader MenuDataLoader, ttl time.Duration) *sharedSnapshot {
	return &sharedSnapshot{loader: loader, ttl: ttl, now: time.Now}
}

// LoadMenuSnapshot satisfies MenuDataLoader, so the overlay pusher takes it in
// place of the plain loader. Callers must treat the snapshot as read-only.
func (c *sharedSnapshot) LoadMenuSnapshot() (*MenuSnapshot, error) {
	c.mu.Lock()
	if c.snap != nil && c.now().Sub(c.at) < c.ttl {
		snap := c.snap
		c.mu.Unlock()
		return snap, nil
	}
	if b := c.building; b != nil {
		c.mu.Unlock()
		<-b.done
		return b.snap, b.err
	}
	b := &sharedBuild{done: make(chan struct{})}
	c.building = b
	c.mu.Unlock()

	b.snap, b.err = c.loader.LoadMenuSnapshot()

	c.mu.Lock()
	if b.err == nil {
		c.snap, c.at = b.snap, c.now()
	}
	c.building = nil
	c.mu.Unlock()
	close(b.done)
	return b.snap, b.err
}
