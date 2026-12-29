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
