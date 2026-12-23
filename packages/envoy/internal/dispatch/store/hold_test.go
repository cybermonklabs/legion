package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/envoy/poolguard"
)

// heldWaiterName is the application_name of the connections of the pool a held waiter runs on
// (heldStore), by which a sampler on a connection of its own finds that waiter's backend in
// pg_stat_activity without counting its own.
const heldWaiterName = "dispatch-hold-waiter"

// queuedHolderSpan is how long each holder of a queue (queueHolders) keeps its lock once Postgres
// grants it: three holders of it make a wait of between two and three spans, longer than the 5 s a
// transaction is held to (longtx.After), so a transaction that spans the wait cannot be short.
const queuedHolderSpan = 3 * time.Second

// heldStore is a store at the newest schema whose pool's connections name themselves
// heldWaiterName, and the project, issue and owner its rows write: the issue's owner, which no
// other test's lock names in the database of its own.
func heldStore(t *testing.T) (*Store, Owner) {
	t.Helper()
	s := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		config.MaxConns = 4
		config.ConnConfig.RuntimeParams["application_name"] = heldWaiterName
	})
	if _, err := s.Pool.Exec(context.Background(), `
		insert into projects (key, name, default_assignee) values ('HLD', 'Held', 'alice@example.com');
		insert into issues (key, number, project_key, rank, title, created_by) values ('HLD-1', 1, 'HLD', 'a', 'One', '{}')`); err != nil {
		t.Fatalf("seed the owner: %v", err)
	}
	return s, IssueOwner("HLD-1")
}

