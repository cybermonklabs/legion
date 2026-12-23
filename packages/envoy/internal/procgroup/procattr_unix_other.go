//go:build unix && !linux

package procgroup

import (
	"os/exec"
	"syscall"
)

func procAttr(*exec.Cmd) *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}
