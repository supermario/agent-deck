package tmux

import (
	"strings"
	"testing"
)

// An idle Claude conductor that captured another session's pane into its tool
// output kept that pane's spinner line ("✢ Slithering… (2m 41s · ↓ 8.7k
// tokens · thinking)") on screen. The whole-pane spinner scan read it as live
// work, so the idle conductor reported "running" for hours after its Stop hook
// went stale and `session send --defer-if-busy` timed out after 30 minutes.
// Captured from a live pane (2026-11-23), text shortened.
const claudeIdleWithQuotedSpinnerPane = `⏺ Bash(agent-deck session show --json worker | grep status; tmux capture-pane -p -t agentdeck_worker | tail -20)
  ⎿    "status": "error",
       "substate": "running",
          1. touch y ran and created the empty file y.
          2. touch z did not run.
          x
          y
       ⎿  Shell cwd was reset to /tmp
       ⎿  (timeout 2m)
     ✢ Slithering… (2m 41s · ↓ 8.7k tokens · thinking)
       ⎿  Tip: Share Claude Code and earn usage credits · /passes
     ─────────────────────────────────────────────────────────────── worker ─
     ❯
     ─────────────────────────────────────────────────────────────────────────
       Opus (1M context) | ctx: 9% | $22.79
       ⏵⏵ bypass permissions on · 13 shells · ⧉ 4 · ← for agents
       ⏺ main
       ◯ fork             Checking Postgres collation         23m 0s · ↓ 298.7k tokens
       ◯ fork             Removing work directories        1h 22m 5s · ↓ 316.5k tokens

∴ The service looks fine, so the error was a one-off flap.

⏺ Bash(attention judge 46 category=fyi priority=20 | head -1)
  ⎿  done: [46] worker

⏺ Set 46 to fyi p20. The error was a false alarm.

✻ Cooked for 10s · done Sunday 7:08 am

❯ [agent-deck from:ea888ebc] Re-read CLAUDE.md now and reply with one line.

⏺ I've re-read CLAUDE.md and loaded the new rules.

✻ Cogitated for 5s · done 9:00 am
                                                                     new task? /clear to save 139k tokens
───────────────────────────────────────────────────────────────────── conductor-attention-personal ─
❯
─────────────────────────────────────────────────────────────────────────────────────────────────────
  Opus | ctx: 14% | $52.19
  ⏵⏵ bypass permissions on (shift+tab to cycle)`

func newClaudeTestSession(name string) *Session {
	s := NewSession(name, "/tmp")
	s.Command = "claude"
	return s
}

func TestClaudeQuotedSpinnerInScrollbackIsNotBusy(t *testing.T) {
	s := newClaudeTestSession("quoted-spinner")
	if s.hasBusyIndicator(claudeIdleWithQuotedSpinnerPane) {
		t.Fatal("idle Claude pane read as busy: a spinner quoted in old tool output was taken for the live spinner")
	}
	if !s.hasPromptIndicator(claudeIdleWithQuotedSpinnerPane) {
		t.Fatal("idle Claude pane should show its prompt")
	}
	if got := NewPromptDetector("claude").ClassifySubstate(claudeIdleWithQuotedSpinnerPane); got != SubstateIdleAtEmptyPrompt {
		t.Fatalf("substate = %q, want %q", got, SubstateIdleAtEmptyPrompt)
	}
}

// The same quoted spinner close to the composer, but above the finished
// turn's summary line, is history too.
func TestClaudeSpinnerAboveCompletedTurnIsNotBusy(t *testing.T) {
	pane := strings.Join([]string{
		"⏺ Bash(tmux capture-pane -p -t worker | tail -3)",
		"  ⎿  worker output",
		"     ✶ Pondering… (12s · ↓ 1.1k tokens)",
		"",
		"⏺ The worker is still pondering.",
		"",
		"✻ Worked for 4s · done 9:00 am",
		"",
		"────────────────────────────────────────── main ─",
		"❯ ",
		"──────────────────────────────────────────────────",
		"  ⏵⏵ bypass permissions on (shift+tab to cycle)",
	}, "\n")
	if newClaudeTestSession("above-summary").hasBusyIndicator(pane) {
		t.Fatal("a spinner line above a completed-turn summary was read as live work")
	}
}

// Guard: the real live spinner just above the composer stays busy, including
// with background agent rows under the footer.
func TestClaudeLiveSpinnerAboveComposerStillBusy(t *testing.T) {
	live := strings.Join([]string{
		"❯ do the thing",
		"",
		"✻ Worked for 3s · done 8:59 am",
		"",
		"❯ and the next thing",
		"",
		"⏺ Bash(go build ./...)",
		"  ⎿  Running…",
		"",
		"✢ Slithering… (2m 41s · ↓ 8.7k tokens · thinking)",
		"  ⎿  Tip: Use /clear to start fresh",
		"",
		"────────────────────────────────────────── main ─",
		"❯ ",
		"──────────────────────────────────────────────────",
		"  Opus | ctx: 9%",
		"  ⏵⏵ bypass permissions on · 2 shells · ← for agents",
		"  ⏺ main",
		"  ◯ fork   Checking collation      23m 0s · ↓ 298.7k tokens",
		"  ◯ fork   Removing directories  1h 22m 5s · ↓ 316.5k tokens",
	}, "\n")
	// Strip the timing so only the spinner fallback can see the work.
	bare := strings.Replace(live, " (2m 41s · ↓ 8.7k tokens · thinking)", "", 1)
	for name, pane := range map[string]string{"with timing": live, "spinner only": bare} {
		if !newClaudeTestSession("live-" + name).hasBusyIndicator(pane) {
			t.Errorf("%s: live Claude spinner above the composer not detected as busy", name)
		}
	}
}
