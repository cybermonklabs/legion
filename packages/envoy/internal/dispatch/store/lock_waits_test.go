package store

import (
	"context"
	"fmt"
	"math"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testwait"
)

// A wait for a lock wait in this package's tests reads the backend of the call under test alone:
// its pid, read from the one connection the call runs on (singleConnection), or a fact that only
// that call makes (lockWaiter). The tests beside it run in databases of their own, but within a
// test's database another session can queue behind the same lock (a write the test holds, a pass
// the code under test starts), and a wait that counted every waiter would end on it. This package
// cannot import storetest, which imports it, so these are its own forms of storetest's
// SingleConnection and QueuedBehind (docs/testing.md, "A test reads a lock wait from pg_locks").

// lockWaiter names the one backend of a test's database whose lock waits a wait reads, by a fact
// only the call under test makes, where the test cannot give that call a connection of its own.
type lockWaiter struct {
	// name says which backend it is, for a failure.
	name string
	// pids is a select of that backend's pid, and of no other session's.
	pids string
}

// theRunner is the migration runner's backend: the session of the test's database that holds
// migrationLockKey. The runner takes the key, session-level, on the connection it then applies a
// migration on, and keeps it while that migration waits for a lock (inMigrationLockTx,
// applyNonTransactionalMigration); no other session of a test's database takes it.
var theRunner = lockWaiter{
	name: fmt.Sprintf("the runner (the session that holds the migration key %d)", migrationLockKey),
	pids: fmt.Sprintf(`select pid from pg_locks where locktype = 'advisory' and granted
		and database = (select oid from pg_database where datname = current_database())
		and classid = %d and objid = %d and objsubid = 1`, migrationLockKey>>32, migrationLockKey&math.MaxUint32),
}

// theCensus is the census's backend: the session of the test's database whose application_name is
// censusApplicationName, which the census's one connection sets (censusOf) and no other session of
// a test's database does.
var theCensus = lockWaiter{
	name: fmt.Sprintf("the census (application_name %q)", censusApplicationName),
	pids: `select pid from pg_stat_activity where datname = current_database() and application_name = '` + censusApplicationName + `'`,
}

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
