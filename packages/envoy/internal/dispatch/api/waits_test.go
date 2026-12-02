package api

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/goroutinetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The package's own waits for a fact, beside testwait's. Each ends on its fact, and its one bound
// is the test binary's deadline less testwait's margin: a loaded machine that is merely slow
// passes, and a fact that never comes fails the test by name, with what was last read, before go
// test's alarm. None holds a span of its own but awaitStill, whose fact is an absence no proof
// from state, synctest or a later action reaches: it holds its caller's span through testwait.Span,
// with the why stillWhy gives.

// waitUntil waits until condition holds, failing the test with what when it never does. It asks at
// the shared wait's pace and gives up at its bound (testwait.Until).
func waitUntil(t *testing.T, what string, condition func() bool) {
	t.Helper()
	testwait.Until(t, what, func() (bool, bool) {
		held := condition()
		return held, held
	})
}

// stillWhy is the why of the span awaitStill holds (testwait.Span): what its callers count is a
// product's background work over real network I/O, which no proof of an absence reaches before it.
const stillWhy = "the count is of background work the product runs on its own over real network I/O (a hub's " +
	"recomputes, a pool's acquires, a log's head, a relay's reads, a sweep's statements): no state the test reads says that " +
	"work is finished, the code does real network I/O, which synctest cannot wait on, and no later action of the test's is " +
	"ordered after work the product starts on its own"

// awaitStill waits until count has not moved over a span of still, and answers its value then: a
// wait for activity to settle - a hub's recomputes, a pool's acquires, a log's head - before a
// test measures one change alone. Each ask reads count, holds the span (testwait.Span, for
// stillWhy) and reads count again; it holds once the two readings agree, and every count a caller
// passes only grows, so the count held still across the whole span. It asks at the shared wait's
// pace and gives up at its bound (testwait.Until), and a span that would end past that bound ends
// there and fails. still is the length of the calm the test needs, not a bound: the wait ends only
// once count holds still that long, however long the activity runs.
func awaitStill(t *testing.T, what string, still time.Duration, count func() int64) int64 {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("%s to hold still for %s (its last reading)", what, still), func() (int64, bool) {
		before := count()
		testwait.Span(t, still, stillWhy)
		after := count()
		return after, after == before
	})
}

// awaitParked waits until the goroutine whose id is id (goroutinetest.ID), which what names, is
// parked in state, the wait its trace's header names ("chan receive", "select"), inside in, a
// function its trace names. Parked there, the goroutine moves on only once what that wait waits
// for comes, so its state is the proof of where it stands, read rather than waited out over a
// span. The state is read from one dump of every goroutine (goroutineTrace), by the goroutine's
// own id, so another test's goroutine parked in the same place is never taken for this one. Each
// ask first reads refuted, which answers why the park can no longer come (the goroutine returned,
// or went on past where it was to park) or "": a reason fails the row at once with it, rather than
// at the wait's bound. That bound is the test binary's deadline less testwait's margin
// (testwait.Until), and its failure prints the last trace read.
func awaitParked(t *testing.T, what string, id uint64, state, in string, refuted func() string) {
	t.Helper()
	parked := fmt.Sprintf("goroutine %d [%s", id, state)
	testwait.Until(t, what+" parked in "+state+" inside "+in+" (its goroutine's trace)", func() (string, bool) {
		if reason := refuted(); reason != "" {
			t.Fatal(reason)
		}
		trace := goroutineTrace(id)
		return trace, strings.HasPrefix(trace, parked) && strings.Contains(trace, in+"(")
	})
}

// workWaitState is the state a goroutine parks in inside duty.(*Work).Wait while work runs, as its
// trace's header names it: a receive from the counter's idle channel.
const workWaitState = "chan receive"