// connectApart opens one connection of its own to s's database, closed when t ends, that names
// itself apart from the held waiter's pool (heldWaiterName), so a sampler of the waiter counts
// none of the test's own holders.
func connectApart(t *testing.T, s *Store) *pgx.Conn {
	t.Helper()
	config := s.Pool.Config().ConnConfig.Copy()
	config.RuntimeParams["application_name"] = "dispatch-hold-test"
	conn, err := pgx.ConnectConfig(context.Background(), config)
	if err != nil {
		t.Fatalf("connect to the test database: %v", err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	return conn
}

// queueHolders takes lock with args on three connections of their own, each in a transaction it
// keeps for queuedHolderSpan once Postgres grants the lock: the first at once, the second and the
// third queued behind it in that order, each start waiting for the one before it to be granted or
// queued. It returns once both are queued; the test's cleanup waits for the last to commit.
func queueHolders(t *testing.T, s *Store, lock string, args ...any) {
	t.Helper()
	ctx := context.Background()
	done := make(chan struct{})
	var group sync.WaitGroup
	for index := range 3 {
		conn := connectApart(t, s)
		granted := make(chan error, 1)
		group.Go(func() {
			tx, err := conn.Begin(ctx)
			if err != nil {
				granted <- err
				return
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, lock, args...); err != nil {
				granted <- err
				return
			}
			granted <- nil
			select {
			case <-time.After(queuedHolderSpan):
			case <-t.Context().Done():
				return
			}
			if err := tx.Commit(ctx); err != nil {
				t.Errorf("commit holder %d: %v", index+1, err)
			}
		})
		if index == 0 {
			if err := testwait.Receive(t, "the first holder's lock", granted); err != nil {
				t.Fatalf("take the first holder's lock: %v", err)
			}
			continue
		}
		pid := conn.PgConn().PID()
		testwait.Until(t, fmt.Sprintf("holder %d to queue on the lock", index+1), func() (bool, bool) {
			waits := backendWaits(t, s, pid)
			return waits, waits
		})
	}
	go func() {
		group.Wait()
		close(done)
	}()
	t.Cleanup(func() { testwait.Receive(t, "the queued holders to commit", done) })
}

// backendWaits reports whether the backend pid of s's database waits on a lock.
func backendWaits(t *testing.T, s *Store, pid uint32) bool {
	t.Helper()
	var waits bool
	if err := s.Pool.QueryRow(context.Background(), `
		select exists (select from pg_stat_activity
			where datname = current_database() and pid = $1 and `+lockwaittest.Waiting+`)`, pid).Scan(&waits); err != nil {
		t.Fatalf("read whether backend %d waits: %v", pid, err)
	}
	return waits
}

// transactionSamples is what a sampler of the held waiter's backends (sampleWaiter) saw: the
// longest a transaction of theirs had been open while it ran a hold's wait, and while it ran
// anything else, whether it saw a hold's wait at all, and the first error a read of them met.
type transactionSamples struct {
	longestTry, longestOther time.Duration
	sawTry                   bool
	waiting                  []heldLockIdentity
	reads                    int
	err                      error
}

// sampleWaiter reads, every 50 ms on a connection of its own, how long each transaction of a
// backend named heldWaiterName has been open (clock_timestamp() - xact_start), until stop runs,
// which answers the longest it saw while the backend ran a hold's wait (a statement naming
// owner_lock_hold, or a room's session lock) and while it ran anything else, and fails t where a
// read failed. A test that ends before it calls stop has its cleanup stop the sampler.
func sampleWaiter(t *testing.T, s *Store) (stop func() transactionSamples) {
	t.Helper()
	ctx := context.Background()
	conn := connectApart(t, s)
	quit := make(chan struct{})
	ended := make(chan transactionSamples, 1)
	started := make(chan struct{})
	go func() {
		var samples transactionSamples
		ticker := time.NewTicker(50 * time.Millisecond)
		defer ticker.Stop()
		for {
			if err := samples.read(ctx, conn); err != nil && samples.err == nil {
				samples.err = err
			}
			if samples.reads == 1 {
				close(started)
			}
			select {
			case <-quit:
				ended <- samples
				return
			case <-ticker.C:
			}
		}
	}()
	testwait.Receive(t, "the first sample before any holder takes its lock", started)
	stop = sync.OnceValue(func() transactionSamples {
		close(quit)
		samples := testwait.Receive(t, "the sampler to stop", ended)
		if samples.err != nil {
			t.Errorf("sample the held waiter's transactions: %v", samples.err)
		}
		return samples
	})
	t.Cleanup(func() { stop() })
	return stop
}

// read takes one sample of the held waiter's backends through conn into samples.
func (samples *transactionSamples) read(ctx context.Context, conn *pgx.Conn) error {
	samples.reads++
	rows, err := conn.Query(ctx, `
		select query, clock_timestamp() - xact_start from pg_stat_activity
		where datname = current_database() and application_name = $1 and xact_start is not null`, heldWaiterName)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var query string
		var age time.Duration
		if err := rows.Scan(&query, &age); err != nil {
			return err
		}
		if strings.Contains(query, "owner_lock_hold") || strings.Contains(query, "pg_advisory_lock(hashtext") {
			samples.sawTry = true
			samples.longestTry = max(samples.longestTry, age)
		} else {
			samples.longestOther = max(samples.longestOther, age)
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	rows.Close()
	locks, err := conn.Query(ctx, `
		select l.pid, l.virtualtransaction, concat_ws('/', l.classid, l.objid, l.objsubid)
		from pg_locks l join pg_stat_activity a on a.pid = l.pid
		where a.datname = current_database() and a.application_name = $1
		  and l.database = (select oid from pg_database where datname = current_database())
		  and l.locktype = 'advisory' and not l.granted`, heldWaiterName)
	if err != nil {
		return err
	}
	defer locks.Close()
	for locks.Next() {
		var lock heldLockIdentity
		if err := locks.Scan(&lock.pid, &lock.vxid, &lock.key); err != nil {
			return err
		}
		if !slices.Contains(samples.waiting, lock) {
			samples.waiting = append(samples.waiting, lock)
		}
	}
	return locks.Err()
}

// heldLockIdentity identifies a lock's backend, virtualtransaction and advisory key.
type heldLockIdentity struct {
	pid       uint32
	vxid, key string
}

// heldWriteIdentity reads the locks of the update already made by tx, before its commit.
// Reading synchronously here cannot miss a short write: ROW EXCLUSIVE remains granted until
// the commit. The advisory key must be granted in that same backend and virtualtransaction.
func heldWriteIdentity(t *testing.T, ctx context.Context, tx pgx.Tx, owner Owner) heldLockIdentity {
	t.Helper()
	var write heldLockIdentity
	if err := tx.QueryRow(ctx, `
		select w.pid, w.virtualtransaction, concat_ws('/', k.classid, k.objid, k.objsubid)
		from pg_locks w join pg_locks k
		  on k.pid = w.pid and k.virtualtransaction = w.virtualtransaction and k.database = w.database
		where w.pid = pg_backend_pid() and w.locktype = 'relation'
		  and w.relation = 'issues'::regclass and w.mode = 'RowExclusiveLock' and w.granted
		  and w.database = (select oid from pg_database where datname = current_database())
		  and k.locktype = 'advisory' and k.granted
		  and k.classid = $1::oid and k.objid = hashtext($2)::oid and k.objsubid = 2
	`, OwnerLockNamespace, owner.LockKey()).Scan(&write.pid, &write.vxid, &write.key); err != nil {
		t.Fatalf("read the protected update's relation lock and granted owner key: %v", err)
	}
	return write
}

// separateWrite refuses a missing wait, another backend's write, and a write in a waiting
// virtualtransaction. The caller must obtain write from its own update before committing it.
func (samples transactionSamples) separateWrite(write heldLockIdentity) error {
	if write.pid == 0 || write.vxid == "" || write.key == "" {
		return errors.New("no protected write identity")
	}
	found := false
	for _, wait := range samples.waiting {
		if wait.pid != write.pid || wait.key != write.key {
			continue
		}
		found = true
		if wait.vxid == write.vxid {
			return fmt.Errorf("backend %d waited and wrote under key %s in virtualtransaction %s", write.pid, write.key, write.vxid)
		}
	}
	if !found {
		return fmt.Errorf("no waiting request of backend %d under key %s among %+v", write.pid, write.key, samples.waiting)
	}
	return nil
}

func TestTheHeldQueueIdentityCheckRejectsAnUnrelatedOrSharedTransaction(t *testing.T) {
	t.Parallel()
	wait := heldLockIdentity{pid: 17, vxid: "4/12", key: "1/2/2"}
	samples := transactionSamples{waiting: []heldLockIdentity{wait}}
	for _, row := range []struct {
		name  string
		write heldLockIdentity
	}{
		{"no write", heldLockIdentity{}},
		{"the waiting transaction", wait},
		{"another backend", heldLockIdentity{pid: 18, vxid: "5/13", key: wait.key}},
		{"another key", heldLockIdentity{pid: wait.pid, vxid: "4/13", key: "1/3/2"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			if err := samples.separateWrite(row.write); err == nil {
				t.Fatalf("accepted %+v against waiting request %+v", row.write, wait)
			}
		})
	}
	if err := samples.separateWrite(heldLockIdentity{pid: wait.pid, vxid: "4/13", key: wait.key}); err != nil {
		t.Fatalf("refused the same backend's separate protected transaction: %v", err)
	}
}

// transactionAge is how long tx has been open, read off its own backend's xact_start.
func transactionAge(t *testing.T, ctx context.Context, tx pgx.Tx) time.Duration {
	t.Helper()
	var age time.Duration
	if err := tx.QueryRow(ctx, `
		select clock_timestamp() - xact_start from pg_stat_activity where pid = pg_backend_pid()`).Scan(&age); err != nil {
		t.Fatalf("read the transaction's age: %v", err)
	}
	return age
}

// advisoryLocksOf counts the advisory locks backend pid holds or waits for in s's database.
func advisoryLocksOf(t *testing.T, s *Store, pid uint32) int {
	t.Helper()
	var locks int
	if err := s.Pool.QueryRow(context.Background(), `
		select count(*) from pg_locks
		where locktype = 'advisory' and pid = $1
		  and database = (select oid from pg_database where datname = current_database())`, pid).Scan(&locks); err != nil {
		t.Fatalf("read backend %d's advisory locks: %v", pid, err)
	}
	return locks
}

// advisoryLocksBesides counts the advisory locks of s's database that a backend other than those
// of pids holds or waits for, and the test's own reading backend.
func advisoryLocksBesides(t *testing.T, s *Store, pids ...uint32) int {
	t.Helper()
	others := make([]int64, 0, len(pids))
	for _, pid := range pids {
		others = append(others, int64(pid))
	}
	var locks int
	if err := s.Pool.QueryRow(context.Background(), `
		select count(*) from pg_locks
		where locktype = 'advisory' and pid <> pg_backend_pid() and not (pid = any($1::int[]))
		  and database = (select oid from pg_database where datname = current_database())`, others).Scan(&locks); err != nil {
		t.Fatalf("read the database's advisory locks: %v", err)
	}
	return locks
}

// TestAHeldOwnerWaitsBehindAQueueOutsideItsTransaction holds that a transaction that holds its
// owner before it begins (Pool.BeginHolding) waits behind three queued holders of that owner with
// no transaction of its own open past a try: it commits, each try's implicit transaction was open
// under SessionLockTry and a margin, the transaction itself under 1 s from BEGIN to its commit,
// and afterwards its backend holds no advisory lock and its context no hold mark.
func TestAHeldOwnerWaitsBehindAQueueOutsideItsTransaction(t *testing.T) {
	// Not parallel: it holds the waiter's transactions to wall-clock bounds (2.25 s a try, 1 s
	// the transaction) over a wait of about 9 s, which the package's parallel tests would share
	// the machine with.
	s, owner := heldStore(t)
	ctx := poolguard.WithTransactionTracking(context.Background())
	stop := sampleWaiter(t, s)
	queueHolders(t, s, ownerLock, OwnerLockNamespace, owner.LockKey())

	started := time.Now()
	tx, err := s.Pool.BeginHolding(ctx, pgx.TxOptions{}, HoldOwners(owner))
	if err != nil {
		stop()
		t.Fatalf("begin holding the owner: %v", err)
	}
	waited := time.Since(started)
	defer tx.Rollback(ctx)
	pid := tx.Conn().PgConn().PID()
	if err := LockOwner(ctx, tx, owner); err != nil {
		t.Fatalf("lock the held owner: %v", err)
	}
	if _, err := tx.Exec(ctx, `update issues set title = 'Held' where key = $1`, owner.Key); err != nil {
		t.Fatalf("write under the held owner: %v", err)
	}
	write := heldWriteIdentity(t, ctx, tx, owner)
	age := transactionAge(t, ctx, tx)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the held transaction: %v", err)
	}
	samples := stop()
	t.Logf("pg_locks: %d samples; waiting requests %+v; the committed update's locks %+v", samples.reads, samples.waiting, write)
	if err := samples.separateWrite(write); err != nil {
		t.Error(err)
	}
	var title string
	if err := s.Pool.QueryRow(ctx, `select title from issues where key = $1`, owner.Key).Scan(&title); err != nil {
		t.Fatalf("read back the protected update: %v", err)
	}
	if title != "Held" {
		t.Errorf("the committed title is %q, want Held", title)
	}
	t.Logf("waited %v outside the transaction; longest try open %v; transaction open %v before its commit (longest sampled %v)",
		waited, samples.longestTry, age, samples.longestOther)

	if waited < 2*queuedHolderSpan {
		t.Errorf("BeginHolding waited %v, want at least %v behind the queue", waited, 2*queuedHolderSpan)
	}
	if !samples.sawTry {
		t.Errorf("the sampler saw no hold try of the waiter")
	}
	if bound := SessionLockTry + 250*time.Millisecond; samples.longestTry >= bound {
		t.Errorf("a hold try's transaction was open %v, want under %v", samples.longestTry, bound)
	}
	if age >= time.Second || samples.longestOther >= time.Second {
		t.Errorf("the held transaction was open %v before its commit (longest sampled %v), want under 1s", age, samples.longestOther)
	}
	if locks := advisoryLocksOf(t, s, pid); locks != 0 {
		t.Errorf("the waiter's backend holds %d advisory locks after its commit, want 0", locks)
	}
	if poolguard.HoldsPooledConnection(ctx) {
		t.Errorf("the waiter's context still holds its hold mark after the commit")
	}
}

// TestAnOwnerLockBehindTheSameQueueInsideItsTransactionKeepsItOpen is the negative control of
// TestAHeldOwnerWaitsBehindAQueueOutsideItsTransaction: the same queue, with the owner taken inside
// the transaction (Pool.Begin and LockOwner), keeps that transaction open past the 5 s a
// transaction is held to.
func TestAnOwnerLockBehindTheSameQueueInsideItsTransactionKeepsItOpen(t *testing.T) {
	// Not parallel: it reads how long a transaction stayed open over a wait of about 9 s behind
	// holders that each hold their lock for a wall-clock span.
	s, owner := heldStore(t)
	ctx := poolguard.WithTransactionTracking(context.Background())
	queueHolders(t, s, ownerLock, OwnerLockNamespace, owner.LockKey())

	tx, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin: %v", err)
	}
	defer tx.Rollback(ctx)
	if err := LockOwner(ctx, tx, owner); err != nil {
		t.Fatalf("lock the owner: %v", err)
	}
	if age := transactionAge(t, ctx, tx); age <= 5*time.Second {
		t.Errorf("the transaction that waited inside was open %v once it held the owner, want over 5s", age)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
}

// TestEveryWayAHeldTransactionEndsLeavesNoLockAndGivesItsConnectionBack holds the release of a
// hold on each way it ends: a context that ends while a try waits, a context that ends inside the
// transaction, a transaction idle 4.5 s before its commit, a BeforeCommit step that fails, a commit
// followed by the caller's deferred rollback, and a check that finds the hold stale. Each leaves no
// advisory lock in the database but the holder's, the pool's acquired connections as they were,
// and the context with no hold mark.
func TestEveryWayAHeldTransactionEndsLeavesNoLockAndGivesItsConnectionBack(t *testing.T) {
	t.Parallel()
	s, owner := heldStore(t)
	acquired := s.Pool.Stat().AcquiredConns()

	t.Run("a context ended while a try waits", func(t *testing.T) {
		ctx := context.Background()
		holder := connectApart(t, s)
		held, err := holder.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the holder: %v", err)
		}
		defer held.Rollback(ctx)
		if _, err := held.Exec(ctx, ownerLock, OwnerLockNamespace, owner.LockKey()); err != nil {
			t.Fatalf("hold the owner: %v", err)
		}
		waiting, cancel := context.WithCancel(poolguard.WithTransactionTracking(ctx))
		defer cancel()
		answered := make(chan error, 1)
		go func() {
			tx, err := s.Pool.BeginHolding(waiting, pgx.TxOptions{}, HoldOwners(owner))
			if err == nil {
				_ = tx.Rollback(ctx)
			}
			answered <- err
		}()
		testwait.Until(t, "the hold to wait behind the holder", func() (int, bool) {
			waiters := 0
			if err := s.Pool.QueryRow(ctx, `
				select count(*) from pg_stat_activity
				where datname = current_database() and application_name = $1 and query like '%owner_lock_hold%' and `+lockwaittest.Waiting,
				heldWaiterName).Scan(&waiters); err != nil {
				t.Fatalf("read the hold's wait: %v", err)
			}
			return waiters, waiters == 1
		})
		cancel()
		if err := testwait.Receive(t, "the cancelled hold to answer", answered); !errors.Is(err, context.Canceled) {
			t.Errorf("the cancelled hold answered %v, want context.Canceled", err)
		}
		settledHolds(t, s, waiting, acquired, holder.PgConn().PID())
	})

	t.Run("a context ended inside the transaction", func(t *testing.T) {
		ctx, cancel := context.WithCancel(poolguard.WithTransactionTracking(context.Background()))
		tx, err := s.Pool.BeginHolding(ctx, pgx.TxOptions{}, HoldOwners(owner))
		if err != nil {
			t.Fatalf("begin holding: %v", err)
		}
		cancel()
		if _, err := tx.Exec(ctx, `select 1`); err == nil {
			t.Errorf("a statement under the ended context answered no error")
		}
		_ = tx.Rollback(context.Background())
		settledHolds(t, s, ctx, acquired)
	})

	t.Run("a transaction idle 4.5s before its commit", func(t *testing.T) {
		ctx := poolguard.WithTransactionTracking(context.Background())
		tx, err := s.Pool.BeginHolding(ctx, pgx.TxOptions{}, HoldOwners(owner))
		if err != nil {
			t.Fatalf("begin holding: %v", err)
		}
		defer tx.Rollback(ctx)
		testwait.Span(t, 4500*time.Millisecond, "the transaction stays idle this long before it locks and commits, the stimulus the hold is measured against; nothing of the hold shows the idle has lasted it")
		if err := LockOwner(ctx, tx, owner); err != nil {
			t.Fatalf("lock the held owner after the idle: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit after the idle: %v", err)
		}
		settledHolds(t, s, ctx, acquired)
	})

	t.Run("a BeforeCommit step that fails", func(t *testing.T) {
		refused := errors.New("the step refused the commit")
		ctx := WithBeforeCommit(poolguard.WithTransactionTracking(context.Background()), func(context.Context, pgx.Tx) error { return refused })
		tx, err := s.Pool.BeginHolding(ctx, pgx.TxOptions{}, HoldOwners(owner))
		if err != nil {
			t.Fatalf("begin holding: %v", err)
		}
		defer tx.Rollback(ctx)
		if err := LockOwner(ctx, tx, owner); err != nil {
			t.Fatalf("lock the held owner: %v", err)
		}
		if err := tx.Commit(ctx); !errors.Is(err, refused) {
			t.Errorf("commit answered %v, want the step's refusal", err)
		}
		settledHolds(t, s, ctx, acquired)
	})

	t.Run("a commit and then the deferred rollback", func(t *testing.T) {
		ctx := poolguard.WithTransactionTracking(context.Background())
		tx, err := s.Pool.BeginHolding(ctx, pgx.TxOptions{}, HoldOwners(owner))
		if err != nil {
			t.Fatalf("begin holding: %v", err)
		}
		// Ends the transaction where a step below fails first; after the commit and the rollback
		// the subtest makes itself it answers pgx.ErrTxClosed and does nothing.
		defer tx.Rollback(ctx)
		if err := LockOwner(ctx, tx, owner); err != nil {
			t.Fatalf("lock the held owner: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit: %v", err)
		}
		if err := tx.Rollback(ctx); !errors.Is(err, pgx.ErrTxClosed) {
			t.Errorf("the rollback after the commit answered %v, want pgx.ErrTxClosed", err)
		}
		settledHolds(t, s, ctx, acquired)
	})

	t.Run("a check that finds the hold stale", func(t *testing.T) {
		ctx := poolguard.WithTransactionTracking(context.Background())
		checked := false
		_, err := s.Pool.BeginHolding(ctx, pgx.TxOptions{}, HoldOwners(owner).Then(func(ctx context.Context, q Queryer) error {
			checked = true
			if poolguard.HoldsPooledConnection(ctx) == false {
				t.Errorf("the check ran under no hold mark")
			}
			return ErrHoldStale
		}))
		if !errors.Is(err, ErrHoldStale) || !checked {
			t.Errorf("the stale hold answered %v (checked %t), want ErrHoldStale", err, checked)
		}
		settledHolds(t, s, ctx, acquired)
	})
}

// Each hold key spells its three statements, its name and its arguments exactly as its lock's
// helper inside a transaction spells the lock, each written out here in full.
func TestEveryHoldKeySpellsItsLockInFull(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		got, want AdvisoryKey
	}{
		{RoomKey("room-1"), AdvisoryKey{
			What:    "document room room-1",
			Session: `select pg_advisory_lock(hashtext($1))`,
			Xact:    `select pg_advisory_xact_lock(hashtext($1))`,
			Unlock:  `select pg_advisory_unlock(hashtext($1))`,
			Args:    []any{"room-1"},
		}},
		{ProjectArtifactsKey("HLD"), AdvisoryKey{
			What:    "project documents HLD",
			Session: `select pg_advisory_lock(hashtext('project-artifacts:' || $1))`,
			Xact:    `select pg_advisory_xact_lock(hashtext('project-artifacts:' || $1))`,
			Unlock:  `select pg_advisory_unlock(hashtext('project-artifacts:' || $1))`,
			Args:    []any{"HLD"},
		}},
		{AgentArtifactsKey("ses_held"), AdvisoryKey{
			What:    "agent documents ses_held",
			Session: `select pg_advisory_lock(hashtext('agent-artifacts:' || $1))`,
			Xact:    `select pg_advisory_xact_lock(hashtext('agent-artifacts:' || $1))`,
			Unlock:  `select pg_advisory_unlock(hashtext('agent-artifacts:' || $1))`,
			Args:    []any{"ses_held"},
		}},
		{IssueRankKey("HLD"), AdvisoryKey{
			What:    "rank allocation of project HLD",
			Session: `select pg_advisory_lock(hashtext('issue-rank:' || $1))`,
			Xact:    `select pg_advisory_xact_lock(hashtext('issue-rank:' || $1))`,
			Unlock:  `select pg_advisory_unlock(hashtext('issue-rank:' || $1))`,
			Args:    []any{"HLD"},
		}},
		{ProjectDependenciesKey("HLD"), AdvisoryKey{
			What:    "issue dependencies of project HLD",
			Session: `select pg_advisory_lock(hashtext('dispatch-issue-dependencies'), hashtext($1))`,
			Xact:    `select pg_advisory_xact_lock(hashtext('dispatch-issue-dependencies'), hashtext($1))`,
			Unlock:  `select pg_advisory_unlock(hashtext('dispatch-issue-dependencies'), hashtext($1))`,
			Args:    []any{"HLD"},
		}},
		{DeploymentDependenciesKey(), AdvisoryKey{
			What:    "issue dependencies of the deployment",
			Session: `select pg_advisory_lock(hashtext('dispatch-issue-dependencies-deployment'), 0)`,
			Xact:    `select pg_advisory_xact_lock(hashtext('dispatch-issue-dependencies-deployment'), 0)`,
			Unlock:  `select pg_advisory_unlock(hashtext('dispatch-issue-dependencies-deployment'), 0)`,
		}},
		{GitHubSnippetCacheKey(), AdvisoryKey{
			What:    "the GitHub snippet cache",
			Session: `select pg_advisory_lock(hashtext('dispatch-github-snippet-cache'), 0)`,
			Xact:    `select pg_advisory_xact_lock(hashtext('dispatch-github-snippet-cache'), 0)`,
			Unlock:  `select pg_advisory_unlock(hashtext('dispatch-github-snippet-cache'), 0)`,
		}},
		{PersonMarksKey("alice@example.com", false), AdvisoryKey{
			What:    "marks of alice@example.com",
			Session: `select pg_advisory_lock($1, hashtext($2::text))`,
			Xact:    `select pg_advisory_xact_lock($1, hashtext($2::text))`,
			Unlock:  `select pg_advisory_unlock($1, hashtext($2::text))`,
			Args:    []any{PersonMarksLockNamespace, "alice@example.com"},
		}},
		{PersonMarksKey("alice@example.com", true), AdvisoryKey{
			What:    "marks of alice@example.com for share",
			Session: `select pg_advisory_lock_shared($1, hashtext($2::text))`,
			Xact:    `select pg_advisory_xact_lock_shared($1, hashtext($2::text))`,
			Unlock:  `select pg_advisory_unlock_shared($1, hashtext($2::text))`,
			Args:    []any{PersonMarksLockNamespace, "alice@example.com"},
		}},
		{MeaningVectorOwnerKey("comment_block", "comment/c1#b2"), AdvisoryKey{
			What:    "meaning vector owner comment_block/comment/c1",
			Session: `select pg_advisory_lock_shared(hashtextextended('meaning_vectors:' || $1::text || '/' || split_part($2::text, '#', 1), 0))`,
			Xact:    `select pg_advisory_xact_lock_shared(hashtextextended('meaning_vectors:' || $1::text || '/' || split_part($2::text, '#', 1), 0))`,
			Unlock:  `select pg_advisory_unlock_shared(hashtextextended('meaning_vectors:' || $1::text || '/' || split_part($2::text, '#', 1), 0))`,
			Args:    []any{"comment_block", "comment/c1#b2"},
		}},
	} {
		if !reflect.DeepEqual(c.got, c.want) {
			t.Errorf("%s: got %#v, want %#v", c.want.What, c.got, c.want)
		}
	}
}

