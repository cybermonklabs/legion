package checker

import (
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"testing"

	"github.com/sjawhar/envoy/testexec"
)

// A wait that fails leaves no process state, so Stop reads no CPU and Exit gives the wait's own
// error. With SIGCHLD ignored the kernel reaps the child itself and the wait finds none; the test
// runs in a process of its own so that no other test loses its children's exit status. It pins no
// errno, only that the error is the wait's: Linux gives ECHILD, and gVisor at times ESRCH.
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
	cmd.Env = testexec.SelfEnv(os.Environ(), "CHECKER_TEST_FAILED_WAIT=1")
	if output, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, output)
	}
}
