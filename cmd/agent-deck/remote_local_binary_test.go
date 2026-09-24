package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

type localBinaryStub struct {
	version    string
	found      bool
	goos       string
	goarch     string
	platErr    error
	installErr error
	report     string

	installs  int
	installed []byte
	gotVer    string
}

func (s *localBinaryStub) CheckBinary(context.Context) (string, bool) { return s.version, s.found }

func (s *localBinaryStub) DetectPlatform(context.Context) (string, string, error) {
	if s.platErr != nil {
		return "", "", s.platErr
	}
	return s.goos, s.goarch, nil
}

func (s *localBinaryStub) InstallBinary(_ context.Context, data []byte, expected string) error {
	s.installs++
	s.installed = append([]byte(nil), data...)
	s.gotVer = expected
	return s.installErr
}

func (s *localBinaryStub) LastInstallReport() string { return s.report }

// fakeLocalBinary points localExecutable at a temp file standing in for the
// running controller's own binary.
func fakeLocalBinary(t *testing.T, contents string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "agent-deck")
	if err := os.WriteFile(path, []byte(contents), 0o755); err != nil {
		t.Fatal(err)
	}
	orig := localExecutable
	localExecutable = func() (string, error) { return path, nil }
	t.Cleanup(func() { localExecutable = orig })
	return path
}

func useStub(t *testing.T, stub *localBinaryStub) {
	t.Helper()
	orig := newLocalBinaryPusher
	newLocalBinaryPusher = func(string, session.RemoteConfig) localBinaryPusher { return stub }
	t.Cleanup(func() { newLocalBinaryPusher = orig })
}

func oneRemote() map[string]session.RemoteConfig {
	return map[string]session.RemoteConfig{"work": {Host: "mario@wbtmbp"}}
}

// The reason the flag exists: a fork build carries the same version string as
// the release it descends from, so the release path calls the remote "current"
// and deploys nothing. --local-binary must deploy anyway, and must send the
// bytes on this disk rather than anything fetched.
func TestRunLocalBinaryUpdates_DeploysEvenWhenVersionsMatch(t *testing.T) {
	fakeLocalBinary(t, "fork-build-bytes")
	stub := &localBinaryStub{
		version: "1.16.10", found: true,
		goos: runtime.GOOS, goarch: runtime.GOARCH,
		report: "installed to /usr/local/bin/agent-deck",
	}
	useStub(t, stub)

	results := runLocalBinaryUpdates(context.Background(), oneRemote(), "1.16.10", false)

	if len(results) != 1 {
		t.Fatalf("got %d results, want 1", len(results))
	}
	if results[0].Outcome != session.RemoteUpdateOutcomeUpdated {
		t.Errorf("outcome = %v (err %v), want Updated", results[0].Outcome, results[0].Err)
	}
	if stub.installs != 1 {
		t.Fatalf("installs = %d, want 1", stub.installs)
	}
	if string(stub.installed) != "fork-build-bytes" {
		t.Errorf("deployed %q, want the local binary's bytes", stub.installed)
	}
	if stub.gotVer != "1.16.10" {
		t.Errorf("expected version passed to installer = %q, want 1.16.10", stub.gotVer)
	}
	if results[0].From != "1.16.10" || results[0].To != "1.16.10" {
		t.Errorf("from/to = %q/%q, want both 1.16.10", results[0].From, results[0].To)
	}
	if results[0].Note != stub.report {
		t.Errorf("note = %q, want the installer's report", results[0].Note)
	}
}

