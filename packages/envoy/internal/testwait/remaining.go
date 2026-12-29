package testwait

import (
	"errors"
	"flag"
	"fmt"
	"os"
	"testing"
	"time"

	shared "github.com/cybermonklabs/legion/packages/envoy/testwait"
)

const unbounded = time.Duration(1 << 60)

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

func spent(left, spare, timeout time.Duration) string {
	if timeout <= spare {
		return fmt.Sprintf("the test binary's -timeout is %s, not more than the %s this wait must leave its test before the deadline, so no test has room to wait: raise -timeout",
			timeout, spare)
	}
	return fmt.Sprintf("the test binary's deadline leaves %s, not more than the %s this wait must leave its test: the binary began its tests %s ago under -timeout %s, and what ran before this wait (an earlier test, or this test's own earlier waits) used up that deadline",
		left.Round(time.Millisecond), spare, (timeout - left).Round(time.Millisecond), timeout)
}

func binaryTimeout() time.Duration {
	return flag.Lookup("test.timeout").Value.(flag.Getter).Get().(time.Duration)
}