// TestEveryHoldKeyIsTheLockItsTransactionTakes holds that each key a hold can take is the lock its
// transaction then asks for: held at session level on one connection while another session queues
// on it, the key's transaction-level statement in a transaction of the holding session is granted
// under a lock_timeout of 50 ms, as only a lock the session already holds is, and its unlock answers
// true and leaves the transaction's lock in place, so the queued session waits on until the
// transaction ends. For the owner locks the transaction's statement is the owner lock's own
// (LockOwner, LockOwners, LockOwnersShared), behind a hold BeginHolding made.
func TestEveryHoldKeyIsTheLockItsTransactionTakes(t *testing.T) {
	t.Parallel()
	s, _ := heldStore(t)
	ctx := context.Background()

	for name, key := range map[string]AdvisoryKey{
		"a document room":                     RoomKey("6f9f1a2e-0d4b-4f53-9a5e-2f3f7c1b9d10"),
		"a project's documents":               ProjectArtifactsKey("HLD"),
		"an agent's documents":                AgentArtifactsKey("ses_held"),
		"a project's rank allocation":         IssueRankKey("HLD"),
		"a project's issue dependencies":      ProjectDependenciesKey("HLD"),
		"the deployment's issue dependencies": DeploymentDependenciesKey(),
		"the GitHub snippet cache":            GitHubSnippetCacheKey(),
		"a person's marks":                    PersonMarksKey("alice@example.com", false),
		"a person's marks shared":             PersonMarksKey("alice@example.com", true),
		"a meaning vector owner":              MeaningVectorOwnerKey("issue", "HLD-1"),
	} {
		t.Run(name, func(t *testing.T) {
			holder := connectForTest(t, ctx, s)
			if _, err := holder.Exec(ctx, key.Session, key.Args...); err != nil {
				t.Fatalf("hold %s at session level: %v", key.What, err)
			}
			waiter := connectForTest(t, ctx, s)
			waiting := make(chan error, 1)
			go func() {
				// An exclusive request of the same key queues behind a shared hold as behind an
				// exclusive one.
				exclusive := strings.NewReplacer("_lock_shared(", "_lock(").Replace(key.Xact)
				tx, err := waiter.Begin(ctx)
				if err == nil {
					_, err = tx.Exec(ctx, exclusive, key.Args...)
					_ = tx.Rollback(ctx)
				}
				waiting <- err
			}()
			pid := waiter.PgConn().PID()
			testwait.Until(t, "the other session to queue on the key", func() (bool, bool) {
				waits := backendWaits(t, s, pid)
				return waits, waits
			})
			tx, err := holder.Begin(ctx)
			if err != nil {
				t.Fatalf("begin on the holding session: %v", err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, `set local lock_timeout = '50ms'`); err != nil {
				t.Fatalf("bound the transaction's lock wait: %v", err)
			}
			if _, err := tx.Exec(ctx, key.Xact, key.Args...); err != nil {
				t.Fatalf("take %s in the holding session's transaction: %v", key.What, err)
			}
			var freed bool
			if err := tx.QueryRow(ctx, key.Unlock, key.Args...).Scan(&freed); err != nil || !freed {
				t.Fatalf("give back the session hold of %s: freed %t, %v", key.What, freed, err)
			}
			if !backendWaits(t, s, pid) {
				t.Errorf("the queued session stopped waiting once the session hold was given back: the unlock gave back the transaction's lock too")
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatalf("commit the holding session's transaction: %v", err)
			}
			if err := testwait.Receive(t, "the queued session to take the key", waiting); err != nil {
				t.Errorf("the queued session's lock: %v", err)
			}
		})
	}

	owners := []Owner{IssueOwner("HLD-1"), IssueOwner("HLD-2"), ProjectOwner("HLD"), ArtifactOwner("6f9f1a2e-0d4b-4f53-9a5e-2f3f7c1b9d10")}
	for _, shape := range []struct {
		name   string
		step   HoldStep
		lock   func(context.Context, pgx.Tx) error
		owners []Owner
	}{
		{"one owner", HoldOwners(owners[0]), func(ctx context.Context, tx pgx.Tx) error { return LockOwner(ctx, tx, owners[0]) }, owners[:1]},
		{"several owners", HoldOwners(owners...), func(ctx context.Context, tx pgx.Tx) error { return LockOwners(ctx, tx, owners...) }, owners},
		{"one owner shared", HoldOwnersShared(owners[0]), func(ctx context.Context, tx pgx.Tx) error { return LockOwnersShared(ctx, tx, owners[0]) }, owners[:1]},
		{"several owners shared", HoldOwnersShared(owners...), func(ctx context.Context, tx pgx.Tx) error { return LockOwnersShared(ctx, tx, owners...) }, owners},
	} {
		t.Run(shape.name, func(t *testing.T) {
			waiters := make([]uint32, 0, len(shape.owners))
			waited := make(chan error, len(shape.owners))
			queue := func(ctx context.Context, _ Queryer) error {
				for _, owner := range shape.owners {
					waiter := connectForTest(t, ctx, s)
					waiters = append(waiters, waiter.PgConn().PID())
					go func() {
						tx, err := waiter.Begin(ctx)
						if err == nil {
							_, err = tx.Exec(ctx, ownerLock, OwnerLockNamespace, owner.LockKey())
							_ = tx.Rollback(ctx)
						}
						waited <- err
					}()
				}
				testwait.Until(t, "a session to queue on each held owner", func() (int, bool) {
					queued := 0
					for _, pid := range waiters {
						if backendWaits(t, s, pid) {
							queued++
						}
					}
					return queued, queued == len(waiters)
				})
				return nil
			}
			held := poolguard.WithTransactionTracking(ctx)
			tx, err := s.Pool.BeginHolding(held, pgx.TxOptions{}, shape.step.Then(queue))
			if err != nil {
				t.Fatalf("begin holding: %v", err)
			}
			defer tx.Rollback(held)
			if _, err := tx.Exec(held, `set local lock_timeout = '50ms'`); err != nil {
				t.Fatalf("bound the transaction's lock wait: %v", err)
			}
			if err := shape.lock(held, tx); err != nil {
				t.Fatalf("the transaction's own owner lock, behind queued sessions: %v", err)
			}
			for _, pid := range waiters {
				if !backendWaits(t, s, pid) {
					t.Errorf("backend %d stopped waiting while the held transaction is open", pid)
				}
			}
			if err := tx.Commit(held); err != nil {
				t.Fatalf("commit: %v", err)
			}
			for range shape.owners {
				if err := testwait.Receive(t, "a queued session to take its owner", waited); err != nil {
					t.Errorf("a queued session's owner lock: %v", err)
				}
			}
		})
	}
}

// TestAHeldTransactionRefusesAnOwnerLockItsHoldIsNoPrefixOf holds the hold's runtime guard
// (heldOwners.admit): inside a held transaction an owner lock that names an owner the hold does not
// cover, hashed below the one it does, beside it, is refused with ErrHoldIncomplete rather than
// waited for, and so is an owner lock that comes before the hold's own owner is asked for, and an
// exclusive lock of an owner held shared; the owner lock the hold took, and a later one once it has
// been asked for, are not.
func TestAHeldTransactionRefusesAnOwnerLockItsHoldIsNoPrefixOf(t *testing.T) {
	t.Parallel()
	s, _ := heldStore(t)
	ctx := context.Background()
	// low and high: two issue owners whose lock keys hash in that order, as owner_lock takes them.
	var low, high string
	if err := s.Pool.QueryRow(ctx, `
		select (array_agg(k order by h))[1], (array_agg(k order by h desc))[1]
		from (select k, hashtext('issue:' || k) as h from unnest(array['HLD-1', 'HLD-2', 'HLD-3', 'HLD-4']) k) c`).Scan(&low, &high); err != nil {
		t.Fatalf("order two owners by their lock's hash: %v", err)
	}
	lower, higher := IssueOwner(low), IssueOwner(high)
	begin := func(t *testing.T, steps ...HoldStep) (context.Context, pgx.Tx) {
		t.Helper()
		held := poolguard.WithTransactionTracking(ctx)
		tx, err := s.Pool.BeginHolding(held, pgx.TxOptions{}, steps...)
		if err != nil {
			t.Fatalf("begin holding: %v", err)
		}
		t.Cleanup(func() { _ = tx.Rollback(held) })
		return held, tx
	}
	refused := func(t *testing.T, err error, what string) {
		t.Helper()
		if !errors.Is(err, ErrHoldIncomplete) {
			t.Errorf("%s answered %v, want ErrHoldIncomplete", what, err)
		}
	}

	t.Run("a lower-hashed owner the hold does not cover", func(t *testing.T) {
		held, tx := begin(t, HoldOwners(higher))
		refused(t, LockOwners(held, tx, lower, higher), "the call of both owners")
	})
	t.Run("an owner before the hold's own", func(t *testing.T) {
		held, tx := begin(t, HoldOwners(lower))
		refused(t, LockOwner(held, tx, higher), "the lock of an owner the hold does not cover")
	})
	t.Run("an owner held shared asked for exclusive", func(t *testing.T) {
		held, tx := begin(t, HoldOwnersShared(lower))
		refused(t, LockOwner(held, tx, lower), "the exclusive lock")
	})
	t.Run("an owner held shared by one step and exclusive by a later one", func(t *testing.T) {
		held := poolguard.WithTransactionTracking(ctx)
		_, err := s.Pool.BeginHolding(held, pgx.TxOptions{}, HoldOwnersShared(lower), HoldOwners(lower))
		refused(t, err, "the hold")
		if poolguard.HoldsPooledConnection(held) {
			t.Errorf("the refused hold left its mark")
		}
	})
	t.Run("the hold's own owners and a later call", func(t *testing.T) {
		held, tx := begin(t, HoldOwners(lower, higher))
		if err := LockOwners(held, tx, higher, lower); err != nil {
			t.Fatalf("the hold's own call: %v", err)
		}
		if err := LockOwner(held, tx, ProjectOwner("HLD")); err != nil {
			t.Fatalf("a later call: %v", err)
		}
		if err := LockOwners(held, tx, lower, IssueOwner("HLD-9")); err != nil {
			t.Fatalf("a later call beside an owner already asked for: %v", err)
		}
		if err := tx.Commit(held); err != nil {
			t.Fatalf("commit: %v", err)
		}
	})
	t.Run("a shared owner held exclusive", func(t *testing.T) {
		held, tx := begin(t, HoldOwners(lower))
		if err := LockOwnersShared(held, tx, lower); err != nil {
			t.Fatalf("the shared lock of an owner held exclusive: %v", err)
		}
	})
}

// TestAWorkerBesideAHeldTransactionLocksAsItsOwnCaller holds that what a held transaction keeps on
// its caller's mark (heldState: its hold's owners) is that mark's alone. A worker started beside it
// (poolguard.ForConcurrentWorker, a fresh mark) locks an owner the hold does not cover in a plain
// transaction of its own, which the hold's guard would refuse (ErrHoldIncomplete) were the hold's
// owners the worker's too.
func TestAWorkerBesideAHeldTransactionLocksAsItsOwnCaller(t *testing.T) {
	t.Parallel()
	s, owner := heldStore(t)
	starter := poolguard.WithTransactionTracking(context.Background())
	worker := poolguard.ForConcurrentWorker(starter)
	held, err := s.Pool.BeginHolding(starter, pgx.TxOptions{}, HoldOwners(owner))
	if err != nil {
		t.Fatalf("begin holding the owner: %v", err)
	}
	defer held.Rollback(starter)
	if state := trackedBy(starter); state == nil || state.owners.Load() == nil {
		t.Fatal("the held transaction's own mark keeps no held owners")
	}

	tx, err := s.Pool.Begin(worker)
	if err != nil {
		t.Fatalf("the worker's transaction beside the held one: %v", err)
	}
	defer tx.Rollback(worker)
	if err := LockOwner(worker, tx, IssueOwner("HLD-2")); err != nil {
		t.Errorf("the worker's lock of an owner its starter's hold does not cover: %v, want it granted", err)
	}
	if err := tx.Commit(worker); err != nil {
		t.Fatalf("commit the worker's transaction: %v", err)
	}
}

// TestHeldAndUnheldWritersOfOneOwnerSetNeverDeadlock runs 200 writers, four at a time: writers
// that hold two owners before they begin and then take a third (BeginHolding, LockOwners,
// LockOwner), beside writers that take the same owners inside their transaction in the same calls,
// and writers that hold one of the two, b, and then take the third: the hold adds no edge a cycle
// could close through, so no writer ends in a deadlock (SQLSTATE 40P01).
func TestHeldAndUnheldWritersOfOneOwnerSetNeverDeadlock(t *testing.T) {
	t.Parallel()
	s, _ := heldStore(t)
	a, b, c := IssueOwner("HLD-1"), IssueOwner("HLD-2"), ProjectOwner("HLD")
	writers := []func(ctx context.Context) error{
		func(ctx context.Context) error {
			tx, err := s.Pool.BeginHolding(ctx, pgx.TxOptions{}, HoldOwners(a, b))
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			if err := LockOwners(ctx, tx, a, b); err != nil {
				return err
			}
			if err := LockOwner(ctx, tx, c); err != nil {
				return err
			}
			return tx.Commit(ctx)
		},
		func(ctx context.Context) error {
			tx, err := s.Pool.Begin(ctx)
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			if err := LockOwners(ctx, tx, b, a); err != nil {
				return err
			}
			if err := LockOwner(ctx, tx, c); err != nil {
				return err
			}
			return tx.Commit(ctx)
		},
		func(ctx context.Context) error {
			tx, err := s.Pool.BeginHolding(ctx, pgx.TxOptions{}, HoldOwners(b))
			if err != nil {
				return err
			}
			defer tx.Rollback(ctx)
			if err := LockOwner(ctx, tx, b); err != nil {
				return err
			}
			if err := LockOwner(ctx, tx, c); err != nil {
				return err
			}
			return tx.Commit(ctx)
		},
	}
	var group sync.WaitGroup
	failures := make(chan error, 200)
	for round := range 200 {
		write := writers[round%len(writers)]
		group.Go(func() {
			if err := write(poolguard.WithTransactionTracking(context.Background())); err != nil {
				failures <- err
			}
		})
		if round%4 == 3 {
			group.Wait()
		}
	}
	group.Wait()
	close(failures)
	for err := range failures {
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "40P01" {
			t.Errorf("a writer deadlocked: %v", err)
			continue
		}
		t.Errorf("a writer failed: %v", err)
	}
}

// settledHolds waits until s's database holds no advisory lock but those of holders and the pool's
// acquired connections are back at acquired, and fails t where ctx still carries its hold mark.
func settledHolds(t *testing.T, s *Store, ctx context.Context, acquired int32, holders ...uint32) {
	t.Helper()
	testwait.Until(t, "no advisory lock but the holders', and the pool's connections back", func() (string, bool) {
		locks, conns := advisoryLocksBesides(t, s, holders...), s.Pool.Stat().AcquiredConns()
		return fmt.Sprintf("%d advisory locks, %d acquired connections (want %d)", locks, conns, acquired), locks == 0 && conns == acquired
	})
	if poolguard.HoldsPooledConnection(ctx) {
		t.Errorf("the context still holds its hold mark")
	}
}

// A check of a hold that panics, once the hold holds its owner, raises the panic again to the
// caller, as the server's handler recovers it, and leaves no advisory lock, no acquired connection
// and no hold mark behind.
func TestAPanicInAHoldsCheckFreesItsConnectionAndItsLocks(t *testing.T) {
	t.Parallel()
	s, owner := heldStore(t)
	acquired := s.Pool.Stat().AcquiredConns()
	ctx := poolguard.WithTransactionTracking(context.Background())
	recovered := func() (recovered any) {
		defer func() { recovered = recover() }()
		tx, err := s.Pool.BeginHolding(ctx, pgx.TxOptions{}, HoldOwners(owner).Then(func(context.Context, Queryer) error {
			panic("the check panics")
		}))
		if err == nil {
			_ = tx.Rollback(ctx)
		}
		return nil
	}()
	if recovered != "the check panics" {
		t.Fatalf("the hold answered the panic %v, want the check's own raised again", recovered)
	}
	settledHolds(t, s, ctx, acquired)
}

// A step held Within a budget ends once the budget is spent, over several tries, with the error a
// statement under a lock_timeout of that budget ends with (SQLSTATE 55P03), and leaves no lock and
// no acquired connection behind: the first try waits SessionLockTry, and the last only what is left
// of the budget.
func TestAHoldStepWithinABudgetEndsAsALockTimeoutDoes(t *testing.T) {
	t.Parallel()
	s, owner := heldStore(t)
	acquired := s.Pool.Stat().AcquiredConns()
	ctx := context.Background()
	holder := connectApart(t, s)
	held, err := holder.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	defer held.Rollback(ctx)
	if _, err := held.Exec(ctx, ownerLock, OwnerLockNamespace, owner.LockKey()); err != nil {
		t.Fatalf("hold the owner: %v", err)
	}
	const budget = SessionLockTry + 200*time.Millisecond
	waiting := poolguard.WithTransactionTracking(ctx)
	started := time.Now()
	tx, err := s.Pool.BeginHolding(waiting, pgx.TxOptions{}, HoldOwners(owner).Within(budget))
	waited := time.Since(started)
	if err == nil {
		_ = tx.Rollback(ctx)
		t.Fatalf("the hold behind a holder that never lets go began its transaction")
	}
	if !IsLockNotAvailable(err) {
		t.Fatalf("the hold answered %v, want the lock_timeout error (55P03)", err)
	}
	t.Logf("waited %v of a budget of %v", waited, budget)
	if waited < budget {
		t.Errorf("the hold ended after %v, want at least its budget, %v", waited, budget)
	}
	if waited >= budget+SessionLockTry {
		t.Errorf("the hold ended after %v, want its last try no longer than what was left of its budget %v", waited, budget)
	}
	settledHolds(t, s, waiting, acquired, holder.PgConn().PID())
}

// roomsHeldBy is which of rooms backend pid of s's database holds the room lock of (RoomKey),
// granted, in the rooms' order: a lock of one bigint key, which pg_locks shows as the key's high 32
// bits (classid), its low 32 bits (objid) and objsubid 1.
func roomsHeldBy(t *testing.T, s *Store, pid uint32, rooms ...string) []string {
	t.Helper()
	var held []string
	if err := s.Pool.QueryRow(context.Background(), `
		select coalesce(array_agg(r.room order by r.place), '{}')
		from unnest($2::text[]) with ordinality as r(room, place)
		where exists (select 1 from pg_locks l
			where l.locktype = 'advisory' and l.pid = $1 and l.granted and l.objsubid = 1
			  and l.database = (select oid from pg_database where datname = current_database())
			  and l.classid::bigint = (hashtext(r.room)::bigint >> 32) & 4294967295
			  and l.objid::bigint = hashtext(r.room)::bigint & 4294967295)`, pid, rooms).Scan(&held); err != nil {
		t.Fatalf("read the rooms backend %d holds: %v", pid, err)
	}
	return held
}

// A hold of several rooms (HoldRooms) tries them all in one round trip, sorted, whatever order it
// is given them in: behind a holder of the middle room, its try waits holding the first. Once that
// try ends at its lock_timeout the hold gives the first room back and waits for the middle one
// alone, holding no room of the step, through a whole try more. Once the holder lets go the
// transaction begins holding all three rooms; no try's transaction was open past a try and a
// margin, and the pool gets its connection back holding no advisory lock.
func TestAHoldOfRoomsGivesEveryRoomBackWhenOneRefusesAndWaitsForItAlone(t *testing.T) {
	// Not parallel: it holds the waiter's tries to a wall-clock bound (2.25 s each).
	s, _ := heldStore(t)
	acquired := s.Pool.Stat().AcquiredConns()
	ctx := context.Background()
	holder := connectApart(t, s)
	held, err := holder.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	defer held.Rollback(ctx)
	middle := RoomKey("room-b")
	if _, err := held.Exec(ctx, middle.Xact, middle.Args...); err != nil {
		t.Fatalf("hold room-b: %v", err)
	}
	stop := sampleWaiter(t, s)
	waiting := poolguard.WithTransactionTracking(ctx)
	type begun struct {
		tx  pgx.Tx
		err error
	}
	answered := make(chan begun, 1)
	// A failure before the hold's answer is read leaves its transaction open on a connection of the
	// pool, whose close would wait for it for ever: the hold answers once the deferred rollback lets
	// room-b go, and this rolls its transaction back.
	var taken bool
	t.Cleanup(func() {
		if taken {
			return
		}
		if got := testwait.Receive(t, "the hold to answer once room-b was let go", answered); got.tx != nil {
			_ = got.tx.Rollback(context.Background())
		}
	})
	go func() {
		tx, err := s.Pool.BeginHolding(waiting, pgx.TxOptions{}, HoldRooms("room-c", "room-a", "room-b"))
		answered <- begun{tx, err}
	}()
	blocked := func() (uint32, bool) {
		select {
		case got := <-answered:
			taken = true
			if got.tx != nil {
				_ = got.tx.Rollback(ctx)
			}
			t.Fatalf("the hold answered %v while room-b was held", got.err)
		default:
		}
		var pids []uint32
		if err := s.Pool.QueryRow(ctx, `
			select coalesce(array_agg(pid), '{}') from pg_stat_activity
			where datname = current_database() and application_name = $1 and $2::int = any(pg_blocking_pids(pid))`,
			heldWaiterName, holder.PgConn().PID()).Scan(&pids); err != nil {
			t.Fatalf("read the backends blocked behind the holder: %v", err)
		}
		if len(pids) != 1 {
			return 0, false
		}
		return pids[0], true
	}
	pid := testwait.Until(t, "the hold's try to wait behind the holder of room-b", blocked)
	rooms := []string{"room-a", "room-b", "room-c"}
	if got := roomsHeldBy(t, s, pid, rooms...); !slices.Equal(got, []string{"room-a"}) {
		t.Fatalf("the hold's try waits for room-b holding %v, want [room-a]: one try takes the rooms in their sorted order", got)
	}
	testwait.Until(t, "the hold's try to end at its lock_timeout and give room-a back", func() (bool, bool) {
		_, waits := blocked()
		done := waits && len(roomsHeldBy(t, s, pid, rooms...)) == 0
		return done, done
	})
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	alone := time.After(SessionLockTry + 500*time.Millisecond)
sampled:
	for {
		if got := roomsHeldBy(t, s, pid, rooms...); len(got) != 0 {
			t.Fatalf("the hold holds %v while it waits for room-b once its try was refused, want no room of the step", got)
		}
		select {
		case <-alone:
			break sampled
		case <-tick.C:
		}
	}
	if err := held.Rollback(ctx); err != nil {
		t.Fatalf("let room-b go: %v", err)
	}
	got := testwait.Receive(t, "the hold once room-b was let go", answered)
	taken = true
	if got.err != nil {
		t.Fatalf("the hold answered %v once room-b was let go", got.err)
	}
	if all := roomsHeldBy(t, s, pid, rooms...); !slices.Equal(all, rooms) {
		t.Errorf("the held transaction holds %v, want every room %v", all, rooms)
	}
	if err := got.tx.Rollback(ctx); err != nil {
		t.Fatalf("roll the held transaction back: %v", err)
	}
	samples := stop()
	t.Logf("longest try open %v; longest other transaction %v", samples.longestTry, samples.longestOther)
	if !samples.sawTry {
		t.Errorf("the sampler saw no try of the hold")
	}
	if bound := SessionLockTry + 250*time.Millisecond; samples.longestTry >= bound {
		t.Errorf("a try's transaction was open %v, want under %v", samples.longestTry, bound)
	}
	settledHolds(t, s, waiting, acquired, holder.PgConn().PID())
}

// racingTryFunction is two try statements' functions. racing_try's first call ends as Postgres ends
// a try whose lock_timeout's error beat its read of a holder's grant: the session holds the lock,
// which the error's cleanup kept (LockErrorCleanup's GrantAwaitedLock,
// src/backend/storage/lmgr/proc.c), and the try answers 55P03. racing_try_without_grant's first
// call ends as a try whose lock_timeout came before any grant: it answers 55P03 holding nothing.
// Every later call of either takes the lock as pg_advisory_lock does. A sequence counts the calls,
// since a call's error rolls back everything else it writes, and racing_try's first call sleeps
// 10 ms so that a budget of a millisecond has ended when it answers.
const racingTryFunction = `
	create sequence racing_tries;
	create function racing_try(k bigint) returns void language plpgsql as $$
	begin
		perform pg_advisory_lock(k);
		if nextval('racing_tries') = 1 then
			perform pg_sleep(0.01);
			raise exception 'canceling statement due to lock timeout' using errcode = 'lock_not_available';
		end if;
	end $$;
	create function racing_try_without_grant(k bigint) returns void language plpgsql as $$
	begin
		if nextval('racing_tries') = 1 then
			raise exception 'canceling statement due to lock timeout' using errcode = 'lock_not_available';
		end if;
		perform pg_advisory_lock(k);
	end $$`

// sentStatements records the SQL of each statement a connection sends alone (pgx.QueryTracer),
// so a test reads which reads and unlocks a wait sent; a try's batch is no such statement.
type sentStatements struct {
	mu   sync.Mutex
	sent []string
}

func (r *sentStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.sent = append(r.sent, data.SQL)
	return ctx
}

func (*sentStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// A try that ends at its lock_timeout although Postgres granted it the lock leaves the session
// holding the lock once. The wait reads that grant and gives it back before its next try, and
// before it answers a budget's end, so a hold that then takes the lock and gives it back at its
// transaction's begin, and a hold that ends at its budget, each leave no advisory lock on the
// connection the pool gets back. A wait that took the lock again over the kept grant would hold
// it twice, give it back once at the begin, and return its connection holding it, and every other
// session would wait on that connection's lock for as long as it lives. A try that ends at its
// lock_timeout with no grant is read and given nothing back: the wait sends no unlock, so Postgres
// sends the client no notice that the session does not own the lock.
func TestATryEndedAtItsLockTimeoutGivesBackTheGrantItKept(t *testing.T) {
	t.Parallel()
	s, _ := heldStore(t)
	ctx := context.Background()
	if _, err := s.Pool.Exec(ctx, racingTryFunction); err != nil {
		t.Fatalf("create the racing try: %v", err)
	}
	acquired := s.Pool.Stat().AcquiredConns()
	key := AdvisoryKey{
		What:    "a key whose first try keeps its grant",
		Session: `select racing_try($1)`,
		Xact:    `select pg_advisory_xact_lock($1)`,
		Unlock:  `select pg_advisory_unlock($1)`,
		Args:    []any{int64(0x52414345)},
	}
	// tries starts the count of racing_try's calls again and answers a read of it.
	tries := func(t *testing.T) func() int64 {
		t.Helper()
		if _, err := s.Pool.Exec(ctx, `select setval('racing_tries', 1, false)`); err != nil {
			t.Fatalf("start the tries' count again: %v", err)
		}
		return func() int64 {
			var called int64
			if err := s.Pool.QueryRow(ctx, `select case when is_called then last_value else 0 end from racing_tries`).Scan(&called); err != nil {
				t.Fatalf("read the tries' count: %v", err)
			}
			return called
		}
	}
	// keyHolders reads, on a connection of its own, how many sessions hold key. settledHolds reads
	// the database's advisory locks on a connection of the pool, which leaves out that
	// connection's own, and the pool hands that read the connection the hold gave back last.
	apart := connectApart(t, s)
	keyHolders := func(t *testing.T) int {
		t.Helper()
		var holders int
		if err := apart.QueryRow(ctx, `
			select count(*) from pg_locks
			where locktype = 'advisory' and granted and classid = 0 and objid::bigint = $1::bigint and objsubid = 1
			  and database = (select oid from pg_database where datname = current_database())`, key.Args[0]).Scan(&holders); err != nil {
			t.Fatalf("read the key's holders: %v", err)
		}
		return holders
	}
	unheld := func(t *testing.T) {
		t.Helper()
		if holders := keyHolders(t); holders != 0 {
			t.Errorf("%d sessions hold the key once the hold has ended, want none: the pool got back a connection holding the grant its timed-out try kept", holders)
		}
	}

	t.Run("a hold that takes the lock at its next try", func(t *testing.T) {
		made := tries(t)
		waiting := poolguard.WithTransactionTracking(ctx)
		tx, err := s.Pool.BeginHolding(waiting, pgx.TxOptions{}, HoldKeys(key))
		if err != nil {
			t.Fatalf("begin holding: %v", err)
		}
		if err := tx.Commit(waiting); err != nil {
			t.Fatalf("commit: %v", err)
		}
		if got := made(); got != 2 {
			t.Fatalf("the hold made %d tries, want 2: the try that kept its grant and the one that took the lock", got)
		}
		unheld(t)
		settledHolds(t, s, waiting, acquired)
	})

	t.Run("a hold whose budget ends at that try", func(t *testing.T) {
		made := tries(t)
		waiting := poolguard.WithTransactionTracking(ctx)
		tx, err := s.Pool.BeginHolding(waiting, pgx.TxOptions{}, HoldKeys(key).Within(time.Millisecond))
		if err == nil {
			_ = tx.Rollback(ctx)
			t.Fatalf("the hold whose budget ended at its first try began its transaction")
		}
		if !IsLockNotAvailable(err) {
			t.Fatalf("the hold answered %v, want its try's lock_timeout error (55P03)", err)
		}
		if got := made(); got != 1 {
			t.Fatalf("the hold made %d tries, want 1", got)
		}
		unheld(t)
		settledHolds(t, s, waiting, acquired)
	})

	t.Run("a try that ends at its lock_timeout with no grant", func(t *testing.T) {
		made := tries(t)
		var noticed sync.Mutex
		var notices []string
		statements := &sentStatements{}
		config := s.Pool.Config().Copy()
		config.MaxConns = 1
		// The recorder goes beside the tracer the store's configuration holds, the transaction
		// watch, whose frontend the configuration keeps.
		tracers := []pgx.QueryTracer{statements}
		if watch := config.ConnConfig.Tracer; watch != nil {
			tracers = append(tracers, watch)
		}
		config.ConnConfig.Tracer = multitracer.New(tracers...)
		config.ConnConfig.OnNotice = func(_ *pgconn.PgConn, notice *pgconn.Notice) {
			noticed.Lock()
			defer noticed.Unlock()
			notices = append(notices, notice.Severity+": "+notice.Message)
		}
		pool, err := pgxpool.NewWithConfig(ctx, config)
		if err != nil {
			t.Fatalf("open a pool whose connection records its notices: %v", err)
		}
		defer pool.Close()
		conn, err := pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("take the pool's connection: %v", err)
		}
		defer conn.Release()
		// The wait's second try takes the key at once unless a session still holds it, as one an
		// earlier case left holding would: bounded, that ends the case rather than the package.
		waiting, cancel := context.WithTimeout(ctx, time.Minute)
		defer cancel()
		if _, err := WaitForSessionLock(waiting, conn, `select racing_try_without_grant($1)`, key.Unlock, key.Args...); err != nil {
			t.Fatalf("wait for the key: %v", err)
		}
		if got := made(); got != 2 {
			t.Fatalf("the wait made %d tries, want 2: the try that ended with no grant and the one that took the lock", got)
		}
		noticed.Lock()
		received := slices.Clone(notices)
		noticed.Unlock()
		if len(received) != 0 {
			t.Errorf("the wait's connection received the notices %q, want none: it unlocked a lock its timed-out try was never granted", received)
		}
		statements.mu.Lock()
		sent := slices.Clone(statements.sent)
		statements.mu.Unlock()
		reads, unlocks := 0, 0
		for _, statement := range sent {
			switch {
			case strings.Contains(statement, "pg_locks"):
				reads++
			case strings.Contains(statement, "pg_advisory_unlock"):
				unlocks++
			}
		}
		if reads != 1 || unlocks != 0 {
			t.Errorf("the wait sent %d reads of its grant and %d unlocks, want 1 and none: %q", reads, unlocks, sent)
		}
		if holders := keyHolders(t); holders != 1 {
			t.Errorf("%d sessions hold the key once the wait took it, want 1", holders)
		}
		var freed bool
		if err := conn.QueryRow(ctx, key.Unlock, key.Args...).Scan(&freed); err != nil || !freed {
			t.Fatalf("give back the key the wait took: freed %t, %v", freed, err)
		}
		unheld(t)
	})
}

// Every unlock statement of the module derives a read (heldReadOf) that finds its own lock's
// grant on Postgres: the key's session statement takes the lock, the read finds it, the key's
// unlock gives it back, and the read then finds nothing. This package's keys are its own; the keys
// and unlocks of other packages, which this package cannot import, are spelled as the file named
// beside each spells them, with arguments of their types. A hold of a lock in one mode is not
// found by the read of the other mode, an unlock of any other shape is refused, and a wait refuses
// it before its first try.
func TestEveryUnlockSpellingReadsItsOwnGrant(t *testing.T) {
	t.Parallel()
	s, owner := heldStore(t)
	ctx := context.Background()
	conn := connectApart(t, s)
	held := func(t *testing.T, read string, args ...any) bool {
		t.Helper()
		var found bool
		if err := conn.QueryRow(ctx, read, args...).Scan(&found); err != nil {
			t.Fatalf("read the grant: %v", err)
		}
		return found
	}
	const hashedOwners int32 = -1234567
	keys := []AdvisoryKey{
		ownerKey(owner, false),
		ownerKey(owner, true),
		ownerHashKey(hashedOwners, "owners of one hash", false),
		ownerHashKey(hashedOwners, "owners of one hash, shared", true),
		RoomKey("room-1"),
		ProjectArtifactsKey("CORE"),
		AgentArtifactsKey("session-1"),
		IssueRankKey("CORE"),
		ProjectDependenciesKey("CORE"),
		DeploymentDependenciesKey(),
		PersonMarksKey("alice", false),
		PersonMarksKey("alice", true),
		MeaningVectorOwnerKey("comment_block", "comment/c1#b2"),
		searchItemsKey,
		{What: "access/store.go", Session: `select pg_advisory_lock(hashtext('dispatch-session-owner'), hashtext($1::text))`,
			Unlock: `select pg_advisory_unlock(hashtext('dispatch-session-owner'), hashtext($1::text))`, Args: []any{"alice"}},
		{What: "api/spec_terms.go", Session: `select pg_advisory_lock(hashtext('spec-terms:' || $1))`,
			Unlock: `select pg_advisory_unlock(hashtext('spec-terms:' || $1))`, Args: []any{"CORE"}},
		{What: "delivery/changes.go", Session: `select pg_advisory_lock(6900, 0)`, Unlock: `select pg_advisory_unlock(6900, 0)`},
		{What: "delivery/deploys.go", Session: `select pg_advisory_lock(hashtextextended('deploy:' || $1 || ':' || $2, 0))`,
			Unlock: `select pg_advisory_unlock(hashtextextended('deploy:' || $1 || ':' || $2, 0))`, Args: []any{"acme/widgets", "delivery"}},
		{What: "delivery/groups.go", Session: `select pg_advisory_lock(hashtext('delivery-session-groups'))`,
			Unlock: `select pg_advisory_unlock(hashtext('delivery-session-groups'))`},
		{What: "refs/pull_request_lock.go",
			Session: `select pg_advisory_lock(hashtextextended('pull-request-link-read:' || lower($1) || '#' || $2::bigint::text, 0))`,
			Unlock:  `select pg_advisory_unlock(hashtextextended('pull-request-link-read:' || lower($1) || '#' || $2::bigint::text, 0))`,
			Args:    []any{"Acme/Widgets", int64(42)}},
		{What: "docs/conditional_edit_queue.go", Session: `select pg_advisory_lock($1, hashtext($2)) as conditional_edit_queue_hold`,
			Unlock: `select pg_advisory_unlock($1, hashtext($2))`, Args: []any{int32(0x43455155), "artifact-1"}},
		{What: "docs/copied_asks.go", Session: `select pg_advisory_lock($1, hashtext($2)) as copy_lock_hold`,
			Unlock: `select pg_advisory_unlock($1, hashtext($2))`, Args: []any{int32(0x434f5059), "CORE"}},
		{What: "docs/decision_step.go", Session: `select pg_advisory_lock($1)`, Unlock: `select pg_advisory_unlock($1)`,
			Args: []any{int64(0x4444454349534E53)}},
		{What: "dashboard/dashboard.go, shared", Session: `select pg_advisory_lock_shared(hashtext($1))`,
			Unlock: `select pg_advisory_unlock_shared(hashtext($1))`, Args: []any{"dispatch-dashboard-assets"}},
		{What: "dashboard/dashboard.go", Session: `select pg_advisory_lock(hashtext($1))`,
			Unlock: `select pg_advisory_unlock(hashtext($1))`, Args: []any{"dispatch-dashboard-assets"}},
		{What: "embedqueue/counts.go, the counts", Session: `select pg_advisory_lock(hashtext('search-coverage-counts'))`,
			Unlock: `select pg_advisory_unlock(hashtext('search-coverage-counts'))`},
		{What: "embedqueue/counts.go, a part", Session: `select pg_advisory_lock(hashtext($1::text), $2::int)`,
			Unlock: `select pg_advisory_unlock(hashtext($1::text), $2::int)`, Args: []any{"window-parts:document_block", 7}},
		{What: "graphstore/lens_catalogue.go", Session: `select pg_advisory_lock(hashtext('lens-kind:' || $1))`,
			Unlock: `select pg_advisory_unlock(hashtext('lens-kind:' || $1))`, Args: []any{"task"}},
		{What: "legion/store.go", Session: `select pg_advisory_lock($1, 0)`, Unlock: `select pg_advisory_unlock($1, 0)`,
			Args: []any{int32(6901)}},
		{What: "mergewindow/check_write_budget.go", Session: `select pg_advisory_lock($1,hashtext($2))`,
			Unlock: `select pg_advisory_unlock($1,hashtext($2))`, Args: []any{int32(0x4d575254), "123"}},
		{What: "prioritystore/rank.go", Session: `select pg_advisory_lock(hashtext('priority-rank'))`,
			Unlock: `select pg_advisory_unlock(hashtext('priority-rank'))`},
		{What: "processes/processes.go", Session: `select pg_advisory_lock($1) as registry_hold`,
			Unlock: `select pg_advisory_unlock($1)`, Args: []any{int64(0x4450524F43524547)}},
	}
	for _, key := range keys {
		t.Run(key.What, func(t *testing.T) {
			read, err := heldReadOf(key.Unlock)
			if err != nil {
				t.Fatalf("derive the read of %s: %v", key.Unlock, err)
			}
			if held(t, read, key.Args...) {
				t.Fatalf("the read finds a grant before the session statement ran")
			}
			if _, err := conn.Exec(ctx, key.Session, key.Args...); err != nil {
				t.Fatalf("take the lock: %v", err)
			}
			if !held(t, read, key.Args...) {
				t.Errorf("the read finds no grant of the lock its session statement took")
			}
			var freed bool
			if err := conn.QueryRow(ctx, key.Unlock, key.Args...).Scan(&freed); err != nil || !freed {
				t.Fatalf("give the lock back: freed %t, %v", freed, err)
			}
			if held(t, read, key.Args...) {
				t.Errorf("the read still finds the grant its unlock gave back")
			}
		})
	}

	t.Run("a hold in the other mode", func(t *testing.T) {
		shared, exclusive := ownerKey(owner, true), ownerKey(owner, false)
		sharedRead, err := heldReadOf(shared.Unlock)
		if err != nil {
			t.Fatal(err)
		}
		exclusiveRead, err := heldReadOf(exclusive.Unlock)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.Exec(ctx, shared.Session, shared.Args...); err != nil {
			t.Fatalf("take the owner shared: %v", err)
		}
		if held(t, exclusiveRead, exclusive.Args...) {
			t.Errorf("the exclusive read finds the shared hold")
		}
		if !held(t, sharedRead, shared.Args...) {
			t.Errorf("the shared read finds no shared hold")
		}
		var freed bool
		if err := conn.QueryRow(ctx, shared.Unlock, shared.Args...).Scan(&freed); err != nil || !freed {
			t.Fatalf("give the shared hold back: freed %t, %v", freed, err)
		}
	})

	t.Run("an unlock of another shape", func(t *testing.T) {
		for _, unlock := range []string{
			`select pg_advisory_unlock_all()`,
			`select pg_advisory_xact_lock($1)`,
			`select pg_advisory_unlock()`,
			`select pg_advisory_unlock($1, $2, $3)`,
			`select pg_advisory_unlock($1) as freed`,
			`select pg_advisory_unlock(hashtext($1)`,
			`select pg_advisory_unlock('open)`,
			`select pg_advisory_unlock($1, )`,
		} {
			if read, err := heldReadOf(unlock); err == nil {
				t.Errorf("the unlock %q derived the read %q, want a refusal", unlock, read)
			}
		}
		pooled, err := s.Pool.Acquire(ctx)
		if err != nil {
			t.Fatalf("take a connection of the pool: %v", err)
		}
		defer pooled.Release()
		held, err := WaitForSessionLock(ctx, pooled, `select pg_advisory_lock(424242)`, `select pg_advisory_unlock_all()`)
		if err == nil || held {
			t.Errorf("the wait with an unlock it cannot read answered held %t, %v, want a refusal holding nothing", held, err)
		}
		var locks int
		if err := conn.QueryRow(ctx, `select count(*) from pg_locks where locktype = 'advisory' and objid = 424242`).Scan(&locks); err != nil {
			t.Fatalf("read the advisory locks: %v", err)
		}
		if locks != 0 {
			t.Errorf("the refused wait took its lock anyway: %d holders", locks)
		}
	})
}

// BeginHoldingAndLock reads its hold again where the transaction's own first lock call names an
// owner the hold's read missed (ErrHoldIncomplete): the second read covers it, and the transaction
// begins and commits. A hold no read makes whole is refused after holdAttempts reads. Neither
// leaves a lock, an acquired connection or a hold mark behind.
func TestAHoldItsTransactionsLockFindsIncompleteIsReadAndTakenAgain(t *testing.T) {
	t.Parallel()
	s, _ := heldStore(t)
	acquired := s.Pool.Stat().AcquiredConns()
	a, b := IssueOwner("HLD-1"), IssueOwner("HLD-2")
	lock := func(ctx context.Context, tx pgx.Tx) error { return LockOwners(ctx, tx, a, b) }

	t.Run("an owner the first read missed", func(t *testing.T) {
		ctx := poolguard.WithTransactionTracking(context.Background())
		reads := 0
		tx, err := s.Pool.BeginHoldingAndLock(ctx, pgx.TxOptions{}, func(context.Context) []HoldStep {
			reads++
			if reads == 1 {
				return []HoldStep{HoldOwners(a)}
			}
			return []HoldStep{HoldOwners(a, b)}
		}, lock)
		if err != nil {
			t.Fatalf("begin holding and lock: %v", err)
		}
		if reads != 2 {
			t.Errorf("the hold was read %d times, want twice", reads)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit: %v", err)
		}
		settledHolds(t, s, ctx, acquired)
	})
	t.Run("a hold no read makes whole", func(t *testing.T) {
		ctx := poolguard.WithTransactionTracking(context.Background())
		reads := 0
		_, err := s.Pool.BeginHoldingAndLock(ctx, pgx.TxOptions{}, func(context.Context) []HoldStep {
			reads++
			return []HoldStep{HoldOwners(a)}
		}, lock)
		if !errors.Is(err, ErrHoldIncomplete) {
			t.Errorf("the hold no read makes whole answered %v, want ErrHoldIncomplete", err)
		}
		if reads != holdAttempts {
			t.Errorf("the hold was read %d times, want %d", reads, holdAttempts)
		}
		settledHolds(t, s, ctx, acquired)
	})
}

// A hold made under WithHoldApplicationName waits under that name, so a reader of
// pg_stat_activity finds its backend by name and statement, and the name lives no longer than each
// try: once the hold has begun its transaction the connection shows its own name again, inside the
// transaction and after it, and no backend of the database carries the hold's name.
func TestAHoldsWaitsCarryItsNameAndLeaveTheConnectionItsOwn(t *testing.T) {
	t.Parallel()
	s, owner := heldStore(t)
	const name = "dispatch-hold-named"
	ctx := context.Background()
	holder := connectApart(t, s)
	held, err := holder.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	defer held.Rollback(ctx)
	if _, err := held.Exec(ctx, ownerLock, OwnerLockNamespace, owner.LockKey()); err != nil {
		t.Fatalf("hold the owner: %v", err)
	}
	waiting := poolguard.WithTransactionTracking(ctx)
	type begun struct {
		tx  pgx.Tx
		err error
	}
	answered := make(chan begun, 1)
	go func() {
		tx, err := s.Pool.BeginHolding(WithHoldApplicationName(waiting, name), pgx.TxOptions{}, HoldOwners(owner))
		answered <- begun{tx, err}
	}()
	testwait.Until(t, "the hold to wait behind the holder under its name", func() (int, bool) {
		var waiters int
		if err := s.Pool.QueryRow(ctx, `
			select count(*) from pg_stat_activity
			where datname = current_database() and application_name = $1 and query = $2 and `+lockwaittest.Waiting,
			name, OwnerHoldStatement).Scan(&waiters); err != nil {
			t.Fatalf("read the hold's wait: %v", err)
		}
		return waiters, waiters == 1
	})
	if err := held.Rollback(ctx); err != nil {
		t.Fatalf("let the owner go: %v", err)
	}
	result := testwait.Receive(t, "the hold to begin its transaction", answered)
	if result.err != nil {
		t.Fatalf("begin holding: %v", result.err)
	}
	defer result.tx.Rollback(ctx)
	var inside string
	if err := result.tx.QueryRow(ctx, `select current_setting('application_name')`).Scan(&inside); err != nil {
		t.Fatalf("read the transaction's application_name: %v", err)
	}
	if inside != heldWaiterName {
		t.Errorf("inside the held transaction the connection is named %q, want its own %q", inside, heldWaiterName)
	}
	if err := result.tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
	var named int
	if err := s.Pool.QueryRow(ctx, `
		select count(*) from pg_stat_activity where datname = current_database() and application_name = $1`, name).Scan(&named); err != nil {
		t.Fatalf("read the sessions named %q: %v", name, err)
	}
	if named != 0 {
		t.Errorf("%d sessions still carry the hold's name after its transaction ended, want none", named)
	}
}

// A held run made under WithHoldApplicationName waits for a held row (HoldStep.AwaitingRows) and
// probes a held insert (TryWrite) under that name, as its owner holds do, so a reader of
// pg_stat_activity finds its backend by name and statement; once the run has ended no backend of
// the database carries the name.
func TestAHeldRunsRowWaitsAndInsertProbesCarryItsName(t *testing.T) {
	t.Parallel()
	s, _ := heldStore(t)
	const name = "dispatch-run-named"
	ctx := context.Background()
	if _, err := s.Pool.Exec(ctx, `create table held_named (id int primary key); insert into held_named values (1)`); err != nil {
		t.Fatalf("make the held row: %v", err)
	}
	const wait, insert = `select 1 from held_named where id = 1 for update`, `insert into held_named values (2)`
	holder := connectApart(t, s)
	// The two share the holder's connection and the table, so they run one after the other.
	for _, held := range []struct {
		name, hold, statement string
		step                  HoldStep
		attempt               func(pgx.Tx) error
	}{
		{"row wait", wait, wait, HoldKeys().AwaitingRows(wait, wait+` nowait`), func(pgx.Tx) error { return nil }},
		{"insert probe", insert, insert, HoldKeys(), func(tx pgx.Tx) error {
			_, err := TryWrite(ctx, tx, insert)
			return err
		}},
	} {
		t.Run(held.name, func(t *testing.T) {
			tx, err := holder.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the holder: %v", err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, held.hold); err != nil {
				t.Fatalf("hold the row: %v", err)
			}
			answered := make(chan error, 1)
			go func() {
				answered <- s.Pool.RunHolding(WithHoldApplicationName(poolguard.WithTransactionTracking(ctx), name), pgx.TxOptions{}, []HoldStep{held.step}, held.attempt)
			}()
			testwait.Until(t, "the run to wait behind the holder under its name", func() (int, bool) {
				var waiters int
				if err := s.Pool.QueryRow(ctx, `
					select count(*) from pg_stat_activity
					where datname = current_database() and application_name = $1 and query = $2 and `+lockwaittest.Waiting,
					name, held.statement).Scan(&waiters); err != nil {
					t.Fatalf("read the run's wait: %v", err)
				}
				return waiters, waiters == 1
			})
			if err := tx.Rollback(ctx); err != nil {
				t.Fatalf("let the row go: %v", err)
			}
			if err := testwait.Receive(t, "the run to answer once the row is let go", answered); err != nil {
				t.Fatalf("the run answered %v once the row was let go", err)
			}
		})
	}
	var named int
	if err := s.Pool.QueryRow(ctx, `
		select count(*) from pg_stat_activity where datname = current_database() and application_name = $1`, name).Scan(&named); err != nil {
		t.Fatalf("read the sessions named %q: %v", name, err)
	}
	if named != 0 {
		t.Errorf("%d sessions still carry the run's name after it ended, want none", named)
	}
}

