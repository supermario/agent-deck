package web

import (
	"fmt"
	"testing"
	"time"
)

// Re-reading every session's live status on every snapshot build is what made a
// build take seconds: the work is per session and a build runs every few
// seconds. Each session is due at most once per interval, not once per build.
func TestShouldRefreshStatus_RateLimitsPerSession(t *testing.T) {
	now := time.Now()
	svc := NewSessionDataService("test")
	svc.now = func() time.Time { return now }

	if !svc.shouldRefreshStatus("a") {
		t.Fatal("a session seen for the first time must be read immediately")
	}
	if svc.shouldRefreshStatus("a") {
		t.Error("a build moments later must not re-read the same session")
	}
	if !svc.shouldRefreshStatus("b") {
		t.Error("an unrelated session must not be held back by another's schedule")
	}

	now = now.Add(statusRefreshInterval - time.Second)
	if svc.shouldRefreshStatus("a") {
		t.Error("still inside the interval, so still no re-read")
	}

	now = now.Add(2 * time.Second)
	if !svc.shouldRefreshStatus("a") {
		t.Error("once the interval has passed the session must be re-read")
	}
}

// The shape that caused the problem: many builds in quick succession over many
// sessions. Each session should be read once, not once per build.
func TestShouldRefreshStatus_ManyBuildsReadEachSessionOnce(t *testing.T) {
	now := time.Now()
	svc := NewSessionDataService("test")
	svc.now = func() time.Time { return now }

	ids := []string{"s1", "s2", "s3", "s4", "s5"}
	reads := 0
	for build := 0; build < 10; build++ {
		for _, id := range ids {
			if svc.shouldRefreshStatus(id) {
				reads++
			}
		}
		now = now.Add(time.Second) // a build every second, as the pusher does
	}

	if reads != len(ids) {
		t.Errorf("%d status reads over 10 builds of %d sessions, want %d (one each)", reads, len(ids), len(ids))
	}
}

// A session with no id has no schedule to key off, so it must never be skipped.
func TestShouldRefreshStatus_EmptyIDAlwaysReads(t *testing.T) {
	svc := NewSessionDataService("test")
	first := svc.shouldRefreshStatus("")
	second := svc.shouldRefreshStatus("")
	if !first || !second {
		t.Error("a session with no id must never be throttled out of a status read")
	}
}

// A pane with no output since its last re-read can't have changed state, so
// it waits for the quiet recheck; output (a new window_activity) makes it due
// again after the normal interval.
func TestShouldRefreshStatusAt_QuietPaneWaitsLonger(t *testing.T) {
	now := time.Now()
	svc := NewSessionDataService("test")
	svc.now = func() time.Time { return now }

	if !svc.shouldRefreshStatusAt("a", 100) {
		t.Fatal("first sight is always due")
	}
	now = now.Add(statusRefreshInterval + time.Second)
	if svc.shouldRefreshStatusAt("a", 100) {
		t.Error("no output since the last re-read: not due yet")
	}
	if !svc.shouldRefreshStatusAt("a", 101) {
		t.Error("new output after the interval: due")
	}
	now = now.Add(quietRecheckFor("a") + time.Second)
	if !svc.shouldRefreshStatusAt("a", 101) {
		t.Error("a quiet pane is still re-read after the quiet recheck")
	}
	now = now.Add(statusRefreshInterval + time.Second)
	if !svc.shouldRefreshStatusAt("b", 0) || !svc.shouldRefreshStatusAt("c", 0) {
		t.Error("first sight is always due")
	}
	now = now.Add(statusRefreshInterval + time.Second)
	if svc.shouldRefreshStatusAt("b", 0) {
		t.Error("unknown activity waits longer than the normal interval")
	}
	now = now.Add(statusUnknownRecheck)
	if !svc.shouldRefreshStatusAt("b", 0) {
		t.Error("unknown activity is re-read after statusUnknownRecheck")
	}
}

func TestQuietRecheckFor_SpreadsSessions(t *testing.T) {
	seen := map[time.Duration]bool{}
	for i := 0; i < 50; i++ {
		d := quietRecheckFor(fmt.Sprintf("session-%d", i))
		if d < statusQuietRecheck || d > statusQuietRecheck*3/2 {
			t.Fatalf("interval %v outside [%v, %v]", d, statusQuietRecheck, statusQuietRecheck*3/2)
		}
		if quietRecheckFor(fmt.Sprintf("session-%d", i)) != d {
			t.Fatal("interval must be stable per session")
		}
		seen[d] = true
	}
	if len(seen) < 40 {
		t.Errorf("only %d distinct intervals across 50 sessions", len(seen))
	}
}
