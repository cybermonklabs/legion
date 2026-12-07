//go:build linux

package procgroup

import "syscall"

// procAttr starts a child in a process group of its own (Prepare) with a parent-death signal:
// where the parent ends by a SIGKILL, which runs none of its own code, the kernel signals the
// child's process, instead of leaving it running in its group until it ends by itself, its call
// no longer waited for by anyone. A supervised child's process is its supervisor (supervise),
// which takes SIGTERM and kills the whole group; a child that runs unsupervised takes SIGKILL, as a
// child may handle SIGTERM and live on, and that reaches its own process alone. The signal follows
// the thread that started the process, not the parent, so the caller keeps that thread from Start
// until the child has been waited for.
func procAttr(supervised bool) *syscall.SysProcAttr {
	if supervised {
		return &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGTERM}
	}
	return &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
}