// pairKey is a key of one advisory lock named by two texts, the hashtext of each its own int4
// key, as ProjectDependenciesKey's statement names a project: ("a", "bc") and ("ab", "c") are two
// locks, though their texts run together alike when printed bare.
var pairKey = statementsOf(`hashtext($1), hashtext($2)`, false)

// TestAHoldTakesDistinctKeysWhoseArgumentsPrintAlike: a held transaction of two keys of one
// statement whose arguments differ, ("a", "bc") and ("ab", "c"), though they print alike bare,
// holds both locks, and another session can take neither while it is open; a later step that names
// one of them again takes it no second time.
func TestAHoldTakesDistinctKeysWhoseArgumentsPrintAlike(t *testing.T) {
	t.Parallel()
	s, _ := heldStore(t)
	ctx := poolguard.WithTransactionTracking(context.Background())
	keys := []AdvisoryKey{pairKey.key("pair a bc", "a", "bc"), pairKey.key("pair ab c", "ab", "c")}
	tx, err := s.Pool.BeginHolding(ctx, pgx.TxOptions{}, HoldKeys(keys...), HoldKeys(keys[0]))
	if err != nil {
		t.Fatalf("begin holding: %v", err)
	}
	defer tx.Rollback(ctx)
	var pid uint32
	if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatalf("read the held transaction's backend: %v", err)
	}
	other := connectApart(t, s)
	for _, key := range keys {
		var taken bool
		if err := other.QueryRow(context.Background(), `select pg_try_advisory_lock(hashtext($1), hashtext($2))`, key.Args...).Scan(&taken); err != nil {
			t.Fatalf("try %s from another session: %v", key.What, err)
		}
		if taken {
			t.Errorf("another session took %s while the held transaction was open: the hold left it out", key.What)
		}
	}
	if locks := advisoryLocksOf(t, s, pid); locks != len(keys) {
		t.Errorf("the held transaction's backend holds %d advisory locks, want %d, one for each distinct key", locks, len(keys))
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit: %v", err)
	}
}

