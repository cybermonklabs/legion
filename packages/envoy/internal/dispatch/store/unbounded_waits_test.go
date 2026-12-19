package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/envoy/poolguard"
)

// lockHeldPastEveryBound is how long the two lock rows below hold the lock their waiter waits on,
// reading the waiter's answer for the whole hold (testwait.Quiet): a waiter that a bound ended
// would answer inside the hold, so a bound shorter than the hold on either wait fails its row.
const lockHeldPastEveryBound = 12 * time.Second

// sessionRow reads one row on one pool's connection: a pool's QueryRow or a connection's own.
type sessionRow func(ctx context.Context, sql string, args ...any) pgx.Row

// everyPoolsSession opens every pool of database's pool - the request pool and each separate pool,
// the registry's and a listener's connection among them - and answers a row reader on each, by
// pool name.
func everyPoolsSession(t *testing.T, database *Store) map[string]sessionRow {
	t.Helper()
	ctx := context.Background()
	pool := database.Pool
	sessions := map[string]sessionRow{RequestsPool: pool.QueryRow}
	for name, open := range map[string]func() (*Pool, error){
		OutboxPool:      pool.Outbox,
		BackgroundPool:  pool.Background,
		LivePool:        pool.Live,
		SettlementsPool: pool.Settlements,
		TextTreesPool:   pool.TextTrees,
	} {
		opened, err := open()
		if err != nil {
			t.Fatalf("open the %s pool: %v", name, err)
		}
		sessions[name] = opened.QueryRow
	}
	for name, open := range map[string]func() (*pgxpool.Pool, error){
		RoomsPool:       pool.Rooms,
		RoomAppendsPool: pool.RoomAppends,
		CompactionPool:  pool.Compaction,
		HorizonPool:     pool.Horizon,
		HealthPool:      pool.healthPool,
		LeasesPool:      func() (*pgxpool.Pool, error) { return reservedLeases(t, pool).pool, nil },
		RegistryPool:    func() (*pgxpool.Pool, error) { return openRegistryPool(t, ctx, pool), nil },
	} {
		opened, err := open()
		if err != nil {
			t.Fatalf("open the %s pool: %v", name, err)
		}
		sessions[name] = opened.QueryRow
	}
	listener, err := pool.Listener(ctx)
	if err != nil {
		t.Fatalf("dial a listener: %v", err)
	}
	t.Cleanup(func() { listener.Close(context.Background()) })
	sessions[ListenPool] = listener.QueryRow
	return sessions
}

// awaitLockWait returns once one statement of database's own whose text starts with prefix waits
// for a lock (an ungranted request of its backend in pg_locks, lockwaittest.Waiting).
func awaitLockWait(t *testing.T, ctx context.Context, database *Store, prefix string) {
	t.Helper()
	testwait.Until(t, "the waiter's statement to wait for the lock (the waiting statements last counted)", func() (int, bool) {
		var waiting int
		if err := database.Pool.QueryRow(ctx, `
			select count(*) from pg_stat_activity
			where datname = current_database() and `+lockwaittest.Waiting+` and starts_with(query, $1)
		`, prefix).Scan(&waiting); err != nil {
			t.Fatalf("count the statements waiting for a lock: %v", err)
		}
		return waiting, waiting == 1
	})
}

