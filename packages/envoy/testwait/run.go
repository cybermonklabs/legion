package testwait

import (
	"flag"
	"fmt"
	"os"
	"strconv"
	"testing"
	"time"
)

// AlarmLead is how long before bazel/sh/deadline.sh sends a test target TERM that go test's alarm
// rings in a test binary whose TestMain runs its tests through Run. In that time the alarm prints
// every goroutine's stack and the binary ends through rules_go's wrapper. The TERM gives no stacks:
// rules_itest's service runner kills the test binary on it (its command's context ends), and
// deadline.sh sends KILL 30 s later. The bounds come in this order: a wait of an internal testwait
// package gives up its margin, 30 s, before go test's alarm, and the alarm rings AlarmLead before
// the TERM.
const AlarmLead = 5 * time.Second

// deadlineEndVariable is the variable bazel/sh/deadline.sh exports: the end of the target's hard
// deadline, the moment it sends TERM, in whole epoch seconds.
const deadlineEndVariable = "LEGION_DEADLINE_END"

// OuterDeadline is the moment go test's alarm must ring by when bazel/sh/deadline.sh runs the test
// binary: the end of the target's deadline (LEGION_DEADLINE_END) less AlarmLead. It is false where
// the variable is unset, as in a go test run outside Bazel. A value that is not whole epoch seconds
// panics, since deadline.sh writes no other.
func OuterDeadline() (time.Time, bool) {
	value, set := os.LookupEnv(deadlineEndVariable)
	if !set {
		return time.Time{}, false
	}
	seconds, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		panic(fmt.Sprintf("testwait: %s=%q is not whole epoch seconds: %v", deadlineEndVariable, value, err))
	}
	return time.Unix(seconds, 0).Add(-AlarmLead), true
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
// internal/testwait call this one), or a helper that calls Run, and the code-rule analyzer
// testmainrun refuses any other call of m.Run.
//
// Go starts its alarm inside m.Run, at the -test.timeout span from then, and rules_go sets that
// span from TEST_TIMEOUT, which deadline.sh sets to the whole deadline. So a TestMain that spends
// part of the deadline before m.Run (a database template, a server, a build) delays the alarm by
// that long, past deadline.sh's TERM, and a test that then hangs gets no stacks. Run first parses
// the command line, if nothing has, as m.Run would, so a -test.timeout given there counts. It then
// shortens -test.timeout to what is left until OuterDeadline, where that is shorter or the flag is
// 0. A deadline already past leaves a millisecond, so the alarm rings at once rather than never.
func Run(m *testing.M) int {
	if !flag.Parsed() {
		flag.Parse()
	}
	if end, bounded := OuterDeadline(); bounded {
		current := flag.Lookup("test.timeout").Value.(flag.Getter).Get().(time.Duration)
		if span, shorter := alarmSpan(current, time.Until(end)); shorter {
			if err := flag.Set("test.timeout", span.String()); err != nil {
				panic(fmt.Sprintf("testwait: set -test.timeout to %s: %v", span, err))
			}
		}
	}
	return m.Run()
}

// alarmSpan is the -test.timeout that has go test's alarm ring by a deadline left from now, given
// the flag's current span, and whether it differs from current: left, truncated to the millisecond
// and at least a millisecond, where current is 0 (no alarm) or longer than left.
func alarmSpan(current, left time.Duration) (time.Duration, bool) {
	span := max(left.Truncate(time.Millisecond), time.Millisecond)
	if current > 0 && current <= span {
		return current, false
	}
	return span, true
}
