//go:build !linux

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"time"
)

var errUnsupportedPlatform = errors.New("ci-retire requires Linux procfs and child-subreaper support")

type processIdentity struct {
	PID   int
	Start string
	SID   int
}

type process struct {
	processIdentity
	Parent int
	Group  int
	State  string
}

func (p process) exited() bool { return false }

func openState(string, bool) (*os.File, error) { return nil, errUnsupportedPlatform }

func recordIdentity(string) (identity, error) { return identity{}, errUnsupportedPlatform }

func exitStatus(err error) int {
	if err == nil {
		return 0
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitCode()
	}
	fmt.Fprintln(os.Stderr, "ci-retire:", err)
	return 1
}

func becomeSubreaper() error { return errUnsupportedPlatform }

func readProcess(int) (process, error) { return process{}, errUnsupportedPlatform }

func runOwned(*exec.Cmd, time.Duration, bool) (int, error) { return 1, errUnsupportedPlatform }

func runOwnedResult(*exec.Cmd, time.Duration, bool, *lifetimeResult) (int, error) {
	return 1, errUnsupportedPlatform
}

func waitServerGone(processIdentity, time.Time) error { return errUnsupportedPlatform }

func reapServerOnce(processIdentity) (bool, error) { return false, errUnsupportedPlatform }

func runNested(*exec.Cmd, time.Duration) (int, error) { return 1, errUnsupportedPlatform }

func beginCancellation(result *lifetimeResult) func() int { return result.load }

func cancellationStatus() int { return 0 }

func (s *lifetime) discoverAdoptedServer() error { return errUnsupportedPlatform }
