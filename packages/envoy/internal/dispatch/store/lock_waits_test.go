package store

import (
	"context"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"testing/fstest"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A wait for a lock wait in this package's tests reads the backend of the call under test alone:
// its pid, read from the one connection the call runs on (singleConnection), or, for the
// migration runner, the session that holds the migration key (runnerBackend). The tests beside it
// run in databases of their own, but within a test's database another session can queue behind the
// same lock (a write the test holds, a pass the code under test starts), and a wait that counted
// every waiter would end on it. This package cannot import storetest, which imports it, so these
// are its own forms of storetest's SingleConnection and QueuedBehind
// (docs/testing/a-test-reads-a-lock-wait-from-pg_locks.md).

// runnerBackend selects the migration runner's backend pid, with migrationLockKey as $1: the
// session of the test's database that holds the key (migrationKeyRows). The runner takes the key,
// session-level, on the connection it then applies a migration on, and keeps it while that
// migration waits for a lock (inMigrationLockTx, applyNonTransactionalMigration); no other session
// of a test that waits on the runner holds it.
const runnerBackend = "select pid " + migrationKeyRows + " and granted"

// singleConnection is a copy of s whose pool holds one connection, opened from the configuration
// s's pool was opened with, and that connection's backend pid: every call a test makes on the copy
// runs on that one backend, so a wait for the call's lock wait reads that backend alone, and no
// other session waiting on the same lock is taken for it. It is storetest.SingleConnection for
// this package's own tests. The copy keeps every other field of s as it holds it when the test
// calls this, its lock discipline and its fill sizes among them. The pool closes when t ends, once
// its connection has come back. A call that holds two connections at once cannot run on it.
func singleConnection(t *testing.T, s *Store) (*Store, uint32) {
	t.Helper()
	config := s.Pool.Config()
	config.MaxConns = 1
	config.MinConns = 0
	config.MinIdleConns = 0
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open a pool of one connection: %v", err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "the connection of the one-connection pool to come back, so the pool closes", pool.Close)
	})
	conn, err := pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("take out the one connection: %v", err)
	}
	pid := conn.Conn().PgConn().PID()
	conn.Release()
	one := *s
	one.Pool = NewPool(pool)
	return &one, pid
}

// awaitBlockedBy waits until the backend pid, the one connection a call under test runs on
// (singleConnection), waits on a lock the backend holder holds or is queued for ahead of it
// (pg_blocking_pids), reading through s's pool. It returns the call's answer and true if the call
// answers on answered before its backend waits: such a call never waited on the lock, and the
// caller fails with what it answered. Its one bound is the test binary's deadline less testwait's
// margin (testwait.Until), where it fails naming the backends pid last waited on.
func awaitBlockedBy[T any](t *testing.T, s *Store, holder, pid uint32, answered <-chan T) (T, bool) {
	t.Helper()
	var answer T
	var early bool
	testwait.Until(t, fmt.Sprintf("backend %d to wait on a lock backend %d holds, or its call to answer (the backends it last waited on)", pid, holder), func() ([]int32, bool) {
		select {
		case answer = <-answered:
			early = true
			return nil, true
		default:
		}
		var blockers []int32
		if err := s.Pool.QueryRow(context.Background(), `select pg_blocking_pids($1)`, int32(pid)).Scan(&blockers); err != nil {
			t.Fatalf("read whom backend %d waits on: %v", pid, err)
		}
		for _, blocker := range blockers {
			if uint32(blocker) == holder {
				return blockers, true
			}
		}
		return blockers, false
	})
	return answer, early
}

// blockedLock is the advisory lock TestAwaitBlockedByWaitsForTheNamedBackend holds and has two
// backends ask for, on a database of its own.
const blockedLock = 6337

// nthRead is a tracer that closes reached once a statement holding statement has started n times
// on the pool it traces. A wait that sends such a statement once at each reading, and ends at the
// reading that answers what it waits for, has then made n-1 readings that did not end it.
type nthRead struct {
	statement string
	n         int32
	reads     atomic.Int32
	reached   chan struct{}
}

func newNthRead(statement string, n int32) *nthRead {
	return &nthRead{statement: statement, n: n, reached: make(chan struct{})}
}

func (r *nthRead) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, r.statement) && r.reads.Add(1) == r.n {
		close(r.reached)
	}
	return ctx
}

func (*nthRead) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// tracedBy is a store on s's database whose pool, opened from the configuration s's pool was
// opened with, sends every statement past tracer. The pool closes when t ends.
func tracedBy(t *testing.T, s *Store, tracer pgx.QueryTracer) *Store {
	t.Helper()
	config := s.Pool.Config()
	config.ConnConfig.Tracer = tracer
	pool, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("open the traced pool: %v", err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "every connection of the traced pool to come back, so the pool closes", pool.Close)
	})
	return &Store{Pool: NewPool(pool)}
}

