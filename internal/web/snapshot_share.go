package web

// sharedSnapshot lets the server's background loops share one menu snapshot.
//
// A snapshot is not cheap: with no TUI feeding the in-memory store (the
// headless `web --no-tui` service), every LoadMenuSnapshot reopens storage,
// reloads every instance and probes tmux for each one. The overlay pusher (every
// 5 s), the voice watcher (4 s) and each open phone or iPad (3 to 5 s) each did
// that on their own schedule, about 48
// tmux probes a couple of times every five seconds, which held the service near
// a full core all day. Through this they share one: a snapshot younger than ttl
// is reused, and callers that arrive while one is being built wait for it
// rather than starting their own.
//
// The phone's session list (polled every few seconds by the phone and the
// iPad) reads through it too. Other request handlers keep reading the loader
// directly.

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

// LoadMenuSnapshot satisfies MenuDataLoader, so the overlay pusher and the
// phone's session list take it in place of the plain loader. Each caller gets
// its own copy of the rows: some write fresher hook statuses into them.
func (c *sharedSnapshot) LoadMenuSnapshot() (*MenuSnapshot, error) {
	c.mu.Lock()
	if c.snap != nil && c.now().Sub(c.at) < c.ttl {
		snap := c.snap
		c.mu.Unlock()
		return cloneMenuSnapshot(snap), nil
	}
	if b := c.building; b != nil {
		c.mu.Unlock()
		<-b.done
		return cloneMenuSnapshot(b.snap), b.err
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
	return cloneMenuSnapshot(b.snap), b.err
}

// cloneMenuSnapshot copies the snapshot, its items and each session row, so a
// caller can change a row's status without touching anyone else's. Slices
// inside a row are shared and must not be changed.
func cloneMenuSnapshot(snap *MenuSnapshot) *MenuSnapshot {
	if snap == nil {
		return nil
	}
	out := *snap
	out.Items = make([]MenuItem, len(snap.Items))
	copy(out.Items, snap.Items)
	for i := range out.Items {
		if se := out.Items[i].Session; se != nil {
			row := *se
			out.Items[i].Session = &row
		}
	}
	return &out
}
