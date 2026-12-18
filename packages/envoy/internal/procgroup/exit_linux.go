//go:build linux

package procgroup

import (
	"errors"

	"golang.org/x/sys/unix"
)

// HoldExit blocks until the child pid has exited and leaves it unreaped, a zombie whose pid, and so
// the id of the group it leads, names no other process or group until its parent's wait reaps it
// (exec.Cmd.Wait, afterward). It reports whether it held the child so; a failed wait holds nothing.
func HoldExit(pid int) bool {
	var info unix.Siginfo
	for {
		err := unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOWAIT, nil)
		if !errors.Is(err, unix.EINTR) {
			return err == nil
		}
	}
}
