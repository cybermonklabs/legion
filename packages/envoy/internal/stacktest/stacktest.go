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
	"slices"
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

// childAlarmLead is how long before t's waits give up (testwait.GiveUpAt) Under's child reaches
// its own -test.timeout. A child that hangs outside any testwait wait, as a deadlock in its body
// does, then runs into go test's alarm, which prints every goroutine's stack, and has the rest of
// the lead to print them and exit before the parent's context ends and testwait.RunChild kills it
// with only what it wrote so far. It decides no verdict of a correct run: it is go test's own hang
// guard, and fires only on a child still running that long before the parent's give-up, by which
// time a correct child's own waits, which give up testwait's margin before the child's deadline,
// have given up by name.
const childAlarmLead = 10 * time.Second

// Under runs body with every goroutine's stack capped at maxStackBytes.
//
// In the parent it runs the test binary again for this one test (testwait.RunChild), with the cap
// and env added to the environment it inherits, and mirrors the child's result: a skipped child
// skips the parent, a passing child passes, and every other outcome fails the parent with what the
// child wrote to stdout and to stderr, where a stack overflow's fatal error goes. In the child,
// where the cap is set, it runs body under that cap.
//
// The child's -test.timeout ends childAlarmLead before t's waits give up (childGuard), so a child
// stuck outside any wait reports its goroutines' stacks before RunChild kills it. Under -timeout 0
// the child, like t, has no alarm, and RunChild no moment to kill it at.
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
	stdout, stderr, err := testwait.RunChild(t, os.Args[0], childGuard(t), runPattern(t.Name()),
		slices.Concat(env, []string{maxStackEnv + "=" + strconv.Itoa(maxStackBytes), childRaceOptions()})...)
	if err == nil && hasVerdict(stdout, "SKIP", t.Name()) {
		t.Skipf("under a %d-byte stack cap, %s skipped:\n%s", maxStackBytes, t.Name(), stdout)
	}
	ran := hasVerdict(stdout, "PASS", t.Name())
	if errors.Is(err, exec.ErrWaitDelay) && ran {
		// RunChild returned, so its context had not ended: the child exited on its own, with
		// status 0 and its PASS line written, and only a process it started still held its output
		// past RunChild's wait delay.
		err = nil
	}
	if err != nil || !ran {
		t.Fatalf("under a %d-byte stack cap, %s: %v\n%s\nstderr:\n%s", maxStackBytes, t.Name(), err, stdout, stderr)
	}
}

// childGuard is the -test.timeout Under gives its child: what is left to t's give-up
// (testwait.GiveUpAt) less childAlarmLead, and 0, no alarm, when t has no give-up (-timeout 0). It
// is at least a second, since -test.timeout takes zero or less as no alarm at all: a parent this
// close to its give-up still gives its child one.
func childGuard(t testing.TB) time.Duration {
	end, bounded := testwait.GiveUpAt(t)
	if !bounded {
		return 0
	}
	return max(time.Until(end)-childAlarmLead, time.Second)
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
