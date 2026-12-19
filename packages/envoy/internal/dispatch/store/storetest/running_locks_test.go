package storetest

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// namedCallStatement is the statement the rows below name a call under test by: it asks for
// queuedLock as the decoy's statement does, and holds namedCallFragment, which the decoy's lacks.
const (
	namedCallStatement = `select pg_advisory_xact_lock($1), 'the named call'`
	namedCallFragment  = `'the named call'`
)

// queueDecoyOn asks for queuedLock on a connection of traced's pool, with a statement the named
// call's fragment is not in, waits until that backend has queued behind holder, and answers its pid
// and the channel its statement answers on. It runs on the same pool, and so under the same tracer,
// as the named call: a helper that named every backend of the pool, or every backend behind the
// lock, would take it for the call. The statement runs in no transaction of its own, so it gives
// the lock back as it answers.
func queueDecoyOn(t *testing.T, traced *store.Store, holder pgx.Tx) (uint32, <-chan error) {
	t.Helper()
	decoy, err := traced.Pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("take the decoy's connection: %v", err)
	}
	testcleanup.Add(t, decoy.Release)
	pid := decoy.Conn().PgConn().PID()
	answered := make(chan error, 1)
	go func() {
		_, err := decoy.Exec(context.Background(), "select pg_advisory_xact_lock($1)", queuedLock)
		answered <- err
	}()
	queuedBehind(t, holder, pid, answered)
	return pid, answered
}

// requireRunning fails t unless backend pid runs namedCallStatement now.
func requireRunning(t *testing.T, database *store.Store, pid uint32) {
	t.Helper()
	var query string
	if err := database.Pool.QueryRow(context.Background(), `select query from pg_stat_activity where pid = $1`, pid).Scan(&query); err != nil {
		t.Fatalf("read backend %d's statement: %v", pid, err)
	}
	if query != namedCallStatement {
		t.Fatalf("backend %d runs %q, want the named call's %q", pid, query, namedCallStatement)
	}
}

// RunningQueuedBehind names the backend running the statement its RunningStatements matches and
// no other: with the decoy queued behind the lock on the same traced pool, it answers no backend,
// and RunningStatements names none; once the named call queues, it answers that call's backend.
// When the call has ended, RunningStatements names its backend no more.
func TestRunningQueuedBehindNamesTheBackendRunningTheStatementAlone(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := Open(t)
	running := NewRunningStatements(namedCallFragment)
	traced := TracedStore(t, database, running)
	holder := holdQueuedLock(t, database)
	decoyPID, decoyAnswered := queueDecoyOn(t, traced, holder)

	if pid, queued, err := RunningQueuedBehind(ctx, holder, running); err != nil || queued {
		t.Fatalf("RunningQueuedBehind = %d, %t (%v) with only the decoy %d queued behind the lock; want no backend", pid, queued, err, decoyPID)
	}
	if backends := running.Backends(); len(backends) != 0 {
		t.Fatalf("RunningStatements names backends %v with only the decoy %d running a statement; want none", backends, decoyPID)
	}

	namedAnswered := make(chan error, 1)
	go func() {
		_, err := traced.Pool.Exec(context.Background(), namedCallStatement, queuedLock)
		namedAnswered <- err
	}()
	namedPID := testwait.Until(t, "the named call's backend to queue behind the lock (the backend RunningQueuedBehind last answered)", func() (uint32, bool) {
		pid, queued, err := RunningQueuedBehind(ctx, holder, running)
		if err != nil {
			t.Fatal(err)
		}
		return pid, queued
	})
	if namedPID == decoyPID {
		t.Fatalf("RunningQueuedBehind answered the decoy %d, which runs no statement it matches", decoyPID)
	}
	requireRunning(t, database, namedPID)
	releaseEach(t, holder, decoyAnswered, namedAnswered)
	if backends := running.Backends(); len(backends) != 0 {
		t.Fatalf("RunningStatements names backends %v once the named call answered; want none", backends)
	}
}

// WaitForRunningQueuedBehind waits for the backend running the statement its RunningStatements
// matches: with the decoy already queued behind the lock on the same traced pool, it ends only once
// the named call has queued, and answers that call's backend; a call that answers before it queues
// ends the wait with its answer.
func TestWaitForRunningQueuedBehindWaitsForTheBackendRunningTheStatement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := Open(t)
	running := NewRunningStatements(namedCallFragment)
	traced := TracedStore(t, database, running)
	holder := holdQueuedLock(t, database)
	decoyPID, decoyAnswered := queueDecoyOn(t, traced, holder)

	unlocked := make(chan error, 1)
	go func() {
		_, err := traced.Pool.Exec(context.Background(), `select `+namedCallFragment)
		unlocked <- err
	}()
	if pid, err, early := WaitForRunningQueuedBehind(t, holder, running, unlocked); !early {
		t.Fatalf("WaitForRunningQueuedBehind answered backend %d for a call that takes no lock; want the call's answer", pid)
	} else if err != nil {
		t.Fatalf("the call that takes no lock: %v", err)
	}

	namedAnswered := make(chan error, 1)
	go func() {
		_, err := traced.Pool.Exec(context.Background(), namedCallStatement, queuedLock)
		namedAnswered <- err
	}()
	namedPID, err, early := WaitForRunningQueuedBehind(t, holder, running, namedAnswered)
	if early {
		t.Fatalf("the named call answered (%v) before it queued behind the holder's lock", err)
	}
	if namedPID == decoyPID {
		t.Fatalf("WaitForRunningQueuedBehind answered the decoy %d, which runs no statement it matches", decoyPID)
	}
	requireRunning(t, database, namedPID)
	if queued, err := QueuedBehind(ctx, holder, namedPID); err != nil || !queued {
		t.Fatalf("backend %d queued behind the holder once WaitForRunningQueuedBehind returned: %t (%v), want true", namedPID, queued, err)
	}
	releaseEach(t, holder, decoyAnswered, namedAnswered)
}

// A RunningStatements that names no statement would name every backend of its pool, so neither
// constructor makes one.
func TestARunningStatementsThatNamesNoStatementIsRefused(t *testing.T) {
	t.Parallel()
	for name, construct := range map[string]func(){
		"NewRunningStatements(\"\")":     func() { NewRunningStatements("") },
		"NewRunningStatementsWhere(nil)": func() { NewRunningStatementsWhere(nil) },
	} {
		t.Run(name, func(t *testing.T) {
			defer func() {
				if recover() == nil {
					t.Fatalf("%s made a RunningStatements; want a panic", name)
				}
			}()
			construct()
		})
	}
}
