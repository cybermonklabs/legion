//go:build unix && !linux

package procgroup

import (
	"os/exec"
	"syscall"
)

// procAttr prepares cmd to start in a process group of its own (Prepare). These platforms have no
// parent-death signal, so cmd runs unsupervised and a child still running when its parent ends by
// a SIGKILL runs on until it ends by itself.
func procAttr(*exec.Cmd) *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}
