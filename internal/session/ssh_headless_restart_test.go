package session

import "testing"

// The rule that matters: an interactive deck is somebody sitting in front of a
// session, and a deploy must never signal one. Everything not positively
// recognised as a restartable headless role is left alone.
func TestHeadlessRole_NeverMatchesInteractiveOrUnrelated(t *testing.T) {
	for _, command := range []string{
		"agent-deck",                           // the TUI
		"/Users/mario/.local/bin/agent-deck",   // the TUI by absolute path
		"agent-deck web",                       // web WITH a TUI
		"agent-deck web --listen 0.0.0.0:8420", // still a TUI
		"agent-deck attach my-session",
		"agent-deck list --json",
		"vim /Users/mario/dev/agent-deck/main.go", // merely mentions the name
		"tail -f agent-deck.log",
		"",
		"   ",
	} {
		if role := headlessRole(command); role != "" {
			t.Errorf("headlessRole(%q) = %q, want \"\": this must not be restarted", command, role)
		}
	}
}

func TestHeadlessRole_MatchesRestartableRoles(t *testing.T) {
	cases := map[string]string{
		"agent-deck remote-agent":                                           "remote-agent",
		"/Users/mario/.local/bin/agent-deck remote-agent":                   "remote-agent",
		"agent-deck web --no-tui --listen 127.0.0.1:8421":                   "web --no-tui",
		"/opt/homebrew/bin/agent-deck web --listen 127.0.0.1:8421 --no-tui": "web --no-tui",
	}
	for command, want := range cases {
		if got := headlessRole(command); got != want {
			t.Errorf("headlessRole(%q) = %q, want %q", command, got, want)
		}
	}
}

func TestParseRemoteProcesses(t *testing.T) {
	out := "  47141 /Users/mario/.local/bin/agent-deck remote-agent\n" +
		" 63622 agent-deck\n" +
		"garbage line\n" +
		"\n" +
		" 66043 /Users/mario/.local/bin/agent-deck remote-agent\n"

	procs := parseRemoteProcesses(out)
	if len(procs) != 3 {
		t.Fatalf("parsed %d processes, want 3 (the unparseable line is skipped)", len(procs))
	}
	if procs[0].PID != 47141 || procs[0].Command != "/Users/mario/.local/bin/agent-deck remote-agent" {
		t.Errorf("first process = %+v", procs[0])
	}

	headless := 0
	for _, p := range procs {
		if headlessRole(p.Command) != "" {
			headless++
		}
	}
	if headless != 2 {
		t.Errorf("headless processes = %d, want 2: the bare TUI at 63622 is not one", headless)
	}
}

func TestHeadlessRestartReport_Summary(t *testing.T) {
	var empty HeadlessRestartReport
	if empty.Summary() != "no headless agent-deck processes were running" {
		t.Errorf("empty summary = %q", empty.Summary())
	}
	r := HeadlessRestartReport{Restarted: []string{"2 x remote-agent"}}
	if r.Summary() != "restarted 2 x remote-agent" {
		t.Errorf("summary = %q", r.Summary())
	}
}
