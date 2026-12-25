//go:build unix

package procgroup

import (
	"errors"
	"os"
	"os/exec"
	"syscall"
)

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

func Leads(cmd *exec.Cmd) bool {
	attr := cmd.SysProcAttr
	return attr != nil && (attr.Setsid || attr.Setpgid && attr.Pgid == 0)
}

func KillLeft(pid int) {
	Kill(pid)
}

var signalGroup = func(pgid int, sig syscall.Signal) error {
	return syscall.Kill(-pgid, sig)
}
