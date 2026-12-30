package session

import (
	"bytes"
	"context"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/asheshgoplani/agent-deck/internal/sshcontrol"
)

// RunShell executes a plain shell command on the remote, rather than an
// agent-deck subcommand.
//
// Every other path here speaks to the remote's agent-deck binary, which is the
// right default: the machine that owns a session knows things about it this one
// cannot compute. But a remote only answers verbs its own version has, and a
// remote updates itself on its own schedule. When the controller asks for
// something a stock binary cannot do, reading the file it would have read is
// the difference between a degraded answer and a machine that vanishes from
// the fleet entirely.
//
// This deliberately bypasses the persistent channel, which carries agent-deck
// verbs and nothing else, and goes out as a one-shot exec like the probes that
// already run `uname` this way.
func (r *SSHRunner) RunShell(ctx context.Context, command string) ([]byte, error) {
	timeout := r.commandTimeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()

	if err := ValidateSSHHost(r.Host); err != nil {
		return nil, err
	}
	// Resolve (and create) the per-user ControlPath dir the base args use.
	_ = sshcontrol.Dir()

	// #nosec G204 -- fixed binary; the host was validated above and the
	// remote command is one discrete argv element (no local shell).
	cmd := exec.CommandContext(ctx, "ssh", r.sshBaseArgs(command)...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		// A login shell prints its own banners on stderr, so stdout is the
		// better detail when both have something to say.
		detail := strings.TrimSpace(stderr.String())
		if detail == "" {
			detail = strings.TrimSpace(stdout.String())
		}
		return nil, fmt.Errorf("ssh shell command failed: %w: %s", err, detail)
	}
	return stdout.Bytes(), nil
}

// ShellQuote renders one argument safe for the remote shell. Exported for
// callers outside this package that build a command for RunShell.
func ShellQuote(s string) string { return shellQuote(s) }
