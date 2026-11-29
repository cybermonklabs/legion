package api

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The package's own waits for a fact, beside testwait's. Each ends on its fact, and its one bound
// is the test binary's deadline less testwait's margin, never a span of its own: a loaded machine
// that is merely slow passes, and a fact that never comes fails the test by name, with what was
// last read, before go test's alarm.

// waitUntil waits until condition holds, failing the test with what when it never does. It asks at
// the shared wait's pace and gives up at its bound (testwait.Until).
func waitUntil(t *testing.T, what string, condition func() bool) {
	t.Helper()
	testwait.Until(t, what, func() (bool, bool) {
		held := condition()
		return held, held
	})
}

// awaitStill waits until count has not moved for still, and answers its value then: a wait for
// activity to settle - a hub's recomputes, a pool's acquires, a log's head - before a test
// measures one change alone. It reads count at the shared wait's pace and gives up at its bound
// (testwait.Until). still is the length of the calm the test needs, not a bound: the wait ends
// only once count holds still that long, however long the activity runs.
func awaitStill(t *testing.T, what string, still time.Duration, count func() int64) int64 {
	t.Helper()
	last, since := count(), time.Now()
	return testwait.Until(t, fmt.Sprintf("%s to hold still for %s (its last reading)", what, still), func() (int64, bool) {
		if n := count(); n != last {
			last, since = n, time.Now()
		}
		return last, time.Since(since) >= still
	})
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