// No wait has a bound: no pool bounds its acquire (defaultAcquireBound gives every pool name none,
// and every pool a store opens carries that none), no pool's session carries lock_timeout or
// idle_in_transaction_session_timeout, and a request-pool transaction waiting for a row lock, and
// an owner lock taken on the request pool (LockOwner), each wait for as long as the lock's holder
// holds it - here lockHeldPastEveryBound - and then go on and commit.
func TestNoPoolBoundsAWaitForAConnectionALockOrAnIdleTransaction(t *testing.T) {
	t.Parallel()
	// The first two rows only read, so they share one store, with every one of its pools opened
	// before either row runs.
	database := openEmptyTestStore(t)
	sessions := everyPoolsSession(t, database)

	t.Run("no pool has an acquire bound", func(t *testing.T) {
		t.Parallel()
		for _, name := range poolNames {
			if bound := defaultAcquireBound(name); bound != 0 {
				t.Errorf("defaultAcquireBound(%q) = %v, want no bound", name, bound)
			}
		}
		// The store opens every pool but the registry's, which processes.Register opens from a copy
		// of the request pool's configuration that NameRegistryPool names, as this one is.
		opened := openedPools(database.Pool)
		opened[RequestsPool] = database.Pool.pool
		opened[RegistryPool] = openRegistryPool(t, context.Background(), database.Pool)
		if len(opened) != len(poolNames) {
			t.Fatalf("the store opened %d pools, want every one of %d (%v)", len(opened), len(poolNames), poolNames)
		}
		for name, pool := range opened {
			if acquire := acquireTracerOf(pool.Config().ConnConfig.Tracer); acquire == nil {
				t.Errorf("the %s pool opened without its acquire tracer", name)
			} else if acquire.bound != 0 {
				t.Errorf("the %s pool bounds each acquire at %v, want no bound", name, acquire.bound)
			}
		}
	})

	t.Run("no pool's session carries a lock bound or an idle bound", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		if len(sessions) != len(poolNames) {
			t.Fatalf("read %d pools' sessions, want every one of %d", len(sessions), len(poolNames))
		}
		for name, row := range sessions {
			for _, setting := range []string{"lock_timeout", "idle_in_transaction_session_timeout"} {
				var value string
				if err := row(ctx, "show "+setting).Scan(&value); err != nil {
					t.Fatalf("the %s pool: show %s: %v", name, setting, err)
				}
				if value != "0" {
					t.Errorf("the %s pool's session reads %s = %q, want 0, no bound", name, setting, value)
				}
			}
		}
	})

	t.Run("a request transaction waits for a row lock for as long as it is held", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		database := openEmptyTestStore(t)
		if _, err := database.Pool.Exec(ctx, `
			create table unbounded_row_lock (id int primary key, value int not null);
			insert into unbounded_row_lock values (1, 0)`); err != nil {
			t.Fatalf("create the locked row: %v", err)
		}
		holding := poolguard.WithTransactionTracking(ctx)
		holder, err := database.Pool.Begin(holding)
		if err != nil {
			t.Fatalf("begin the holder's transaction: %v", err)
		}
		defer func() { _ = holder.Rollback(context.Background()) }()
		if _, err := holder.Exec(holding, `update unbounded_row_lock set value = 1 where id = 1`); err != nil {
			t.Fatalf("lock the row: %v", err)
		}

		const waiting = "update unbounded_row_lock set value = value + 10"
		writing := poolguard.WithTransactionTracking(ctx)
		waiter, err := database.Pool.Begin(writing)
		if err != nil {
			t.Fatalf("begin the waiter's transaction: %v", err)
		}
		defer func() { _ = waiter.Rollback(context.Background()) }()
		answered := make(chan error, 1)
		go func() {
			_, err := waiter.Exec(writing, waiting+` where id = 1`)
			answered <- err
		}()
		awaitLockWait(t, ctx, database, waiting)
		testwait.Quiet(t, "the waiter's update", answered, lockHeldPastEveryBound,
			"the update waits on Postgres's row lock, which this process sees only by the update's answer: an answer while the holder still holds the row is a bound that ended the wait")
		if err := holder.Commit(holding); err != nil {
			t.Fatalf("commit the holder: %v", err)
		}
		if err := testwait.Receive(t, "the waiter's update once the row lock is released", answered); err != nil {
			t.Fatalf("the update that waited %v for the row lock: %v, want it to take the lock and run", lockHeldPastEveryBound, err)
		}
		if err := waiter.Commit(writing); err != nil {
			t.Fatalf("commit the waiter: %v", err)
		}
		var value int
		if err := database.Pool.QueryRow(ctx, `select value from unbounded_row_lock where id = 1`).Scan(&value); err != nil || value != 11 {
			t.Fatalf("the row reads %d (error %v), want 11: the holder's write and then the waiter's", value, err)
		}
	})

	t.Run("an owner lock on the request pool waits for as long as it is held", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		database, owners := openFleetStore(t)
		holding := poolguard.WithTransactionTracking(ctx)
		holder, err := database.Pool.Begin(holding)
		if err != nil {
			t.Fatalf("begin the holder's transaction: %v", err)
		}
		defer func() { _ = holder.Rollback(context.Background()) }()
		if err := LockOwner(holding, holder, owners.issueA); err != nil {
			t.Fatalf("the holder takes the owner lock: %v", err)
		}

		writing := poolguard.WithTransactionTracking(ctx)
		waiter, err := database.Pool.Begin(writing)
		if err != nil {
			t.Fatalf("begin the waiter's transaction: %v", err)
		}
		defer func() { _ = waiter.Rollback(context.Background()) }()
		answered := make(chan error, 1)
		go func() { answered <- LockOwner(writing, waiter, owners.issueA) }()
		testwait.Until(t, "the waiter's owner lock to wait for the holder's (the advisory lock waits last counted)", func() (int, bool) {
			var waiting int
			if err := database.Pool.QueryRow(ctx, `
				select count(*) from pg_stat_activity
				where datname = current_database() and `+lockwaittest.WaitingOn("advisory")+`
			`).Scan(&waiting); err != nil {
				t.Fatalf("count the advisory lock waits: %v", err)
			}
			return waiting, waiting == 1
		})
		testwait.Quiet(t, "the waiter's owner lock", answered, lockHeldPastEveryBound,
			"the owner lock waits on Postgres's advisory lock, which this process sees only by LockOwner's answer: an answer while the holder still holds the lock is a bound that ended the wait")
		if err := holder.Commit(holding); err != nil {
			t.Fatalf("commit the holder: %v", err)
		}
		if err := testwait.Receive(t, "the waiter's owner lock once the holder's ends", answered); err != nil {
			t.Fatalf("the owner lock that waited %v for its holder: %v, want it taken", lockHeldPastEveryBound, err)
		}
		if err := waiter.Commit(writing); err != nil {
			t.Fatalf("commit the waiter: %v", err)
		}
	})
}
