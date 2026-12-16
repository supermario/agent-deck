package powersave

import (
	"testing"
	"time"
)

func TestInterval(t *testing.T) {
	t.Setenv("AGENTDECK_POWERSAVE", "0")
	if got := Interval(time.Second, 10*time.Second); got != time.Second {
		t.Fatalf("normal: %v", got)
	}
	t.Setenv("AGENTDECK_POWERSAVE", "1")
	if got := Interval(time.Second, 10*time.Second); got != 10*time.Second {
		t.Fatalf("saving: %v", got)
	}
	if got := Interval(time.Minute, 10*time.Second); got != time.Minute {
		t.Fatalf("saving must never speed a loop up: %v", got)
	}
}

func TestTickerFollowsMode(t *testing.T) {
	count := func(mode string) int {
		t.Setenv("AGENTDECK_POWERSAVE", mode)
		tk := NewTicker(20*time.Millisecond, 200*time.Millisecond)
		defer tk.Stop()
		n, end := 0, time.After(500*time.Millisecond)
		for {
			select {
			case <-tk.C:
				n++
			case <-end:
				return n
			}
		}
	}
	if n := count("0"); n < 10 {
		t.Errorf("normal pace ticked %d times in 500ms", n)
	}
	if n := count("1"); n < 1 || n > 3 {
		t.Errorf("saving pace ticked %d times in 500ms", n)
	}
}
