package session

import (
	"context"
	"sync/atomic"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/powersave"
)

const (
	// notifyPollSaving is the daemon's pass interval while powersave is on and
	// no session's hook has fired: the longest a change no hook reports (a
	// shell, a dialog only the pane shows) waits to be seen.
	notifyPollSaving = 10 * time.Second
	// hookSettle keeps the normal pace for a moment after a hook, since the
	// pane a pass reads can settle a second or two after the hook fires.
	hookSettle = 5 * time.Second
)

// hookWake ends a slowed wait when a session's hook fires, so a finished turn
// or a permission prompt is seen about as fast as it is at the normal pace.
type hookWake struct {
	ch   chan struct{}
	last atomic.Int64
}

func newHookWake() *hookWake { return &hookWake{ch: make(chan struct{}, 1)} }

func (h *hookWake) fire() {
	h.last.Store(time.Now().UnixNano())
	select {
	case h.ch <- struct{}{}:
	default:
	}
}

// waitNextPass waits interval, or while powersave is on up to
// notifyPollSaving or the next hook, whichever is first (never less than
// interval). It reports false when ctx ends.
func (d *TransitionDaemon) waitNextPass(ctx context.Context, interval time.Duration) bool {
	start := time.Now()
	select {
	case <-ctx.Done():
		return false
	case <-time.After(interval):
	}
	h := d.hookWake
	for h != nil && time.Since(start) < notifyPollSaving && powersave.Saving() {
		if time.Since(time.Unix(0, h.last.Load())) < hookSettle {
			return true
		}
		select {
		case <-ctx.Done():
			return false
		case <-h.ch:
		case <-time.After(min(2*time.Second, notifyPollSaving-time.Since(start))):
		}
	}
	return true
}
