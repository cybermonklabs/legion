//go:build linux

package procgroup

import "syscall"

// procAttr starts a child in a process group of its own (Prepare) with SIGKILL as its
// parent-death signal: where the parent ends by a SIGKILL, which runs none of its own code, the
// kernel kills the child's process with it, instead of leaving it running in its group until it
// ends by itself, its call no longer waited for by anyone. The signal follows the thread that
// started the child, not the process, so the caller keeps that thread from Start until the child
// has been waited for. It reaches the child's process alone, which gcloud's own script replaces
// with its Python (exec); a process a child forks and leaves behind is not reached.
func procAttr() *syscall.SysProcAttr {
	return &syscall.SysProcAttr{Setpgid: true, Pdeathsig: syscall.SIGKILL}
}
