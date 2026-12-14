package testwait

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"testing"
	"time"

	shared "github.com/sjawhar/envoy/testwait"
)

// unbounded is Remaining's answer under -timeout 0, which sets no deadline: 1<<60 ns, about 36
// years, a span no wait reaches that time.Now().Add and a timer still take.
// Callers not yet on testwait.go's waits still use this, through Remaining and Left. Remove it
// with its last caller.
const unbounded = time.Duration(1 << 60)

// Remaining is how long a wait that begins now in t may last when it must leave its test spare
// before the test binary's deadline, the one go test's -timeout sets, to fail in and run its
// cleanups: that deadline less spare, less now; under -timeout 0, a span no wait reaches. A wait
// bounded by it ends on its fact or gives up with spare left, never at a fixed span. With spare or
// less left there is no span to wait, and Remaining fails t at once on the one line Left gives,
// written to stderr first, as a wait that gives up writes its line (gaveUp). After that line comes
// the one a wait begun past its end prints (shared.Fail): that its give-up is collateral,
// and the longest completed testwait wait recorded so far, or that none is recorded yet, then the
// goroutine stacks where no give-up of the binary has printed them yet.
// Callers not yet on testwait.go's waits still use this. Remove it with its last caller.
func Remaining(t *testing.T, spare time.Duration) time.Duration {
	t.Helper()
	left, err := leftOf(t, spare, "Remaining")
	if err != nil {
		began := time.Now()
		deadline, _ := t.Deadline()
		text := err.Error()
		_, _ = os.Stderr.WriteString(text + "\n")
		shared.Fail(t, text, shared.Wait{Began: began, End: deadline.Add(-spare), EndDescription: shared.DeadlineLess(spare)})
	}
	return left
}

// Left is Remaining for a caller that must not end its goroutine, such as a helper a hook calls on
// a goroutine other than the test's, where t.Fatal would end the hook rather than the test: with
// spare or less of the deadline left it fails nothing and returns, as an error, the line Remaining
// fails with, "testwait: <test>: " and the cause (spent). Otherwise the span it gives ends at the
// deadline less spare, which is watched (shared.Watch): where a test fails after its wait gave up
// there, the watch's cleanup reads and prints the goroutine stacks.
// Callers not yet on testwait.go's waits still use this. Remove it with its last caller.
func Left(t *testing.T, spare time.Duration) (time.Duration, error) {
	return leftOf(t, spare, "Left")
}

func leftOf(t *testing.T, spare time.Duration, fn string) (time.Duration, error) {
	deadline, bounded := t.Deadline()
	if !bounded {
		return unbounded, nil
	}
	left := time.Until(deadline)
	if left <= spare {
		return 0, errors.New(oneLine.Replace("testwait: " + t.Name() + ": " + spent(left, spare, binaryTimeout())))
	}
	shared.Watch(t, shared.Bound{Function: fn, End: deadline.Add(-spare), EndDescription: shared.DeadlineLess(spare), Caller: packagePrefix})
	return left - spare, nil
}

// spent says why a wait that must leave spare of the test binary's deadline found only left. A
// -timeout of spare or less leaves no test room to wait: the run asks too little, and the text says
// to raise it. A longer one was used up before the wait began, by the tests the binary ran first or
// by this test's own earlier waits: the run is not set up wrong, and the text says how long the
// binary had been running its tests, the -timeout it began with less left (testing.M sets the
// deadline that long after the tests begin, M.startAlarm).
// Callers not yet on testwait.go's waits still use this, through Remaining and Left. Remove it
// with its last caller.
func spent(left, spare, timeout time.Duration) string {
	if timeout <= spare {
		return fmt.Sprintf("the test binary's -timeout is %s, not more than the %s this wait must leave its test before the deadline, so no test has room to wait: raise -timeout",
			timeout, spare)
	}
	return fmt.Sprintf("the test binary's deadline leaves %s, not more than the %s this wait must leave its test: the binary began its tests %s ago under -timeout %s, and what ran before this wait (an earlier test, or this test's own earlier waits) used up that deadline",
		left.Round(time.Millisecond), spare, (timeout - left).Round(time.Millisecond), timeout)
}

// binaryTimeout is the -timeout the test binary began its tests under, testing's -test.timeout
// flag, read as testing registers it (a time.Duration flag). Its caller reads it only once
// t.Deadline has reported a deadline, which only that flag sets.
// Callers not yet on testwait.go's waits still use this, through Remaining and Left. Remove it
// with its last caller.
func binaryTimeout() time.Duration {
	return flag.Lookup("test.timeout").Value.(flag.Getter).Get().(time.Duration)
}
