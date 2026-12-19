//go:build unix

package procgroup

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

// Prepare starts cmd in a process group of its own (procAttr), and makes the end of its context
// kill that whole group, not cmd's process alone. A group that is gone already answers
// os.ErrProcessDone, as exec.Cmd's own kill does for a process that is done, so a child that ended
// by itself keeps its own exit status. cmd comes from exec.CommandContext, since exec refuses a
// Cancel on any other. Call it before Start, and do not overwrite cmd.SysProcAttr, Path or Args
// afterward: without Setpgid the kill finds no group and nothing is killed at the deadline.
// In a group of its own the child does not get a signal sent to its parent's group, such as a
// terminal's interrupt, so a parent that ends by such a signal kills the group itself (Kill). An
// end the parent cannot handle, a SIGKILL, ends the group too where the platform can: on Linux the
// child starts under a supervisor, this program's own binary again, which kills the group when the
// parent is gone (supervise, procAttr), since nothing of the parent is left to kill it then.
// For that supervisor, Prepare replaces cmd.Path and prefixes cmd.Args; read the original
// arguments before calling it. cmd.Env is read at Start and can still be changed after Prepare.
func Prepare(cmd *exec.Cmd) {
	cmd.SysProcAttr = procAttr(cmd)
	cmd.Cancel = func() error {
		err := signalGroup(cmd.Process.Pid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return os.ErrProcessDone
		}
		return err
	}
}

func Kill(pid int) {
	_ = signalGroup(pid, syscall.SIGKILL)
}

// SysProcAttr is the attribute of a child that Prepare starts unsupervised (procAttr), for a caller
// that starts it with exec.Command and signals the child's process itself, such as the load test's
// process supervisor: a process group of its own, and SIGKILL as its parent-death signal where the
// platform has one (Linux), with the same thread rule as Prepare's. The child is its own process,
// with no supervisor, so a signal sent to its pid reaches it; procAttr supervises no command that
// names no path (supervise).
func SysProcAttr() *syscall.SysProcAttr {
	return procAttr(new(exec.Cmd))
}

// Leads reports whether cmd starts as the leader of a process group of its own, as Setpgid with no
// Pgid, or Setsid, starts it: then the group's id is its pid, and Kill reaches what it started that
// is still in its group, also once its parent has died and left it to another.
func Leads(cmd *exec.Cmd) bool {
	attr := cmd.SysProcAttr
	return attr != nil && (attr.Setsid || attr.Setpgid && attr.Pgid == 0)
}

// KillLeft kills what is left of the child's group once the child, pid, has been waited for: a
// child that exits by itself can leave one of its own holding its output, which a wait delay stops
// the wait for and does not kill. The group is the child's own, so nothing else is in it, and while
// a process is left in it its id names no other group.
func KillLeft(pid int) {
	Kill(pid)
}

// signalGroup sends sig to the process group pgid. A test replaces it to see an answer the kernel
// gives only in a race (ESRCH, the group gone already) without sending any signal.
var signalGroup = func(pgid int, sig syscall.Signal) error {
	return syscall.Kill(-pgid, sig)
}
