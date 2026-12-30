//go:build !unix

package procgroup

import (
	"os"
	"os/exec"
)

func Prepare(*exec.Cmd) {}

func Kill(pid int) {
	if process, err := os.FindProcess(pid); err == nil {
		_ = process.Kill()
	}
}

func Leads(*exec.Cmd) bool { return false }

func KillLeft(int) {}

// ExitCode returns the finished child's status.
func ExitCode(state *os.ProcessState) int { return state.ExitCode() }
