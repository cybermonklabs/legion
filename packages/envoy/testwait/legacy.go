package testwait

import (
	"testing"
	"time"
)

// Poll is pace, for a caller that asks a condition in a loop of its own.
const Poll = pace

// pace is how often a condition is asked. It is short enough that a test which passes in
// milliseconds still does, and long enough that a waiting test costs a loaded machine little.
const pace = 10 * time.Millisecond

// Bounded is bound, or what is left of the test binary's own deadline less spare when that is
// sooner, so a -timeout smaller than bound still reports the wait rather than the binary's panic.
// spare is the caller's, not an internal testwait package's Margin. The bound it gives is watched
// (Watch).
func Bounded(t *testing.T, bound, spare time.Duration) time.Duration {
	if testDeadline, ok := t.Deadline(); ok {
		if left := time.Until(testDeadline) - spare; left < bound {
			Watch(t, Bound{Function: "Bounded", End: testDeadline.Add(-spare), EndDescription: DeadlineLess(spare), Caller: packagePrefix})
			return left
		}
	}
	now := time.Now()
	Watch(t, Bound{Function: "Bounded", Began: now, End: now.Add(bound), Span: true, EndDescription: "the wait's own span of " + bound.String(), Caller: packagePrefix})
	return bound
}

// WithinPolling waits for condition under the caller's own bound and its own pace, with no
// clamp to the test binary's deadline, failing the test with what it waited for when the bound
// passes.
func WithinPolling(t *testing.T, bound, poll time.Duration, what string, condition func() bool) {
	t.Helper()
	if waitUntil(time.Now().Add(bound), poll, condition) {
		return
	}
	t.Fatalf("timed out waiting for %s", what)
}

// Holds reports whether condition held before bound passed, asking it every poll, and fails
// nothing itself. A condition whose source signals its own changes waits through Envoy's
// internal/testwait HoldsOnChange, which asks again at each change.
func Holds(bound, poll time.Duration, condition func() bool) bool {
	return waitUntil(time.Now().Add(bound), poll, condition)
}

// waitUntil asks condition every poll until it holds or deadline passes, reporting which. It
// asks once more after the deadline, so a condition that came true during the last sleep is not
// reported false.
func waitUntil(deadline time.Time, poll time.Duration, condition func() bool) bool {
	for time.Now().Before(deadline) {
		if condition() {
			return true
		}
		time.Sleep(poll)
	}
	return condition()
}
