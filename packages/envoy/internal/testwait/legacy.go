package testwait

import (
	"testing"
	"time"

	shared "github.com/sjawhar/envoy/testwait"
)

const Poll = pace

// Margin is how far before the test binary's deadline GiveUpAt puts the moment every wait for a
// fact gives up: marginOf the binary's -test.timeout as Run leaves it, read at each call, so a
// caller reads it once flags are parsed, never at package init. Under -timeout 0 no wait gives up
// before a deadline, and Margin is marginCap, 30 s, for a caller that uses it as a plain span.
func Margin() time.Duration {
	if timeout := binaryTimeout(); timeout > 0 {
		return marginOf(timeout)
	}
	return marginCap
}

const PastTheRun = 24 * time.Hour

func UntilPolling[T any](t testing.TB, poll time.Duration, what string, read func() (T, bool)) T {
	t.Helper()
	var value T
	end, bounded := GiveUpAt(t)
	began := beganAt(bounded)
	for {
		var holds bool
		if value, holds = read(); holds {
			return value
		}
		if bounded && !currentClock().Now().Before(end) {
			gaveUp(t, what, began, end, func() string { return shared.Describe(value) })
			return value
		}
		time.Sleep(poll)
	}
}

func Bounded(t *testing.T, bound, spare time.Duration) time.Duration {
	if testDeadline, ok := t.Deadline(); ok {
		if left := time.Until(testDeadline) - spare; left < bound {
			shared.Watch(t, shared.Bound{Function: "Bounded", End: testDeadline.Add(-spare), EndDescription: shared.DeadlineLess(spare), Caller: packagePrefix})
			return left
		}
	}
	now := time.Now()
	shared.Watch(t, shared.Bound{Function: "Bounded", Began: now, End: now.Add(bound), Span: true, EndDescription: "the wait's own span of " + bound.String(), Caller: packagePrefix})
	return bound
}

func WithinPolling(t *testing.T, bound, poll time.Duration, what string, condition func() bool) {
	t.Helper()
	if waitUntil(time.Now().Add(bound), poll, condition) {
		return
	}
	t.Fatalf("timed out waiting for %s", what)
}

func Holds(bound, poll time.Duration, condition func() bool) bool {
	return waitUntil(time.Now().Add(bound), poll, condition)
}

func waitUntil(deadline time.Time, poll time.Duration, condition func() bool) bool {
	for time.Now().Before(deadline) {
		if condition() {
			return true
		}
		time.Sleep(poll)
	}
	return condition()
}

func HoldsOnChange(bound, poll time.Duration, condition func() bool, changed func() <-chan struct{}) bool {
	deadline := time.Now().Add(bound)
	var timer *time.Timer
	defer func() {
		if timer != nil {
			timer.Stop()
		}
	}()
	for time.Now().Before(deadline) {
		next := changed()
		if condition() {
			return true
		}
		wait := min(poll, time.Until(deadline))
		if timer == nil {
			timer = time.NewTimer(wait)
		} else {
			timer.Reset(wait)
		}
		select {
		case <-next:
		case <-timer.C:
		}
	}
	return condition()
}
