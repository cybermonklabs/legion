//go:build unix && !linux

package procgroup

import "syscall"

// procAttr starts a child in a process group of its own (Prepare). These platforms have no
// parent-death signal, so a child still running when its parent ends by a SIGKILL runs on until it
// ends by itself.
func procAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true}
}