// A statement that waits for several rows keeps those it has locked while it waits for the next,
// so a writer that locks the same rows in the other order can deadlock with it, and Postgres breaks
// the deadlock by ending one of the two. Here a held run's row wait locks two rows in order and
// waits for the second, which a transaction holds; the transaction then locks the first. The run's
// sessions look for a deadlock 500 ms into a wait, well inside the try's 2 s bound, and the
// holder's only after a minute, so the run's try is the one Postgres ends (SQLSTATE 40P01), and the
// test requires the database's count of deadlocks to show it: a try that only ended at its bound
// would pass the rest. RunHolding waits again, as after a try that ended at its bound, and runs its
// attempt once the transaction ends. Where the test's role may not set deadlock_timeout, both sides
// keep the server's, and the run, which began waiting first, still looks first.
func TestAHeldRunsRowWaitThatADeadlockEndsWaitsAgain(t *testing.T) {
	// Not parallel: a backend looks for a deadlock once, deadlock_timeout after it begins to wait,
	// so the holder's second lock must come within that time of the run's wait.
	const lookSooner = `select set_config('deadlock_timeout', $1, $2) where has_parameter_privilege('deadlock_timeout', 'SET')`
	s := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		connected := config.AfterConnect
		config.AfterConnect = func(ctx context.Context, conn *pgx.Conn) error {
			if err := connected(ctx, conn); err != nil {
				return err
			}
			_, err := conn.Exec(ctx, lookSooner, "500ms", false)
			return err
		}
	})
	ctx := context.Background()
	if _, err := s.Pool.Exec(ctx, `create table held_pair (id int primary key); insert into held_pair values (1), (2)`); err != nil {
		t.Fatalf("make the two rows: %v", err)
	}
	deadlocks := func() int64 {
		var count int64
		if err := s.Pool.QueryRow(ctx, `select deadlocks from pg_stat_database where datname = current_database()`).Scan(&count); err != nil {
			t.Fatalf("read the database's count of deadlocks: %v", err)
		}
		return count
	}
	before := deadlocks()
	holder, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	defer holder.Rollback(ctx)
	if _, err := holder.Exec(ctx, lookSooner, "60s", true); err != nil {
		t.Fatalf("put off the holder's look for a deadlock: %v", err)
	}
	lock := func(id int) error {
		_, err := holder.Exec(ctx, `select 1 from held_pair where id = $1 for update`, id)
		return err
	}
	if err := lock(2); err != nil {
		t.Fatalf("lock the second row: %v", err)
	}
	step := HoldKeys().AwaitingRows(`select 1 from held_pair order by id for update`, `select 1 from held_pair for update nowait`)
	answered := make(chan error, 1)
	ran := make(chan struct{}, 1)
	go func() {
		answered <- s.Pool.RunHolding(ctx, pgx.TxOptions{}, []HoldStep{step}, func(pgx.Tx) error {
			ran <- struct{}{}
			return nil
		})
	}()
	waitForLockWaiters(t, holder, 1)
	if err := lock(1); err != nil {
		t.Fatalf("lock the first row behind the run's wait: %v", err)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatalf("commit the holder: %v", err)
	}
	if err := testwait.Receive(t, "the held run to answer once the rows are let go", answered); err != nil {
		t.Fatalf("the held run answered %v, want its attempt run once the deadlock's other side ended", err)
	}
	select {
	case <-ran:
	default:
		t.Fatal("the held run answered without running its attempt")
	}
	testwait.Until(t, "the database's count of deadlocks to show the one Postgres broke (the count last read)", func() (int64, bool) {
		count := deadlocks()
		return count, count > before
	})
}

