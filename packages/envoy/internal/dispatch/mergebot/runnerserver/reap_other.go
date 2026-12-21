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
func endRun(string, string, []server, int) error {
	return errors.New("the runner ends a run's processes through /proc, which only Linux has")
}

// server, processOf, serverOf, endServer and pidIn read /proc as well: elsewhere the runner
// records no server, and each run's end above refuses the run.
type server struct{ pid int }

func (server) alive() bool { return false }

func processOf(int) server { return server{} }

func serverOf(string, string, string) (server, bool) { return server{}, false }

func endServer(int, string, int) error { return nil }

func pidIn(string) (int, bool) { return 0, false }
