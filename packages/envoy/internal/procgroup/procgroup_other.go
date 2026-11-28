//go:build !unix

package procgroup

import (
	"os"
	"os/exec"
)

// Prepare does nothing on a platform that is not Unix: the end of cmd's context kills its process
// alone, exec.CommandContext's own default.
func Prepare(*exec.Cmd) {}

// Kill kills the child's process, pid, which its caller has not yet waited for.
func Kill(pid int) {
	if process, err := os.FindProcess(pid); err == nil {
		_ = process.Kill()
	}
}

// KillLeft does nothing: there is no group, and once the child has been waited for its pid may
// name another process.
func KillLeft(int) {}