// The architecture guard: pushing a Mac binary to a Linux box would leave the
// remote with an agent-deck it cannot execute, so nothing is written at all.
func TestRunLocalBinaryUpdates_RefusesArchitectureMismatch(t *testing.T) {
	fakeLocalBinary(t, "mac-build")
	stub := &localBinaryStub{version: "1.16.10", found: true, goos: "plan9", goarch: "mips64"}
	useStub(t, stub)

	results := runLocalBinaryUpdates(context.Background(), oneRemote(), "1.16.10", false)

	if results[0].Outcome != session.RemoteUpdateOutcomeFailed {
		t.Errorf("outcome = %v, want Failed", results[0].Outcome)
	}
	if stub.installs != 0 {
		t.Fatalf("installs = %d, want 0: nothing may be written on a mismatch", stub.installs)
	}
	msg := results[0].Err.Error()
	for _, want := range []string{"plan9/mips64", runtime.GOOS + "/" + runtime.GOARCH} {
		if !strings.Contains(msg, want) {
			t.Errorf("error %q does not name %q", msg, want)
		}
	}
}

// A remote that cannot be probed is left alone rather than written to blind.
func TestRunLocalBinaryUpdates_PlatformProbeFailureDeploysNothing(t *testing.T) {
	fakeLocalBinary(t, "mac-build")
	stub := &localBinaryStub{platErr: errors.New("ssh: connect timed out")}
	useStub(t, stub)

	results := runLocalBinaryUpdates(context.Background(), oneRemote(), "1.16.10", false)

	if results[0].Outcome != session.RemoteUpdateOutcomeFailed {
		t.Errorf("outcome = %v, want Failed", results[0].Outcome)
	}
	if stub.installs != 0 {
		t.Errorf("installs = %d, want 0", stub.installs)
	}
}

// A failed deploy is reported as failed, and still carries the installer's
// account of what it managed to change before it stopped.
func TestRunLocalBinaryUpdates_InstallFailureIsReported(t *testing.T) {
	fakeLocalBinary(t, "mac-build")
	stub := &localBinaryStub{
		goos: runtime.GOOS, goarch: runtime.GOARCH,
		installErr: errors.New("permission denied"),
		report:     "deployed to /usr/local/bin/agent-deck, configured path untouched",
	}
	useStub(t, stub)

	results := runLocalBinaryUpdates(context.Background(), oneRemote(), "1.16.10", false)

	if results[0].Outcome != session.RemoteUpdateOutcomeFailed {
		t.Errorf("outcome = %v, want Failed", results[0].Outcome)
	}
	if !strings.Contains(results[0].Err.Error(), "permission denied") {
		t.Errorf("err = %v, want the installer's cause", results[0].Err)
	}
	if results[0].Note != stub.report {
		t.Errorf("note = %q, want the installer's report", results[0].Note)
	}
}

func TestCheckLocalBinaryPlatform(t *testing.T) {
	if err := checkLocalBinaryPlatform(runtime.GOOS, runtime.GOARCH); err != nil {
		t.Errorf("same platform must pass, got %v", err)
	}
	if err := checkLocalBinaryPlatform(runtime.GOOS, "mips64"); err == nil {
		t.Error("a different arch on the same OS must be refused")
	}
	if err := checkLocalBinaryPlatform("plan9", runtime.GOARCH); err == nil {
		t.Error("a different OS on the same arch must be refused")
	}
}

// os.Executable can hand back a symlink; it is the real file that has to
// travel, so the link is resolved before reading.
func TestReadLocalBinary_ResolvesSymlink(t *testing.T) {
	dir := t.TempDir()
	real := filepath.Join(dir, "agent-deck-real")
	if err := os.WriteFile(real, []byte("real-bytes"), 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "agent-deck")
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	orig := localExecutable
	localExecutable = func() (string, error) { return link, nil }
	t.Cleanup(func() { localExecutable = orig })

	data, path, err := readLocalBinary()
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "real-bytes" {
		t.Errorf("read %q, want the link target's bytes", data)
	}
	wantPath, _ := filepath.EvalSymlinks(real)
	if path != wantPath {
		t.Errorf("path = %q, want the resolved %q", path, wantPath)
	}
}

func TestReadLocalBinary_RejectsEmptyFile(t *testing.T) {
	fakeLocalBinary(t, "")
	if _, _, err := readLocalBinary(); err == nil {
		t.Error("an empty binary must not be deployed")
	}
}

// restartStub records whether the deploy asked for a headless restart.
type restartStub struct {
	localBinaryStub
	calls  int
	report session.HeadlessRestartReport
	err    error
}

