package testwait

import (
	"testing"
	"time"

	shared "github.com/sjawhar/envoy/testwait"
)

// This file holds waits and constants for tests of other Envoy packages not yet moved to the
// waits of testwait.go, and for internal/testnats, and HoldsOnChange, Holds for a condition whose
// source signals its own changes, which the Legion intake rig's waits use. Its waits on a server's
// own fact use Holds at Poll's pace and end 30 s before the test binary's deadline, or halfway to
// it when less than a minute is left (testnats' testDeadline). That is later than the moment every
// wait of testwait.go but Eventually gives up.
// Callers not yet moved still use these; each goes with its last caller.

// Poll is how often a condition is asked.
// Callers not yet moved, internal/testnats's waits on a server's own fact among them, still use
// this; it goes with its last caller.
const Poll = pace

// Margin is how long before the test binary's deadline every wait of testwait.go but Eventually
// gives up (margin): the time the failing test's cleanups and the failure itself have to run in
// before Go's alarm panics the binary. A bound of another package's that must end before that alarm
// too (testdb's connect timeout) leaves the same.
// Callers not yet moved still use this; it goes with its last caller.
const Margin = margin

// PastTheRun is a span longer than any run of a test binary: longer than the longest -timeout a
// command of this repository gives one (the API race step's 70 minutes,
// .github/workflows/ci-job-envoy-go-race-api.yaml). A test sets a product's window, interval or
// timeout to it where the row needs that span never to end during the run (a hold that must stay
// live, a ping on a healthy connection, a publish bound the row does not race), so a loaded machine
// cannot end it before the binary's deadline ends the test.
// Callers not yet moved still use this; it goes with its last caller.
const PastTheRun = 24 * time.Hour

// UntilPolling is Until asking every poll rather than at the package's pace, for a reading too
// costly to ask a hundred times a second. Its bound and its failure are Until's: it gives up where
// GiveUpAt says, asking once after that moment, and its failure prints the last value read.
// Callers not yet moved still use this; it goes with its last caller.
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

// Bounded is bound, or what is left of the test binary's own deadline less spare when that is
// sooner, so a -timeout smaller than bound still reports the wait rather than the binary's panic.
// spare is the caller's, not this package's margin. The bound it gives is watched (shared.Watch):
// where a test fails after its wait gave up at that bound's end, the watch's cleanup reads and
// prints the goroutine stacks.
// Callers not yet moved still use this; it goes with its last caller.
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

// WithinPolling waits for condition under the caller's own bound and its own pace, with no
// clamp to the test binary's deadline, failing the test with what it waited for when the bound
// passes.
// Callers not yet moved still use this; it goes with its last caller.
func WithinPolling(t *testing.T, bound, poll time.Duration, what string, condition func() bool) {
	t.Helper()
	if waitUntil(time.Now().Add(bound), poll, condition) {
		return
	}
	t.Fatalf("timed out waiting for %s", what)
}

// Holds reports whether condition held before bound passed, asking it every poll, and fails
// nothing itself. A condition whose source signals its own changes waits through HoldsOnChange,
// which asks again at each change.
// Callers not yet moved, internal/testnats's waits on a server's own fact among them, still use
// this; it goes with its last caller.
func Holds(bound, poll time.Duration, condition func() bool) bool {
	return waitUntil(time.Now().Add(bound), poll, condition)
}

// waitUntil asks condition every poll until it holds or deadline passes, reporting which. It
// asks once more after the deadline, so a condition that came true during the last sleep is not
// reported false.
// Callers not yet moved still use this, through the two above; it goes with its last caller.
func waitUntil(deadline time.Time, poll time.Duration, condition func() bool) bool {
	for time.Now().Before(deadline) {
		if condition() {
			return true
		}
		time.Sleep(poll)
	}
	return condition()
}

// HoldsOnChange is Holds for a condition whose source signals its own changes: changed answers the
// channel the source's next change closes. It takes that channel before each question, so a change
// that comes while condition answers false, or after, closes the channel it then waits on. It
// waits for that close or for poll, whichever comes first, and for no longer than what is left
// before bound passes: so it returns at the change that makes condition hold, and a change the
// source does not signal is still read at poll's pace. A nil channel never closes, so its wait is
// poll's. Each question first reads the clock, so signals that keep coming still end at bound, and
// it asks once more after bound has passed, as Holds does. One timer, armed at the first false
// answer, serves every wait and is stopped as it returns. It fails nothing itself.
// The Legion intake rig's waits (internal/dispatch/legion's waitFor and runUntil) use this; it
// goes with its last caller.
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