// A held run whose row another transaction holds waits for it outside its transaction and then
// commits its attempt, once: its first attempt takes the row NOWAIT and rolls back before the
// attempt's own statements run, and the one wait the database shows behind the holder is the
// step's wait statement, never a statement of the attempt's transaction. A comment list whose
// watermark row an uncommitted insert is making holds no row a NOWAIT take can be refused by, so
// the take's count of rows (rowWait.want) sends the run to make the row and wait outside.
func TestAContendedHeldRunWaitsOutsideItsTransactionThenCommits(t *testing.T) {
	t.Parallel()
	s, _ := heldStore(t)
	ctx := context.Background()
	if _, err := s.Pool.Exec(ctx, `
		create table held_contended (id int primary key, n int not null);
		insert into held_contended values (1, 0);
		create table held_ran (name text not null);
		delete from comment_watermarks where issue_key = 'HLD-1'`); err != nil {
		t.Fatalf("make the held rows: %v", err)
	}
	const heldRow = `select 1 from held_contended where id = 1 for update`
	holder := connectApart(t, s)
	// The two share the holder's connection, so they run one after the other.
	for _, held := range []struct {
		name, hold, wait, write string
		step                    HoldStep
	}{
		{"a held row", heldRow, heldRow, `update held_contended set n = n + 1 where id = 1`,
			HoldKeys().AwaitingRows(heldRow, heldRow+` nowait`)},
		{"a watermark row an uncommitted insert makes", `insert into comment_watermarks (issue_key, artifact_id, seq) values ('HLD-1', null, 0)`,
			CommentWatermarkMade, `insert into comment_watermarks (issue_key, seq) values ('HLD-1', 1) on conflict do nothing`,
			HoldKeys().AwaitingCommentWatermarks(IssueOwner("HLD-1"))},
	} {
		t.Run(held.name, func(t *testing.T) {
			tx, err := holder.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the holder: %v", err)
			}
			defer tx.Rollback(ctx)
			if _, err := tx.Exec(ctx, held.hold); err != nil {
				t.Fatalf("hold the row: %v", err)
			}
			var holderPID int32
			if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&holderPID); err != nil {
				t.Fatalf("read the holder's backend: %v", err)
			}
			var attempts int
			answered := make(chan error, 1)
			go func() {
				answered <- s.Pool.RunHolding(poolguard.WithTransactionTracking(ctx), pgx.TxOptions{}, []HoldStep{held.step}, func(run pgx.Tx) error {
					attempts++
					if _, err := run.Exec(ctx, held.write); err != nil {
						return err
					}
					_, err := run.Exec(ctx, `insert into held_ran values ($1)`, held.name)
					return err
				})
			}()
			// Read on a connection of the pool, one statement a transaction: a transaction reads
			// pg_stat_activity once, so the holder's own would keep showing the query it first saw.
			waiting := testwait.Until(t, "one backend to wait behind the holder (the statements last read)", func() ([]string, bool) {
				rows, err := s.Pool.Query(ctx, `select query from pg_stat_activity where $1 = any(pg_blocking_pids(pid))`, holderPID)
				if err != nil {
					t.Fatalf("read the backends waiting behind the holder: %v", err)
				}
				queries, err := pgx.CollectRows(rows, pgx.RowTo[string])
				if err != nil {
					t.Fatalf("read the backends waiting behind the holder: %v", err)
				}
				return queries, len(queries) == 1
			})
			if waiting[0] != held.wait {
				t.Errorf("the run waited behind the holder on %q, want only its step's wait outside its transaction, %q", waiting[0], held.wait)
			}
			if err := tx.Rollback(ctx); err != nil {
				t.Fatalf("let the row go: %v", err)
			}
			if err := testwait.Receive(t, "the run to answer once the row is let go", answered); err != nil {
				t.Fatalf("the run answered %v once the row was let go, want its attempt committed", err)
			}
			var ran int
			if err := s.Pool.QueryRow(ctx, `select count(*) from held_ran where name = $1`, held.name).Scan(&ran); err != nil {
				t.Fatalf("read the attempt's committed write: %v", err)
			}
			if attempts != 1 || ran != 1 {
				t.Errorf("the run's attempt ran %d times and committed %d, want once each: the refused first attempt rolls back before the attempt runs", attempts, ran)
			}
		})
	}
}