// awaitBlockedBy ends its wait only once the backend it is given waits on the holder: with a
// decoy queued behind the holder's lock, the named backend asks for the lock only once the wait has
// started its second reading (nthRead), so a wait that ended on the decoy ends at its first reading
// and fails the row.
func TestAwaitBlockedByWaitsForTheNamedBackend(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openEmptyTestStore(t)
	decoy, decoyPID := singleConnection(t, store)
	named, namedPID := singleConnection(t, store)
	reads := newNthRead(`select pg_blocking_pids($1)`, 2)
	watched := tracedBy(t, store, reads)
	holder, err := store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if _, err := holder.Exec(ctx, "select pg_advisory_xact_lock($1)", blockedLock); err != nil {
		t.Fatal(err)
	}
	holderPID := holder.Conn().PgConn().PID()
	ended := t.Context()
	lock := func(one *Store, start <-chan struct{}) <-chan error {
		locked := make(chan error, 1)
		go func() {
			if start != nil {
				select {
				case <-start:
				case <-ended.Done():
					locked <- ended.Err()
					return
				}
			}
			_, err := one.Pool.Exec(context.Background(), "select pg_advisory_xact_lock($1)", blockedLock)
			locked <- err
		}()
		return locked
	}
	decoyLocked := lock(decoy, nil)
	if err, early := awaitBlockedBy(t, store, holderPID, decoyPID, decoyLocked); early {
		t.Fatalf("the decoy %d took the lock (%v) while backend %d held it", decoyPID, err, holderPID)
	}

	namedLocked := lock(named, reads.reached)
	if err, early := awaitBlockedBy(t, watched, holderPID, namedPID, namedLocked); early {
		t.Fatalf("backend %d took the lock (%v) while backend %d held it", namedPID, err, holderPID)
	}
	select {
	case <-reads.reached:
	default:
		t.Fatalf("awaitBlockedBy(%d, %d) ended at its first reading, and %d asks for the lock only at the second: the wait ended on the decoy %d", holderPID, namedPID, namedPID, decoyPID)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	for _, locked := range []<-chan error{decoyLocked, namedLocked} {
		if err := testwait.Receive(t, "a backend queued behind the holder to take the lock once it rolled back", locked); err != nil {
			t.Fatal(err)
		}
	}
}

// waitForQueuedLock answers the runner's backend, the session that holds the migration key
// (runnerBackend), and no other session queued for the same lock in the same mode. The runner's
// first lock on a table it alters is SHARE UPDATE EXCLUSIVE, so the holder takes things in SHARE
// mode, which that lock waits for, and a decoy asks for SHARE UPDATE EXCLUSIVE behind it. The
// migration starts only once the wait has made its first reading (nthRead), while the decoy alone
// is queued in that mode, so a wait that took any session queued for the lock answers the decoy.
// Once the holder and the decoy end, the migration applies.
func TestWaitForQueuedLockAnswersTheRunnersBackend(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := openEmptyTestStore(t)
	if _, err := store.Pool.Exec(ctx, "create table things (kind text)"); err != nil {
		t.Fatal(err)
	}
	reads := newNthRead(runnerBackend, 1)
	watched := tracedBy(t, store, reads)
	holderConn := connectForTest(t, ctx, store)
	holder, err := holderConn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(context.Background())
	if _, err := holder.Exec(ctx, "lock table things in share mode"); err != nil {
		t.Fatal(err)
	}
	decoyConn := connectForTest(t, ctx, store)
	decoy, err := decoyConn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	decoyPID := decoyConn.PgConn().PID()
	// The decoy's statement and the migration end before the connections close: the holder's
	// rollback, deferred, lets the decoy's statement end, and the deferred cancel ends the migration.
	decoyLocked, decoyEnded := make(chan error, 1), make(chan struct{})
	t.Cleanup(func() { <-decoyEnded })
	defer decoy.Rollback(context.Background())
	go func() {
		defer close(decoyEnded)
		_, err := decoy.Exec(context.Background(), "lock table things in share update exclusive mode")
		decoyLocked <- err
	}()
	if err, early := awaitBlockedBy(t, store, holderConn.PgConn().PID(), decoyPID, decoyLocked); early {
		t.Fatalf("the decoy took things' SHARE UPDATE EXCLUSIVE (%v) while the holder held SHARE", err)
	}

	cut, cancel := context.WithCancel(ctx)
	defer cancel()
	migrated, migrateEnded := make(chan error, 1), make(chan struct{})
	t.Cleanup(func() { <-migrateEnded })
	go func() {
		defer close(migrateEnded)
		select {
		case <-reads.reached:
		case <-cut.Done():
			migrated <- cut.Err()
			return
		}
		migrated <- store.migrate(cut, fstest.MapFS{
			"migrations/0001_added.up.sql": {Data: []byte("alter table things add column added int")},
		})
	}()
	runner := waitForQueuedLock(t, watched, "things", "ShareUpdateExclusiveLock")
	if runner == decoyPID {
		t.Fatalf("waitForQueuedLock answered the decoy %d, queued for things' SHARE UPDATE EXCLUSIVE before the runner started", decoyPID)
	}
	var holdsKey bool
	if err := store.Pool.QueryRow(ctx, "select exists (select 1 "+migrationKeyRows+" and granted and pid = $2)", migrationLockKey, int32(runner)).Scan(&holdsKey); err != nil {
		t.Fatalf("read whether backend %d holds the migration key: %v", runner, err)
	}
	if !holdsKey {
		t.Fatalf("waitForQueuedLock answered backend %d, which does not hold the migration key %d", runner, migrationLockKey)
	}

	if err := holder.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the decoy to take things' SHARE UPDATE EXCLUSIVE once the holder rolled back", decoyLocked); err != nil {
		t.Fatal(err)
	}
	if err := decoy.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := testwait.Receive(t, "the migration to apply once the holder and the decoy ended", migrated); err != nil {
		t.Fatalf("migrate once the holder and the decoy ended: %v", err)
	}
}