// waitParkedIn starts wait, which what names, on a goroutine of its own and answers the channel
// its return closes, once that goroutine is parked in duty.(*Work).Wait (workWaitState) inside in,
// a function its trace names (awaitParked). Parked there, the wait returns only once the counter
// it waits on counts nothing, so the goroutine's state is the proof that it holds, read rather
// than waited out over a span. A wait that returns without parking fails the row at once, saying
// what still ran (still).
func waitParkedIn(t *testing.T, what string, wait func(), in, still string) <-chan struct{} {
	t.Helper()
	ids, waited := make(chan uint64, 1), make(chan struct{})
	go func() {
		defer close(waited)
		ids <- goroutinetest.ID()
		wait()
	}()
	id := testwait.Receive(t, what+"'s goroutine to start", ids)
	awaitParked(t, what, id, workWaitState, in, func() string {
		select {
		case <-waited:
			return what + " returned while " + still
		default:
			return ""
		}
	})
	return waited
}

// goroutineTrace is the trace of the goroutine whose id is id (goroutinetest.ID), read from one
// dump of every goroutine, or "" once that goroutine has returned.
func goroutineTrace(id uint64) string {
	header := fmt.Sprintf("goroutine %d [", id)
	for _, trace := range goroutinetest.Traces() {
		if strings.HasPrefix(trace, header) {
			return trace
		}
	}
	return ""
}

// goroutinesStartedBy is the trace of every goroutine still running that the goroutine whose id
// is parent started (the "created by ... in goroutine <parent>" line of its trace), read from one
// dump of every goroutine. The parent need not be running still.
func goroutinesStartedBy(parent uint64) []string {
	createdIn := fmt.Sprintf(" in goroutine %d\n", parent)
	var started []string
	for _, trace := range goroutinetest.Traces() {
		for line := range strings.Lines(trace) {
			if strings.HasPrefix(line, "created by ") && strings.HasSuffix(line, createdIn) {
				started = append(started, trace)
				break
			}
		}
	}
	return started
}

// pastTheRun is a span longer than any run of a test binary of this package: longer than the
// longest -timeout a command of this repository gives it (the API race step's 70 minutes,
// .github/workflows/ci-job-envoy-go-race-api.yaml). A test sets a product's window or interval to it
// where the row needs that window never to close during the run (a settle it triggers itself, a
// liveness it does not exercise), so a loaded machine cannot close it before the binary's deadline
// ends the test.
const pastTheRun = 24 * time.Hour

// runLeft is what is left of the test binary's run: the time until its deadline, or pastTheRun
// when it runs with none (-timeout 0). A mark set past a product's allowance by runLeft is still
// past it when the server reads it, however late in the run that is, and past it by no more than
// the run itself, so the row still tests the allowance and not a day beyond it.
func runLeft(t *testing.T) time.Duration {
	t.Helper()
	if deadline, ok := t.Deadline(); ok {
		return time.Until(deadline)
	}
	return pastTheRun
}

// queuedWaiters is what releaseOnceQueued last read: the backends queued behind the held lock, and
// the error that ended the reading, either a read's own or the shared wait's give-up.
type queuedWaiters struct {
	count int
	err   error
}

// releaseOnceQueued runs release from a goroutine of its own once want backends queue behind the
// lock holder's transaction owns (storetest.LockWaiters), and answers a channel that then receives
// what it last read. It is for a row whose own goroutine is held until the calls it raced answer,
// which they do only once the lock is released, so the wait cannot run on the test's goroutine.
// That goroutine calls no t method, so it waits through the shared wait's form for a helper with
// no t (testwait.InHelper): at that wait's give-up, the test binary's deadline less testwait's
// margin, it releases with the count it last read, short of want, and the give-up's error, and the
// row's goroutine fails by name.
func releaseOnceQueued(t *testing.T, holder pgx.Tx, want int, release func()) <-chan queuedWaiters {
	t.Helper()
	queued := make(chan queuedWaiters, 1)
	go func() {
		defer release()
		var last queuedWaiters
		if err := testwait.InHelper("releaseOnceQueued", fmt.Sprintf("%d backends to queue behind the held lock", want), func() bool {
			last.count, last.err = storetest.LockWaiters(context.Background(), holder)
			return last.err != nil || last.count >= want
		}); err != nil {
			last.err = err
		}
		queued <- last
	}()
	return queued
}
