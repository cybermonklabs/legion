//go:build !linux

package runnerserver

import (
	"errors"
	"os/exec"
)

// becomeSubreaper has nothing to do here: the runner runs on Linux alone, and elsewhere endRun
// ends a run unavailable: runner_setup.
func becomeSubreaper() error { return nil }

var children = childGuard{}

type childGuard struct{}

func (childGuard) run(cmd *exec.Cmd) error { return cmd.Run() }

// endRun needs /proc to find a run's processes, which only Linux has.
func endRun(string, string, map[string]string, string, int) error {
	return errors.New("the runner ends a run's processes through /proc, which only Linux has")
}
