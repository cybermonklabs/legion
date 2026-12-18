//go:build unix && !linux

package process

import (
	"errors"
	"fmt"
	"os/exec"
	"syscall"
	"time"
)

func isolate(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// Without Linux's /proc session enumeration, cancellation reaches only the command's isolated
// process group. A descendant in another process group is not reached.
// Group probes cannot distinguish zombies from live members, so the bound may report a group
// whose processes have exited but have not been reaped by their parents.
func stopSession(sid int) error {
	deadline := time.Now().Add(CleanupWait)
	for {
		err := syscall.Kill(-sid, syscall.SIGKILL)
		if errors.Is(err, syscall.ESRCH) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("kill process group %d: %w", sid, err)
		}
		if !time.Now().Before(deadline) {
			return fmt.Errorf("process group %d still exists after %v", sid, CleanupWait)
		}
		time.Sleep(min(pollInterval, time.Until(deadline)))
	}
}
