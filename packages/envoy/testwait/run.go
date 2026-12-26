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

const deadlineBudgetVariable = "LEGION_DEADLINE_BUDGET"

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
	_, _ = fmt.Fprintf(os.Stderr, "testwait: the test binary still runs %s past the end of bazel/sh/deadline.sh's budget (%s). Where testwait.Run cut go test's alarm to fire by that end, the alarm normally panics the binary first, naming the running tests, so the stacks below show whether a test still runs, the alarm's handler is finishing, or the binary is outside the alarm: in a TestMain's setup before testwait.Run or its teardown after m.Run, or in m.Run's work outside the alarm, such as benchmarks or coverage writes. rules_go's wrapper process (GO_TEST_WRAP) arms this watchdog too and runs no alarm, so its line can come beside the binary's. Every goroutine's stack:\n\n%s\n",
		watchdogDelay, deadlineEndVariable, stacks)
}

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

// OuterBudget is all the time this run was given, with nothing taken off for what it has spent, so it
// is the same for every run of a target: bazel/sh/deadline.sh's budget, or Bazel's TEST_TIMEOUT where
// no deadline.sh bounds the run. It is false outside both, as in a plain go test.
func OuterBudget() (time.Duration, bool) {
	variable := "TEST_TIMEOUT"
	if _, bounded := OuterDeadline(); bounded {
		variable = deadlineBudgetVariable
	}
	value, set := os.LookupEnv(variable)
	if !set {
		return 0, false
	}
	seconds, err := strconv.ParseInt(value, 10, 32)
	if err != nil || seconds <= 0 {
		panic(fmt.Sprintf("testwait: %s=%q is not whole seconds above 0", variable, value))
	}
	return time.Duration(seconds) * time.Second, true
}

func ByOuterDeadline(deadline time.Time, bounded bool) (time.Time, bool) {
	if outer, set := OuterDeadline(); set && (!bounded || outer.Before(deadline)) {
		return outer, true
	}
	return deadline, bounded
}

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
