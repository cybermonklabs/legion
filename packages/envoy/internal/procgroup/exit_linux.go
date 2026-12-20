//go:build linux

package procgroup

import (
	"errors"
	"os/exec"
	"syscall"

	"golang.org/x/sys/unix"
)

// EndWithParent gives cmd's process SIGKILL as its parent-death signal, unless cmd names a signal of
// its own, so that it ends with its parent however the parent ends: a child in a process group of
// its own gets no terminal interrupt, and a parent that a signal or a panic ends runs no cleanup.
// The kernel sends the signal when the thread that started the process ends, not the process, so
// the caller keeps that thread (runtime.LockOSThread) from Start until the process has been reaped.
// Call it before Start.
func EndWithParent(cmd *exec.Cmd) {
	if cmd.SysProcAttr == nil {
		cmd.SysProcAttr = &syscall.SysProcAttr{}
	}
	if cmd.SysProcAttr.Pdeathsig == 0 {
		cmd.SysProcAttr.Pdeathsig = syscall.SIGKILL
	}
}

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
