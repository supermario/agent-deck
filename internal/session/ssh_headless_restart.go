package session

import (
	"context"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// HeadlessRestartReport says what a restart sweep did on one remote.
type HeadlessRestartReport struct {
	// Restarted describes each headless process that was signalled.
	Restarted []string
	// LeftAlone describes processes that look like agent-deck but were
	// deliberately not touched, with the reason.
	LeftAlone []string
}

// Summary renders the report as one line for the CLI.
func (r HeadlessRestartReport) Summary() string {
	switch {
	case len(r.Restarted) == 0 && len(r.LeftAlone) == 0:
		return "no headless agent-deck processes were running"
	case len(r.Restarted) == 0:
		return fmt.Sprintf("nothing to restart; left alone: %s", strings.Join(r.LeftAlone, ", "))
	case len(r.LeftAlone) == 0:
		return fmt.Sprintf("restarted %s", strings.Join(r.Restarted, ", "))
	default:
		return fmt.Sprintf("restarted %s; left alone: %s",
			strings.Join(r.Restarted, ", "), strings.Join(r.LeftAlone, ", "))
	}
}

// remoteProcess is one line of the remote's process table.
type remoteProcess struct {
	PID     int
	Command string
}

// headlessRole names the headless role a command line is running, or "" when
// the process is not a headless agent-deck.
//
// Only roles that survive being killed qualify. A remote-agent is spawned per
// request by the controller and is stateless, so dropping it costs nothing and
// the next command starts a fresh one on the new binary. A TUI is somebody's
// interactive session and is never touched, whoever started it.
func headlessRole(command string) string {
	fields := strings.Fields(command)
	if len(fields) == 0 {
		return ""
	}
	// The binary must actually be agent-deck: match the executable, not a
	// mention of the word somewhere in the arguments (an editor opened on
	// agent-deck's source must not look like a deck process).
	exe := fields[0]
	if slash := strings.LastIndex(exe, "/"); slash >= 0 {
		exe = exe[slash+1:]
	}
	if exe != "agent-deck" {
		return ""
	}

	args := fields[1:]
	if len(args) == 0 {
		return "" // bare `agent-deck` is the TUI
	}
	switch args[0] {
	case "remote-agent":
		return "remote-agent"
	case "web":
		for _, a := range args[1:] {
			if a == "--no-tui" {
				return "web --no-tui"
			}
		}
		return ""
	default:
		return ""
	}
}

// parseRemoteProcesses reads `ps -eo pid=,command=` output.
func parseRemoteProcesses(out string) []remoteProcess {
	var procs []remoteProcess
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		space := strings.IndexByte(line, ' ')
		if space <= 0 {
			continue
		}
		pid, err := strconv.Atoi(line[:space])
		if err != nil {
			continue
		}
		procs = append(procs, remoteProcess{PID: pid, Command: strings.TrimSpace(line[space+1:])})
	}
	return procs
}

// RestartHeadlessAgents drops the remote's headless agent-deck processes so the
// next command runs the binary that was just deployed. A running process keeps
// executing the inode it started from, so without this a remote keeps serving
// from the old binary until something happens to restart it.
//
// Interactive sessions are never signalled: killing somebody's TUI to pick up a
// new binary is not a trade this makes for them.
//
// The kill is scheduled a second into the future and detached, because the
// command carrying it may itself be running inside one of the processes being
// restarted; signalling them inline would cut off the reply.
func (r *SSHRunner) RestartHeadlessAgents(ctx context.Context) (HeadlessRestartReport, error) {
	var report HeadlessRestartReport

	listCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	out, err := r.remoteExec(listCtx, "ps -eo pid=,command=", nil)
	if err != nil {
		return report, fmt.Errorf("could not list remote processes: %w", err)
	}

	byRole := map[string][]int{}
	for _, p := range parseRemoteProcesses(string(out)) {
		role := headlessRole(p.Command)
		if role == "" {
			continue
		}
		byRole[role] = append(byRole[role], p.PID)
	}
	if len(byRole) == 0 {
		return report, nil
	}

	var pids []int
	roles := make([]string, 0, len(byRole))
	for role := range byRole {
		roles = append(roles, role)
	}
	sort.Strings(roles)
	for _, role := range roles {
		ps := byRole[role]
		sort.Ints(ps)
		pids = append(pids, ps...)
		report.Restarted = append(report.Restarted, fmt.Sprintf("%d x %s", len(ps), role))
	}

	args := make([]string, 0, len(pids))
	for _, pid := range pids {
		args = append(args, strconv.Itoa(pid))
	}
	killCtx, killCancel := context.WithTimeout(ctx, 20*time.Second)
	defer killCancel()
	cmd := fmt.Sprintf("nohup sh -c 'sleep 1; kill -TERM %s' >/dev/null 2>&1 &", strings.Join(args, " "))
	if _, err := r.remoteExec(killCtx, cmd, nil); err != nil {
		return report, fmt.Errorf("could not signal remote processes: %w", err)
	}
	return report, nil
}
