package testwait

import (
	"flag"
	"fmt"
	"os"
	"runtime"
	"strconv"
	"testing"
	"time"
)

const deadlineEndVariable = "LEGION_DEADLINE_END"

const watchdogDelay = 2 * time.Second

func init() {
	if !testing.Testing() {
		return
	}
	if end, bounded := OuterDeadline(); bounded {
		time.AfterFunc(time.Until(end)+watchdogDelay, printStacksPastTheBudget)
	}
}

func printStacksPastTheBudget() {
	stacks := make([]byte, 1<<20)
	for {
		n := runtime.Stack(stacks, true)
		if n < len(stacks) {
			stacks = stacks[:n]
			break
		}
		stacks = make([]byte, 2*len(stacks))
	}
	_, _ = fmt.Fprintf(os.Stderr, "testwait: the test binary still runs %s past the end of bazel/sh/deadline.sh's budget (%s), outside go test's alarm, which covers m.Run alone: a TestMain's setup or teardown has not ended. Every goroutine's stack:\n\n%s\n",
		watchdogDelay, deadlineEndVariable, stacks)
}

// OuterDeadline is the moment go test's alarm must ring by when bazel/sh/deadline.sh runs the test
// binary: the end of the work's budget, LEGION_DEADLINE_END. It is false where the variable is
// unset, as in a go test run outside Bazel. A value that is not whole epoch seconds panics, since
// deadline.sh writes no other.
func OuterDeadline() (time.Time, bool) {
	value, set := os.LookupEnv(deadlineEndVariable)
	if !set {
		return time.Time{}, false
	}
	seconds, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		panic(fmt.Sprintf("testwait: %s=%q is not whole epoch seconds: %v", deadlineEndVariable, value, err))
	}
	return time.Unix(seconds, 0), true
}

// ByOuterDeadline is deadline, or OuterDeadline where that is sooner or bounded is false (no
// -test.timeout): no later than the alarm of a test binary whose TestMain runs its tests through
// Run, for a TestMain that reads the -test.timeout flag's deadline before Run shortens it.
func ByOuterDeadline(deadline time.Time, bounded bool) (time.Time, bool) {
	if outer, set := OuterDeadline(); set && (!bounded || outer.Before(deadline)) {
		return outer, true
	}
	return deadline, bounded
}

// Run runs m's tests, m.Run, with go test's alarm due by OuterDeadline, and returns m.Run's code.
// Every TestMain runs its tests through Run, its own module's Run (Envoy's and the daemon's
// internal/testwait call this one), or a helper that calls Run, and the check of
// run_callers_test.go refuses any other use of m.Run in the repository's Go modules.
//
// Go starts its alarm inside m.Run, at the -test.timeout span from then, and rules_go sets that
// span from TEST_TIMEOUT, which deadline.sh sets to the whole budget. So a TestMain that spends part
// of the budget before m.Run (a database template, a server, a build) delays the alarm by that
// long, past the budget's end and past deadline.sh's TERM once it spends more than the lead, and a
// test that then hangs gets no stacks. Run first parses the command line, if nothing has, as m.Run
// would, so a -test.timeout given there counts. It then shortens -test.timeout to what is left
// until OuterDeadline, where that is shorter or the flag is 0. A deadline already past leaves a
// millisecond, so the alarm rings at once rather than never. Last it records when the alarm m.Run
// arms will ring (AlarmDeadline).
func Run(m *testing.M) int {
	if !flag.Parsed() {
		flag.Parse()
	}
	current := flag.Lookup("test.timeout").Value.(flag.Getter).Get().(time.Duration)
	if end, bounded := OuterDeadline(); bounded {
		if span, shorter := alarmSpan(current, time.Until(end)); shorter {
			if err := flag.Set("test.timeout", span.String()); err != nil {
				panic(fmt.Sprintf("testwait: set -test.timeout to %s: %v", span, err))
			}
			current = span
		}
	}
	if current > 0 {
		alarm = time.Now().Add(current)
	}
	return m.Run()
}

var alarm time.Time

// AlarmDeadline is when go test's alarm rings in a binary whose TestMain ran its tests through
// Run, and false where none did or -test.timeout is 0. The -test.timeout flag alone does not say
// it once Run has shortened the flag: m.Run counts the span from its own start, after the
// TestMain's setup, not from the process's. An internal testwait package's deadline of the binary
// reads it here first.
func AlarmDeadline() (time.Time, bool) {
	return alarm, !alarm.IsZero()
}

func alarmSpan(current, left time.Duration) (time.Duration, bool) {
	span := max(left.Truncate(time.Millisecond), time.Millisecond)
	if current > 0 && current <= span {
		return current, false
	}
	return span, true
}
