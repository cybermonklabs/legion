package storetest

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// RunningQueuedBehind reports a backend that runs one of running's statements now
// (RunningStatements) and waits on a lock holder's transaction owns, directly or behind an earlier
// waiter (QueuedBehind): the backend of the call under test that sent the statement, named by that
// statement while it runs, so no other backend queued behind the same lock answers for the call.
// It reads through holder's own connection, since the call under test can drain the shared pool
// while it waits, and a read that needed a pool connection of its own would then never run. It
// answers false while none has queued. It fails no test, so a wait of the test's own can read it
// beside what else it checks.
func RunningQueuedBehind(ctx context.Context, holder pgx.Tx, running *RunningStatements) (uint32, bool, error) {
	for _, pid := range running.Backends() {
		queued, err := QueuedBehind(ctx, holder, pid)
		if err != nil {
			return 0, false, err
		}
		if queued {
			return pid, true, nil
		}
	}
	return 0, false, nil
}

// WaitForRunningQueuedBehind waits until a backend that runs one of running's statements queues
// behind a lock holder's transaction owns (RunningQueuedBehind), polling through holder's own
// connection, and returns that backend's pid. It returns the call's answer and true if the call
// answers on answered before a poll observes such a backend. The caller decides whether that
// early answer is allowed. It fails the test if neither ever happens, naming each backend that
// ran one of the statements at the last try and the locks it waited for
// (LockWaitsOf).
func WaitForRunningQueuedBehind[T any](t testing.TB, holder pgx.Tx, running *RunningStatements, answered <-chan T) (uint32, T, bool) {
	t.Helper()
	var answer T
	var early bool
	var pid uint32
	ctx := context.Background()
	testwait.Until(t, "a backend running the call's statement to queue behind the lock, or the call to answer", func() (string, bool) {
		select {
		case answer = <-answered:
			early = true
			return "answered", true
		default:
		}
		queuedPID, queued, err := RunningQueuedBehind(ctx, holder, running)
		if err != nil {
			t.Fatal(err)
		}
		if queued {
			pid = queuedPID
			return fmt.Sprintf("backend %d queued", pid), true
		}
		backends := running.Backends()
		if len(backends) == 0 {
			return "no backend runs the call's statement, and the call has not answered", false
		}
		waits := make([]string, 0, len(backends))
		for _, backend := range backends {
			lock, err := LockWaitsOf(ctx, holder, backend)
			if err != nil {
				t.Fatal(err)
			}
			waits = append(waits, fmt.Sprintf("backend %d waits for: %s", backend, lock))
		}
		return "none queued behind the holder, and the call has not answered; " + strings.Join(waits, "; "), false
	})
	return pid, answer, early
}
