package checker

import (
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"testing"
)

func TestServerStopReadsNoCPUAfterAFailedWait(t *testing.T) {
	if os.Getenv("CHECKER_TEST_FAILED_WAIT") == "1" {
		signal.Ignore(syscall.SIGCHLD)
		s, err := Start(Command{Args: []string{"true"}})
		if err != nil {
			t.Fatal(err)
		}
		cpu := s.Stop()
		var wait *os.SyscallError
		if cpu != nil || !errors.As(s.err, &wait) || !strings.HasPrefix(wait.Syscall, "wait") || s.Exit() != s.err.Error() {
			t.Fatalf("failed wait: cpu %v, wait error %v, exit %q", cpu, s.err, s.Exit())
		}
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run=^TestServerStopReadsNoCPUAfterAFailedWait$", "-test.count=1")
	cmd.Env = append(os.Environ(), "CHECKER_TEST_FAILED_WAIT=1")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
}
