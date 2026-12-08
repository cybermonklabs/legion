package testwait

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"

	shared "github.com/sjawhar/envoy/testwait"
)

// A deadline bound that ends while its test still runs is a completed wait from that end on: a
// spent wait of another test that gives up before that test ends names it in its collateral line.
// The child's "bound" test takes the bound Bounded clamps to the deadline less a spare, all but two
// seconds of the child's -timeout, and runs on past its end; once it has ended, the parallel "spent"
// test gives up a spent Remaining, and its line names the bound's wait. Before a bound was recorded
// at its end, it was recorded only in its test's cleanup, and the line said no completed give-up
// was recorded yet.
func TestASpentWaitNamesADeadlineBoundThatEndedWhileItsTestRuns(t *testing.T) {
	timeout := childTimeout(t)
	child := exec.Command(os.Args[0], "-test.run=^TestABoundEndsChild$", "-test.timeout="+timeout.String(), "-test.v")
	child.Env = append(os.Environ(), childEnv+"=1", spareEnv+"="+(timeout-2*time.Second).String())
	var stdout, stderr bytes.Buffer
	child.Stdout, child.Stderr = &stdout, &stderr
	err := child.Run()
	t.Logf("the child's output (%v):\n%s\nits stderr:\n%s", err, &stdout, &stderr)
	requireNoRace(t, stdout.String(), stderr.String())
	if strings.Contains(stdout.String()+stderr.String(), "panic: test timed out") {
		t.Fatal("the child ran into the binary's deadline")
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 1 {
		t.Fatalf("the child = %v, want exit status 1 from its spent wait", err)
	}
	if !strings.Contains(stdout.String(), "forcing fired: the bound Bounded gave has ended while its test runs") {
		t.Fatal("the child logged no line that its forcing fired")
	}
	lines := strings.Split(stdout.String(), "\n")
	at := slices.IndexFunc(lines, func(line string) bool {
		return strings.Contains(line, "testwait: TestABoundEndsChild/spent: this give-up is collateral: ")
	})
	if at < 0 {
		t.Fatal("the spent wait printed no collateral line")
	}
	// The bound ends two seconds after the child began, less the moments before its test took it.
	named := "the longest completed testwait give-up recorded so far waited "
	bound := ": TestABoundEndsChild/bound, waiting for a wait of its own until the end of the bound of "
	site := " testwait.Bounded gave at bound_end_test.go:"
	if line := lines[at]; !strings.Contains(line, named) || !strings.Contains(line, bound) || !strings.Contains(line, site) {
		t.Errorf("the spent wait's collateral line does not name the bound that ended while its test ran: %s", strings.TrimSpace(line))
	}
	if !strings.Contains(stdout.String(), "--- PASS: TestABoundEndsChild/bound (") {
		t.Error("the bound's test did not pass: it runs on past its bound's end and fails nothing")
	}
}

// TestABoundEndsChild is the child of TestASpentWaitNamesADeadlineBoundThatEndedWhileItsTestRuns.
// Its parallel "bound" test takes the bound Bounded gives with the spare its parent names, which
// ends two seconds after the child began, hands its t to "spent", and runs on until that test has
// given up. "spent" waits for that bound's timer to run, then asks Remaining for the same spare,
// which is spent. It runs only when the parent re-executes this binary.
func TestABoundEndsChild(t *testing.T) {
	if os.Getenv(childEnv) == "" {
		t.Skip(childEnv + " is not set: this test is the child of TestASpentWaitNamesADeadlineBoundThatEndedWhileItsTestRuns")
	}
	spare, err := time.ParseDuration(os.Getenv(spareEnv))
	if err != nil {
		t.Fatalf("the child reads the spare its parent names in %s: %v", spareEnv, err)
	}
	taken, gaveUp := make(chan *testing.T), make(chan struct{})
	t.Run("bound", func(t *testing.T) {
		t.Parallel()
		Bounded(t, 1<<60, spare)
		taken <- t
		<-gaveUp
	})
	t.Run("spent", func(t *testing.T) {
		t.Parallel()
		t.Cleanup(func() { close(gaveUp) })
		bound := <-taken
		Until(t, "the bound's own timer to run", func() (bool, bool) {
			ran := shared.BoundTimersRan(bound)
			return ran, ran
		})
		t.Log("forcing fired: the bound Bounded gave has ended while its test runs")
		Remaining(t, spare)
	})
}
