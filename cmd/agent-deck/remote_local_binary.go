package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"

	"github.com/asheshgoplani/agent-deck/internal/session"
)

// localBinaryPusher is the slice of SSHRunner a --local-binary push needs:
// the version probe and platform probe that precede the upload, and the
// installer that places and verifies it. A named interface so tests
// substitute a stub.
type localBinaryPusher interface {
	CheckBinary(ctx context.Context) (version string, found bool)
	DetectPlatform(ctx context.Context) (goos, goarch string, err error)
	InstallBinary(ctx context.Context, binaryData []byte, expectedVersion string) error
}

// headlessRestarter is the optional part of a pusher that can restart the
// remote's headless processes after a deploy; SSHRunner implements it.
type headlessRestarter interface {
	RestartHeadlessAgents(ctx context.Context) (session.HeadlessRestartReport, error)
}

// newLocalBinaryPusher builds the pusher for one remote. A package variable
// so tests substitute a stub; nil means NewSSHRunner.
var newLocalBinaryPusher func(name string, rc session.RemoteConfig) localBinaryPusher

func localBinaryPusherFor(name string, rc session.RemoteConfig) localBinaryPusher {
	if newLocalBinaryPusher != nil {
		return newLocalBinaryPusher(name, rc)
	}
	return session.NewSSHRunner(name, rc)
}

// localExecutable resolves the running binary's path. Indirected for tests.
var localExecutable = os.Executable

// localInstallReporter is the optional part of a pusher that says where the
// binary landed; SSHRunner implements it.
type localInstallReporter interface{ LastInstallReport() string }

// readLocalBinary returns the bytes of the binary this controller is running.
// Symlinks are resolved first: os.Executable can hand back a link, and it is
// the real file that has to travel.
func readLocalBinary() ([]byte, string, error) {
	path, err := localExecutable()
	if err != nil {
		return nil, "", fmt.Errorf("could not locate this controller's own binary: %w", err)
	}
	if resolved, rerr := filepath.EvalSymlinks(path); rerr == nil {
		path = resolved
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, path, fmt.Errorf("could not read %s: %w", path, err)
	}
	if len(data) == 0 {
		return nil, path, fmt.Errorf("%s is empty", path)
	}
	return data, path, nil
}

// checkLocalBinaryPlatform is the architecture guard. The local binary is a
// compiled artifact for exactly one platform, so it may only be pushed to a
// remote reporting the same GOOS/GOARCH. Without this check a Mac controller
// would happily install an unrunnable binary onto a Linux box and leave it
// with no working agent-deck at all.
func checkLocalBinaryPlatform(goos, goarch string) error {
	if goos == runtime.GOOS && goarch == runtime.GOARCH {
		return nil
	}
	return fmt.Errorf("architecture mismatch: remote is %s/%s but this controller's binary is %s/%s; cross-build for the remote and deploy that, or drop --local-binary to install a release",
		goos, goarch, runtime.GOOS, runtime.GOARCH)
}

// runLocalBinaryUpdates pushes this controller's own binary to each remote in
// name order.
//
// Unlike the release path it never contacts GitHub and never compares
// versions. A source build reports the version of the release it was built
// from, so "is it newer" cannot decide anything here: a fork build and the
// release it descends from share a version string while being entirely
// different binaries. Passing the flag is the decision, which is why this
// path exists separately rather than as a flag threaded through
// UpdateRemotes (whose whole contract is "only ever move a remote forward").
func runLocalBinaryUpdates(ctx context.Context, remotes map[string]session.RemoteConfig, version string, restartHeadless bool) []session.RemoteUpdateResult {
	data, path, err := readLocalBinary()
	if err != nil {
		fmt.Printf("Error: %v\n", err)
		os.Exit(1)
	}
	want := strings.TrimPrefix(version, "v")
	fmt.Printf("Pushing %s (v%s, %s/%s, %.1f MiB)\n", path, want, runtime.GOOS, runtime.GOARCH, float64(len(data))/(1<<20))

	names := make([]string, 0, len(remotes))
	for name := range remotes {
		names = append(names, name)
	}
	sort.Strings(names)

	results := make([]session.RemoteUpdateResult, 0, len(names))
	for _, name := range names {
		rc := remotes[name]
		fmt.Printf("\n═══ Remote: %s (%s) ═══\n", name, rc.Host)

		runner := localBinaryPusherFor(name, rc)
		result := session.RemoteUpdateResult{Name: name, Host: rc.Host, To: want}
		if current, found := runner.CheckBinary(ctx); found {
			result.From = strings.TrimPrefix(current, "v")
		}

		goos, goarch, derr := runner.DetectPlatform(ctx)
		switch {
		case derr != nil:
			result.Outcome = session.RemoteUpdateOutcomeFailed
			result.Err = derr
		default:
			if guardErr := checkLocalBinaryPlatform(goos, goarch); guardErr != nil {
				// A mismatch is a failure, not a skip: the push the user
				// asked for did not happen, and the exit status has to say so.
				result.Outcome = session.RemoteUpdateOutcomeFailed
				result.Err = guardErr
				break
			}
			fmt.Printf("  Platform: %s/%s\n", goos, goarch)
			fmt.Println("  Deploying...")
			ierr := runner.InstallBinary(ctx, data, want)
			if reporter, ok := runner.(localInstallReporter); ok {
				result.Note = reporter.LastInstallReport()
			}
			if ierr != nil {
				result.Outcome = session.RemoteUpdateOutcomeFailed
				result.Err = fmt.Errorf("deploy failed: %w", ierr)
			} else {
				result.Outcome = session.RemoteUpdateOutcomeUpdated
				// A process keeps running the inode it started from, so the
				// remote serves the old binary until its headless processes
				// are restarted. Interactive sessions are left alone.
				if restartHeadless {
					restartRemoteHeadless(ctx, runner, &result)
				}
			}
		}

		fmt.Printf("  %s\n", formatRemoteUpdateResult(result))
		results = append(results, result)
	}
	return results
}

// restartRemoteHeadless restarts the remote's headless processes onto the
// binary just deployed and folds what happened into the result's note. A
// restart that fails does not fail the deploy: the binary is installed either
// way, and the report says the remote is still serving the old one.
func restartRemoteHeadless(ctx context.Context, runner localBinaryPusher, result *session.RemoteUpdateResult) {
	restarter, ok := runner.(headlessRestarter)
	if !ok {
		return
	}
	report, err := restarter.RestartHeadlessAgents(ctx)
	switch {
	case err != nil:
		result.Note = appendNote(result.Note, fmt.Sprintf("headless restart failed (%v); the remote keeps serving the previous binary until those processes restart", err))
	default:
		result.Note = appendNote(result.Note, report.Summary())
	}
}

// appendNote joins two report fragments without inventing punctuation when one
// of them is empty.
func appendNote(existing, added string) string {
	switch {
	case added == "":
		return existing
	case existing == "":
		return added
	default:
		return existing + "; " + added
	}
}
