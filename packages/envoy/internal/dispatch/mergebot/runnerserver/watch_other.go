//go:build !linux

package runnerserver

import (
	"errors"
	"io"
)

// watchBuildEvents needs inotify: the runner runs on Linux alone, and elsewhere a run that would
// watch its build events ends unavailable: runner_setup.
func watchBuildEvents(string) (io.Closer, <-chan struct{}, error) {
	return nil, nil, errors.New("the runner follows build events with inotify, which only Linux has")
}
