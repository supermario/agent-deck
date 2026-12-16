// Package powersave slows background polling while the machine runs headless
// on its battery: unplugged with the lid closed, where nobody is looking and
// every poll costs running time. Plugged in, or with the lid open, every
// interval is exactly what the caller asked for.
//
// Work done because someone asked (an API request, a session's hook) is never
// slowed; only loops that poll on their own schedule read their interval here.
//
// AGENTDECK_POWERSAVE=0 turns it off, =1 forces it on (for testing).
package powersave

import (
	"os"
	"sync"
	"time"
)

// recheck bounds both how stale the power state can be and how long a slowed
// wait takes to notice that the lid opened or power came back.
const recheck = 2 * time.Second

var (
	mu      sync.Mutex
	checked time.Time
	saving  bool
	probe   = headlessOnBattery // replaced in tests
)

// Saving reports whether polling should be slowed now. It is cheap enough for
// any loop: the power state is read natively (no process) at most every
// recheck.
func Saving() bool {
	switch os.Getenv("AGENTDECK_POWERSAVE") {
	case "0":
		return false
	case "1":
		return true
	}
	mu.Lock()
	defer mu.Unlock()
	if now := time.Now(); checked.IsZero() || now.Sub(checked) >= recheck {
		saving, checked = probe(), now
	}
	return saving
}

// Interval is normal, or at least slow while saving.
func Interval(normal, slow time.Duration) time.Duration {
	if slow > normal && Saving() {
		return slow
	}
	return normal
}

// Ticker is a time.Ticker whose period follows Interval. Like time.Ticker it
// drops ticks for a slow reader.
type Ticker struct {
	C    <-chan time.Time
	stop chan struct{}
	once sync.Once
}

// NewTicker ticks every normal, or every slow while saving.
func NewTicker(normal, slow time.Duration) *Ticker {
	c := make(chan time.Time, 1)
	t := &Ticker{C: c, stop: make(chan struct{})}
	go func() {
		timer := time.NewTimer(normal)
		defer timer.Stop()
		last := time.Now()
		for {
			select {
			case <-t.stop:
				return
			case now := <-timer.C:
				// Slowed waits run in steps, so the normal pace returns
				// within recheck of the lid opening.
				if left := Interval(normal, slow) - now.Sub(last); left > time.Millisecond {
					timer.Reset(min(left, recheck))
					continue
				}
				last = now
				select {
				case c <- now:
				default:
				}
				timer.Reset(normal)
			}
		}
	}()
	return t
}

// Stop ends the ticker. It does not close C.
func (t *Ticker) Stop() { t.once.Do(func() { close(t.stop) }) }
