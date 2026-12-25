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

const stacksAtVariable = "LEGION_STACKS_AT"

const watchdogDelay = 2 * time.Second

func init() {
	if !testing.Testing() {
		return
	}
	if end, bounded := watchdogEnd(); bounded {
		time.AfterFunc(time.Until(end)+watchdogDelay, printStacksPastTheBudget)
	}
}

func watchdogEnd() (time.Time, bool) {
	if end, set := epochSeconds(stacksAtVariable); set {
		return end, true
	}
	return OuterDeadline()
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
	if _, set := os.LookupEnv(stacksAtVariable); set {
		_, _ = fmt.Fprintf(os.Stderr, "testwait: the test binary still runs %s past the end of bazel/sh/deadline.sh's budget (%s). Every goroutine's stack:\n\n%s\n",
			watchdogDelay, stacksAtVariable, stacks)
		return
	}
	_, _ = fmt.Fprintf(os.Stderr, "testwait: the test binary still runs %s past the end of bazel/sh/deadline.sh's budget (%s), outside go test's alarm, which covers m.Run alone: a TestMain's setup or teardown has not ended. Every goroutine's stack:\n\n%s\n",
		watchdogDelay, deadlineEndVariable, stacks)
}

func OuterDeadline() (time.Time, bool) {
	return epochSeconds(deadlineEndVariable)
}

func epochSeconds(variable string) (time.Time, bool) {
	value, set := os.LookupEnv(variable)
	if !set {
		return time.Time{}, false
	}
	seconds, err := strconv.ParseInt(value, 10, 64)
	if err != nil {
		panic(fmt.Sprintf("testwait: %s=%q is not whole epoch seconds: %v", variable, value, err))
	}
	return time.Unix(seconds, 0), true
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
