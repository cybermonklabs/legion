//go:build unix && !linux

package procgroup

import (
	"os/exec"
	"syscall"
)

// procAttr starts a child in a process group of its own (Prepare); supervised is always false
// here (supervise). These platforms have no parent-death signal, so a child still running when
// its parent ends by a SIGKILL runs on until it ends by itself.
func procAttr(bool) *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}

// supervise leaves cmd as it is, and reports false: a supervisor (supervisor_linux.go) needs the
// parent-death signal these platforms do not have.
func supervise(*exec.Cmd) bool { return false }