func (s *restartStub) RestartHeadlessAgents(context.Context) (session.HeadlessRestartReport, error) {
	s.calls++
	return s.report, s.err
}

// A deployed binary does not take effect in a process that is already running,
// so a successful push restarts the remote's headless processes by default.
func TestRunLocalBinaryUpdates_RestartsHeadlessAfterDeploy(t *testing.T) {
	fakeLocalBinary(t, "mac-build")
	stub := &restartStub{
		localBinaryStub: localBinaryStub{goos: runtime.GOOS, goarch: runtime.GOARCH},
		report:          session.HeadlessRestartReport{Restarted: []string{"2 x remote-agent"}},
	}
	orig := newLocalBinaryPusher
	newLocalBinaryPusher = func(string, session.RemoteConfig) localBinaryPusher { return stub }
	t.Cleanup(func() { newLocalBinaryPusher = orig })

	results := runLocalBinaryUpdates(context.Background(), oneRemote(), "1.16.10", true)

	if stub.calls != 1 {
		t.Fatalf("restart calls = %d, want 1", stub.calls)
	}
	if !strings.Contains(results[0].Note, "2 x remote-agent") {
		t.Errorf("note = %q, want it to report what was restarted", results[0].Note)
	}
}

// A failed deploy must never restart anything: the remote is still running the
// binary it had, and that is the one that should keep serving.
func TestRunLocalBinaryUpdates_NoRestartWhenDeployFails(t *testing.T) {
	fakeLocalBinary(t, "mac-build")
	stub := &restartStub{
		localBinaryStub: localBinaryStub{
			goos: runtime.GOOS, goarch: runtime.GOARCH,
			installErr: errors.New("permission denied"),
		},
	}
	orig := newLocalBinaryPusher
	newLocalBinaryPusher = func(string, session.RemoteConfig) localBinaryPusher { return stub }
	t.Cleanup(func() { newLocalBinaryPusher = orig })

	runLocalBinaryUpdates(context.Background(), oneRemote(), "1.16.10", true)

	if stub.calls != 0 {
		t.Errorf("restart calls = %d, want 0 after a failed deploy", stub.calls)
	}
}

// A restart that fails is reported, not swallowed, and does not turn a
// successful install into a failure.
func TestRunLocalBinaryUpdates_RestartFailureIsReportedNotFatal(t *testing.T) {
	fakeLocalBinary(t, "mac-build")
	stub := &restartStub{
		localBinaryStub: localBinaryStub{goos: runtime.GOOS, goarch: runtime.GOARCH},
		err:             errors.New("ssh closed"),
	}
	orig := newLocalBinaryPusher
	newLocalBinaryPusher = func(string, session.RemoteConfig) localBinaryPusher { return stub }
	t.Cleanup(func() { newLocalBinaryPusher = orig })

	results := runLocalBinaryUpdates(context.Background(), oneRemote(), "1.16.10", true)

	if results[0].Outcome != session.RemoteUpdateOutcomeUpdated {
		t.Errorf("outcome = %v, want Updated: the binary did land", results[0].Outcome)
	}
	if !strings.Contains(results[0].Note, "headless restart failed") {
		t.Errorf("note = %q, want the restart failure surfaced", results[0].Note)
	}
}

// Opting out leaves the remote's processes alone.
func TestRunLocalBinaryUpdates_RestartCanBeDisabled(t *testing.T) {
	fakeLocalBinary(t, "mac-build")
	stub := &restartStub{localBinaryStub: localBinaryStub{goos: runtime.GOOS, goarch: runtime.GOARCH}}
	orig := newLocalBinaryPusher
	newLocalBinaryPusher = func(string, session.RemoteConfig) localBinaryPusher { return stub }
	t.Cleanup(func() { newLocalBinaryPusher = orig })

	runLocalBinaryUpdates(context.Background(), oneRemote(), "1.16.10", false)

	if stub.calls != 0 {
		t.Errorf("restart calls = %d, want 0 when restarting is switched off", stub.calls)
	}
}
