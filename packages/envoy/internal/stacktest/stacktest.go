// Package stacktest runs a test body under a goroutine stack smaller than Go's one-gigabyte
// default, so a recursion whose depth a caller controls is proved bounded rather than merely
// bounded by the largest input the test could afford to build.
//
// A stack overflow is a fatal error: no recover sees it, and it ends the process. So the bounded
// run happens in a child process - the test binary again, running that one test with the cap in
// its environment - and the parent reports the child's death as the test's own failure.
//
// It is an ordinary package rather than a _test.go file because Go cannot share test-only code
// across packages, and both pmdoc and docs bound a recursion this way.
package stacktest

import (
	"errors"
	"os"
	"os/exec"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// maxStackEnv carries the cap, in bytes, to the child process the parent runs, which caps its
// stacks at that value: a child run by hand with it set runs the body under the cap it names.
const maxStackEnv = "ENVOY_TEST_MAX_STACK_BYTES"

// raceOptionsEnv is the race runtime's options, a space-separated list of name=value that it
// reads in order, so an option named twice takes the later value. A binary built without -race
// ignores it.
const raceOptionsEnv = "GORACE"

// childWaitDelay is how long Under's wait for a child, once the child has exited or been killed,
// gives a process the child started, which still holds the child's output, before it closes that
// output itself and returns what was read (exec.Cmd.WaitDelay). It decides no verdict: after a
// child that exited on its own and wrote its PASS line, Under takes the exec.ErrWaitDelay it can
// cause as that pass (dispatch://INFRA-3149/comment/df2452c5-2ef9-4092-a953-25981d077abb).
const childWaitDelay = 10 * time.Second

// Under runs body with every goroutine's stack capped at maxStackBytes.
//
// In the parent it starts the test binary again for this one test, with the cap and env added to
// the environment it inherits, and mirrors the child's result: a skipped child skips the parent, a
// passing child passes, and any failure shows the child's whole output - a stack overflow's fatal
// error among it. In the child, where the cap is set, it runs body under that cap.
//
// The child runs on t's Context (testwait.Context), under a -test.timeout of what is left to the
// moment t's waits give up (testwait.GiveUpAt), and none under -timeout 0: the child's own waits
// give up by name with the margin to report in before that moment, and a child still running at
// it is killed, and Under fails t naming it, with what it wrote.
//
// The child's GORACE is the parent's with atexit_sleep_ms=0 after it (childRaceOptions). A
// process built with -race otherwise sleeps atexit_sleep_ms, 1000 by default, as it exits, so a
// goroutine still running then can race with the exit: a second more for every child, after its
// test has written its verdict. A race found while the test ran still fails that verdict, and the
// exit status with it. Go's own tests of race-built child processes set the same option
// (runtime/race/output_test.go). A child built without -race ignores GORACE.
func Under(t *testing.T, maxStackBytes int, body func(t *testing.T), env ...string) {
	t.Helper()
	if value := os.Getenv(maxStackEnv); value != "" {
		capped, err := strconv.Atoi(value)
		if err != nil {
			t.Fatalf("%s=%q is not a byte count: %v", maxStackEnv, value, err)
		}
		debug.SetMaxStack(capped)
		body(t)
		return
	}
	ctx := testwait.Context(t)
	var guard time.Duration
	if end, bounded := testwait.GiveUpAt(t); bounded {
		guard = time.Until(end)
	}
	child := exec.CommandContext(ctx, os.Args[0], "-test.run", runPattern(t.Name()), "-test.v", "-test.count=1", "-test.timeout="+guard.String())
	child.Env = append(append(os.Environ(), env...), maxStackEnv+"="+strconv.Itoa(maxStackBytes), childRaceOptions())
	child.WaitDelay = childWaitDelay
	output, err := child.CombinedOutput()
	if ctx.Err() != nil {
		t.Fatalf("under a %d-byte stack cap, the child running %s under -timeout %s was still running where this test's waits give up, so it was killed (%v):\n%s",
			maxStackBytes, t.Name(), guard, err, output)
	}
	if err == nil && hasVerdict(string(output), "SKIP", t.Name()) {
		t.Skipf("under a %d-byte stack cap, %s skipped:\n%s", maxStackBytes, t.Name(), output)
	}
	ran := hasVerdict(string(output), "PASS", t.Name())
	if errors.Is(err, exec.ErrWaitDelay) && ran {
		// The child exited on its own (the context had not ended), with status 0 and its PASS
		// line written: only a process it started still held its output past childWaitDelay.
		err = nil
	}
	if err != nil || !ran {
		t.Fatalf("under a %d-byte stack cap, %s: %v\n%s", maxStackBytes, t.Name(), err, output)
	}
}

// childRaceOptions is the GORACE entry of a child's environment: every option of the parent's
// GORACE, then atexit_sleep_ms=0, which the race runtime reads last and so takes over a value the
// parent's options name. exec.Cmd takes the last entry of a name in Env, so it stands over the
// GORACE the child would inherit.
func childRaceOptions() string {
	return raceOptionsEnv + "=" + strings.TrimSpace(os.Getenv(raceOptionsEnv)+" atexit_sleep_ms=0")
}

// hasVerdict reports whether output holds go test's verdict line for the test name. go test ends
// that line with the test's duration, so a subtest's line, which carries name as a prefix, is not
// the test's own.
func hasVerdict(output, verdict, name string) bool {
	return strings.Contains(output, "--- "+verdict+": "+name+" (")
}

// runPattern is the -test.run value naming exactly name: go test splits the pattern on "/" and
// matches each part against one name of the test's path, so each part is anchored on its own.
func runPattern(name string) string {
	parts := strings.Split(name, "/")
	for index, part := range parts {
		parts[index] = "^" + regexp.QuoteMeta(part) + "$"
	}
	return strings.Join(parts, "/")
}
