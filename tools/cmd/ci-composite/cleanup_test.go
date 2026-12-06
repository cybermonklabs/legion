package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
)

func TestJobCleanupBoundary(t *testing.T) {
	steps, err := filepath.Abs("../../../.github/ci/jobs/steps.sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name, finish string
		status       int
		stale        bool
	}{
		{"success", "true", 0, false},
		{"failure", "step -- bash -c 'exit 23'", 1, false},
		{"stale-pid", "exit 23", 23, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			stranger := exec.Command("sleep", "60")
			if err := stranger.Start(); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = stranger.Process.Kill(); _ = stranger.Wait() })
			script := `set -euo pipefail
source "$STEPS"
job_start fixture
mkdir -p "$RUNNER_TEMP/ci-tools-proof"
# These are the two recorded PIDs, not a process-name or command-line sweep.
bash -c 'exec -a "$1" sleep 60' server "$RUNNER_TEMP/ci-tools-proof/origin" &
origin=$!
echo "$origin" > "$RUNNER_TEMP/ci-tools-proof/origin.pid"
`
			if test.stale {
				script += "echo \"$STRANGER\" > \"$RUNNER_TEMP/ci-tools-proof/fault.pid\"\n"
			} else {
				script += `bash -c 'exec -a "$1" sleep 60' server "$RUNNER_TEMP/ci-tools-proof/fault" &
fault=$!
echo "$fault" > "$RUNNER_TEMP/ci-tools-proof/fault.pid"
`
			}
			// Wait for exec so the command line is the server's, not the startup
			// shell's. This is a fact-based barrier, not a startup sleep.
			script += `until _job_owns_server "$origin"; do sleep 0.01; done
printf '%s\n' "$origin" > "$TEST_TMPDIR/owned"
if [ -n "${fault:-}" ]; then
  until _job_owns_server "$fault"; do sleep 0.01; done
  printf '%s\n' "$fault" >> "$TEST_TMPDIR/owned"
fi
`
			script += test.finish + "\n"
			cmd := exec.Command("bash", "--noprofile", "--norc", "-c", script)
			cmd.Env = append(os.Environ(), "STEPS="+steps, "TEST_TMPDIR="+root, fmt.Sprintf("STRANGER=%d", stranger.Process.Pid))
			body, err := cmd.CombinedOutput()
			status := 0
			if err != nil {
				if exited, ok := err.(*exec.ExitError); ok {
					status = exited.ExitCode()
				} else {
					t.Fatal(err)
				}
			}
			if status != test.status {
				t.Fatalf("exit %d, want %d:\n%s", status, test.status, body)
			}
			if err := stranger.Process.Signal(syscall.Signal(0)); err != nil {
				t.Fatalf("cleanup signalled another role's process: %v", err)
			}
			owned, err := os.ReadFile(filepath.Join(root, "owned"))
			if err != nil {
				t.Fatal(err)
			}
			for _, raw := range strings.Fields(string(owned)) {
				pid, err := strconv.Atoi(raw)
				if err != nil {
					t.Fatal(err)
				}
				if err := syscall.Kill(pid, 0); err != syscall.ESRCH {
					t.Fatalf("owned server %d still exists after cleanup: %v", pid, err)
				}
			}
			t.Logf("job exit %d; recorded servers gone; unrelated PID %d still running", status, stranger.Process.Pid)
		})
	}
}
