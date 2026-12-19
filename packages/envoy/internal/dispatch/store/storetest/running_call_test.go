package storetest

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/multitracer"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// queueInTransaction begins a transaction on database's pool under begin, and asks for queuedLock
// in it under ask on a goroutine of its own, rolling the transaction back once it has the lock, so
// its connection is back in the pool before the pool's close. It answers the backend the
// transaction runs on and the channel the lock statement's error comes on.
func queueInTransaction(t *testing.T, database *store.Store, begin, ask context.Context) (uint32, <-chan error) {
	t.Helper()
	tx, err := database.Pool.Begin(begin)
	if err != nil {
		t.Fatalf("begin a transaction: %v", err)
	}
	pid := tx.Conn().PgConn().PID()
	answered := make(chan error, 1)
	go func() {
		_, err := tx.Exec(ask, "select pg_advisory_xact_lock($1)", queuedLock)
		_ = tx.Rollback(context.Background())
		answered <- err
	}()
	return pid, answered
}

// NewRunningCall names the backend of the call whose context its Within marked and no other: with
// a decoy queued behind the lock on the same traced pool, sending the same statement under a
// context nobody marked, it names no backend, and once the marked call queues behind the same
// lock, WaitForRunningQueuedBehind answers that call's backend.
func TestNewRunningCallNamesTheMarkedCallAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := Open(t)
	calls := NewRunningCall()
	traced := TracedStore(t, database, calls)
	holder := holdQueuedLock(t, database)
	decoyPID, decoyAnswered := queueInTransaction(t, traced, ctx, ctx)
	queuedBehind(t, holder, decoyPID, decoyAnswered)
	if backends := calls.Backends(); len(backends) != 0 {
		t.Fatalf("NewRunningCall names backends %v while only the decoy %d, under a context nobody marked, runs the lock statement on its pool; want none", backends, decoyPID)
	}

	namedPID, namedAnswered := queueInTransaction(t, traced, ctx, calls.Within(ctx))
	pid, err, early := WaitForRunningQueuedBehind(t, holder, calls, namedAnswered)
	if early {
		t.Fatalf("the marked call's statement answered (%v) before it queued behind the holder's lock", err)
	}
	if pid != namedPID {
		t.Fatalf("WaitForRunningQueuedBehind answered backend %d, want the marked call's %d (the decoy is %d)", pid, namedPID, decoyPID)
	}
	releaseEach(t, holder, decoyAnswered, namedAnswered)
}

// Within marks a context for its own RunningStatements alone, and a context derived from the
// marked one keeps the mark: with a decoy queued behind the lock under another NewRunningCall's
// Within, on a pool both trace, the decoy's names it and this one names no backend; the call that
// begins its transaction under this one's marked context, and sends the lock statement under a
// context derived from it, is the backend WaitForRunningQueuedBehind answers.
func TestWithinMarksTheCallForItsOwnRunningCallAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := Open(t)
	named, other := NewRunningCall(), NewRunningCall()
	traced := TracedStore(t, database, multitracer.New(named, other))
	holder := holdQueuedLock(t, database)
	decoyPID, decoyAnswered := queueInTransaction(t, traced, other.Within(ctx), other.Within(ctx))
	queuedBehind(t, holder, decoyPID, decoyAnswered)
	if backends := other.Backends(); !slices.Equal(backends, []uint32{decoyPID}) {
		t.Fatalf("the decoy's NewRunningCall names backends %v while the decoy %d, under its Within, waits in the lock statement; want [%d]", backends, decoyPID, decoyPID)
	}
	if backends := named.Backends(); len(backends) != 0 {
		t.Fatalf("NewRunningCall names backends %v while only the decoy %d, under another NewRunningCall's Within, runs the lock statement on its pool; want none", backends, decoyPID)
	}

	marked := named.Within(ctx)
	derived, cancel := context.WithCancel(marked)
	defer cancel()
	namedPID, namedAnswered := queueInTransaction(t, traced, marked, derived)
	pid, err, early := WaitForRunningQueuedBehind(t, holder, named, namedAnswered)
	if early {
		t.Fatalf("the marked call's statement answered (%v) before it queued behind the holder's lock", err)
	}
	if pid != namedPID {
		t.Fatalf("WaitForRunningQueuedBehind answered backend %d, want the marked call's %d (the decoy is %d)", pid, namedPID, decoyPID)
	}
	releaseEach(t, holder, decoyAnswered, namedAnswered)
}