// everyStatement is a pool's tracer that keeps the text of every statement its connections send,
// alone or in a batch, where sentStatements keeps those sent alone.
type everyStatement struct {
	mu   sync.Mutex
	sent []string
}

func (s *everyStatement) keep(sql string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, sql)
}

// taken answers the statements kept since the last call, and forgets them.
func (s *everyStatement) taken() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	sent := s.sent
	s.sent = nil
	return sent
}

func (s *everyStatement) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.keep(data.SQL)
	return ctx
}

func (*everyStatement) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (*everyStatement) TraceBatchStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	return ctx
}

func (s *everyStatement) TraceBatchQuery(_ context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	s.keep(data.SQL)
}

func (*everyStatement) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

// A held run whose rows no other transaction holds sends none of its steps' wait statements, nor
// makes a comment list's watermark row that is there: its first round trip takes every row NOWAIT,
// each take once, and the attempt commits.
func TestAnUncontendedHeldRunSendsNoRowWait(t *testing.T) {
	t.Parallel()
	sent := &everyStatement{}
	s := openTestStoreWithPool(t, func(config *pgxpool.Config) { config.ConnConfig.Tracer = sent })
	ctx := context.Background()
	if _, err := s.Pool.Exec(ctx, `
		create table held_free (id int primary key, n int not null);
		insert into held_free values (1, 0);
		insert into comment_watermarks (issue_key, artifact_id, seq) values ('FREE-1', null, 0)
		on conflict do nothing`); err != nil {
		t.Fatalf("make the rows: %v", err)
	}
	const wait, take = `select 1 from held_free where id = 1 for update`, `select 1 from held_free where id = 1 for update nowait`
	step := HoldKeys().AwaitingRows(wait, take).AwaitingCommentWatermarks(IssueOwner("FREE-1"))
	sent.taken()
	if err := s.Pool.RunHolding(poolguard.WithTransactionTracking(ctx), pgx.TxOptions{}, []HoldStep{step}, func(run pgx.Tx) error {
		_, err := run.Exec(ctx, `update held_free set n = n + 1 where id = 1`)
		return err
	}); err != nil {
		t.Fatalf("the uncontended run: %v", err)
	}
	statements := sent.taken()
	for _, statement := range []string{wait, CommentWatermarkMade, CommentWatermarkWait} {
		if slices.Contains(statements, statement) {
			t.Errorf("the uncontended run sent %q, a wait no row it takes needed; it sent %q", statement, statements)
		}
	}
	for _, statement := range []string{take, CommentWatermarkRows} {
		if sends := slices.Index(statements, statement); sends < 0 || slices.Contains(statements[sends+1:], statement) {
			t.Errorf("the uncontended run sent %q other than once; it sent %q", statement, statements)
		}
	}
	var n int
	if err := s.Pool.QueryRow(ctx, `select n from held_free where id = 1`).Scan(&n); err != nil || n != 1 {
		t.Errorf("the row holds %d (%v) after the run, want its attempt's write committed once", n, err)
	}
}
