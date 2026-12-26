package store_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/poolguard"
)

const sessionLockOwnerSQL = `select a.pid, a.state, a.xact_start is null
	from pg_stat_activity a join pg_locks l using (pid)
	where a.datname = current_database() and l.locktype = 'advisory' and l.granted
	and l.database = (select oid from pg_database where datname = current_database())
	and l.classid::bigint = ((hashtextextended($1, 0) >> 32) & 4294967295)
	and l.objid::bigint = (hashtextextended($1, 0) & 4294967295) and l.objsubid = 1`

func sessionLockOwner(t *testing.T, ctx context.Context, pool *store.Pool, key string) uint32 {
	t.Helper()
	var pid uint32
	var state string
	var idle bool
	if err := pool.QueryRow(ctx, sessionLockOwnerSQL, key).Scan(&pid, &state, &idle); err != nil {
		t.Fatalf("read the session holding %q: %v", key, err)
	}
	if state != "idle" || !idle {
		t.Fatalf("the session holding %q has state %q, no transaction %t; want idle with no transaction", key, state, idle)
	}
	return pid
}

func sessionLockRows(t *testing.T, ctx context.Context, pool *store.Pool) []int32 {
	t.Helper()
	var rows []int32
	if err := pool.QueryRow(ctx, `select array(select id from classed_items order by id)`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

func requireSessionKeyFree(t *testing.T, ctx context.Context, pool *store.Pool, key string) {
	t.Helper()
	testwait.Until(t, "session key "+key+" to be free after the callback", func() (bool, bool) {
		tx := begin(t, ctx, pool)
		var free bool
		err := tx.QueryRow(ctx, `select pg_try_advisory_xact_lock(hashtextextended($1, 0))`, key).Scan(&free)
		_ = tx.Rollback(ctx)
		if err != nil {
			t.Fatalf("probe session key %q: %v", key, err)
		}
		return free, free
	})
}

func TestSessionLockBindsCanonicalTransactionsToItsIdleSession(t *testing.T) {
	t.Parallel()
	database, ctx := transactionFixture(t)
	p := storetest.Reopened(t, database, func(config *pgxpool.Config) { config.MaxConns = 4 }).Pool
	ctx = poolguard.WithTransactionTracking(ctx)
	const key = "going_plan_writes:store-same-session"
	if p.Config().MaxConns != 4 || p.Sizes().SessionLocks != 2 {
		t.Fatalf("request capacity %d, gate capacity %d; want 4 and 2", p.Config().MaxConns, p.Sizes().SessionLocks)
	}
	var owner uint32
	if err := p.WithSessionLock(ctx, key, func(scoped context.Context) error {
		owner = sessionLockOwner(t, ctx, database.Pool, key)
		if poolguard.HoldsPooledConnection(scoped) || p.Stat().AcquiredConns() != 0 {
			t.Fatal("preparation holds a shared connection or transaction")
		}
		for i, open := range []func(context.Context) (pgx.Tx, error){
			p.Begin,
			func(c context.Context) (pgx.Tx, error) {
				return p.BeginTx(c, pgx.TxOptions{IsoLevel: pgx.Serializable})
			},
		} {
			tx, err := open(scoped)
			if err != nil {
				return err
			}
			if got := store.BackendPID(tx); got != owner || !poolguard.HoldsPooledConnection(scoped) {
				t.Fatalf("transaction pid %d, held %t; want gate pid %d and held transaction", got, poolguard.HoldsPooledConnection(scoped), owner)
			}
			if err := store.ExecLockWait(scoped, tx, `select pg_advisory_xact_lock(hashtextextended($1, 0))`, key); err != nil {
				return err
			}
			if _, err := p.Begin(poolguard.ForConcurrentWorker(scoped)); !errors.Is(err, poolguard.ErrNestedAcquire) {
				t.Fatalf("second canonical transaction = %v, want nested acquisition refusal", err)
			}
			if _, err := tx.Exec(scoped, writeItem, i+1); err != nil {
				return err
			}
			if err := tx.Commit(scoped); err != nil {
				return err
			}
			if poolguard.HoldsPooledConnection(scoped) {
				t.Fatal("the ended transaction left the poolguard hold set")
			}
			if got := sessionLockOwner(t, ctx, database.Pool, key); got != owner {
				t.Fatalf("the lock moved from session %d to %d", owner, got)
			}
		}
		snapshot, err := p.Snapshot(scoped)
		if err != nil {
			return err
		}
		if store.BackendPID(snapshot) != owner {
			t.Fatal("Snapshot escaped the lock-owning session")
		}
		var isolation, readOnly string
		if err := snapshot.QueryRow(scoped, `select current_setting('transaction_isolation'), current_setting('transaction_read_only')`).Scan(&isolation, &readOnly); err != nil {
			return err
		}
		if isolation != "repeatable read" || readOnly != "on" {
			t.Fatalf("Snapshot options = %q, %q", isolation, readOnly)
		}
		if _, err := snapshot.Exec(scoped, writeItem, 99); err == nil {
			t.Fatal("Snapshot accepted a write")
		}
		return snapshot.Rollback(scoped)
	}); err != nil {
		t.Fatal(err)
	}
	if got := sessionLockRows(t, ctx, database.Pool); !slices.Equal(got, []int32{1, 2}) {
		t.Fatalf("stored rows %v, want [1 2]", got)
	}
	requireSessionKeyFree(t, ctx, database.Pool, key)
}

func TestSessionLockSessionLossCannotBeginOrCommitAndFreshOwnerCanWrite(t *testing.T) {
	t.Parallel()
	for _, afterSQL := range []bool{false, true} {
		t.Run(fmt.Sprintf("after SQL %t", afterSQL), func(t *testing.T) {
			database, ctx := transactionFixture(t)
			const key = "going_plan_writes:store-session-loss"
			var oldPID uint32
			err := database.Pool.WithSessionLock(ctx, key, func(scoped context.Context) error {
				oldPID = sessionLockOwner(t, ctx, database.Pool, key)
				var tx pgx.Tx
				if afterSQL {
					var err error
					tx, err = database.Pool.Begin(scoped)
					if err != nil {
						return err
					}
					defer tx.Rollback(ctx)
					if _, err := tx.Exec(scoped, writeItem, 1); err != nil {
						return err
					}
					if _, err := tx.Exec(scoped, writeBookkeeping, "lost-scope"); err != nil {
						return err
					}
				}
				var killed bool
				if err := database.Pool.QueryRow(ctx, `select pg_terminate_backend($1, 5000)`, oldPID).Scan(&killed); err != nil || !killed {
					t.Fatalf("terminate gate backend %d: %t, %v", oldPID, killed, err)
				}
				if afterSQL {
					return tx.Commit(context.WithoutCancel(scoped))
				}
				var err error
				tx, err = database.Pool.Begin(context.WithoutCancel(scoped))
				if err == nil {
					_ = tx.Rollback(ctx)
					t.Fatal("BEGIN fell back to a new connection after the lock session died")
				}
				return err
			})
			if err == nil {
				t.Fatal("the operation answered success after its gate session died")
			}
			if rows := sessionLockRows(t, ctx, database.Pool); len(rows) != 0 {
				t.Fatalf("lost session stored effects %v", rows)
			}
			var landed bool
			if err := database.Pool.QueryRow(ctx, `select exists(select from request_keys where login='fixture' and idempotency_key='lost-scope')`).Scan(&landed); err != nil || landed {
				t.Fatalf("lost session landing = %t, %v", landed, err)
			}
			if err := database.Pool.WithSessionLock(ctx, key, func(fresh context.Context) error {
				tx := begin(t, fresh, database.Pool)
				if store.BackendPID(tx) == oldPID {
					t.Fatal("fresh owner reused the terminated backend")
				}
				execute(t, fresh, tx, writeItem, 2)
				return tx.Commit(fresh)
			}); err != nil {
				t.Fatal(err)
			}
			if rows := sessionLockRows(t, ctx, database.Pool); !slices.Equal(rows, []int32{2}) {
				t.Fatalf("fresh owner stored %v, want [2]", rows)
			}
		})
	}
}

func TestSessionLockReturnInvalidatesContextAndRollsBackRetainedTransaction(t *testing.T) {
	t.Parallel()
	database, ctx := transactionFixture(t)
	const key = "going_plan_writes:store-retained"
	var escaped context.Context
	var retained pgx.Tx
	var owner uint32
	err := database.Pool.WithSessionLock(ctx, key, func(scoped context.Context) error {
		escaped = context.WithoutCancel(scoped)
		owner = sessionLockOwner(t, ctx, database.Pool, key)
		retained = begin(t, scoped, database.Pool)
		execute(t, scoped, retained, writeItem, 1)
		return nil
	})
	if err == nil {
		t.Fatal("returning with an unclosed transaction answered success")
	}
	if err := retained.Commit(ctx); err == nil {
		t.Fatal("retained transaction committed after callback return")
	}
	if _, err := database.Pool.Begin(escaped); err == nil {
		t.Fatal("escaped callback context opened a new transaction")
	}
	if _, err := database.Pool.Exec(escaped, writeItem, 2); err == nil {
		t.Fatal("escaped callback context sent a bare write")
	}
	if rows := sessionLockRows(t, ctx, database.Pool); len(rows) != 0 {
		t.Fatalf("retained transaction stored %v", rows)
	}
	requireSessionKeyFree(t, ctx, database.Pool, key)
	if err := database.Pool.WithSessionLock(ctx, key, func(scoped context.Context) error {
		tx := begin(t, scoped, database.Pool)
		if store.BackendPID(tx) == owner {
			t.Fatal("an unclosed transaction returned its retired session for reuse")
		}
		execute(t, scoped, tx, writeItem, 3)
		return tx.Commit(scoped)
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSessionLockCancellationRefusesDetachedContextAndReleasesTheSession(t *testing.T) {
	t.Parallel()
	database, ctx := transactionFixture(t)
	cancelled, cancel := context.WithCancel(ctx)
	defer cancel()
	const key = "going_plan_writes:store-cancel"
	err := database.Pool.WithSessionLock(cancelled, key, func(scoped context.Context) error {
		tx := begin(t, scoped, database.Pool)
		execute(t, scoped, tx, writeItem, 1)
		cancel()
		if err := tx.Commit(context.WithoutCancel(scoped)); !errors.Is(err, context.Canceled) {
			t.Fatalf("commit after cancellation = %v, want context.Canceled", err)
		} else {
			var before *store.BeforeCommitError
			if !errors.As(err, &before) {
				t.Fatalf("cancelled commit did not report a COMMIT that was never sent: %v", err)
			}
		}
		if _, err := database.Pool.Begin(context.WithoutCancel(scoped)); !errors.Is(err, context.Canceled) {
			t.Fatalf("BEGIN through WithoutCancel = %v, want context.Canceled", err)
		}
		return scoped.Err()
	})
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("cancelled gate = %v, want context.Canceled", err)
	}
	if rows := sessionLockRows(t, ctx, database.Pool); len(rows) != 0 {
		t.Fatalf("cancelled scope stored %v", rows)
	}
	requireSessionKeyFree(t, ctx, database.Pool, key)
	if err := database.Pool.WithSessionLock(ctx, key, func(scoped context.Context) error {
		_ = sessionLockOwner(t, ctx, database.Pool, key)
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSessionLockRefusesRawAndBareWritesBeforeSend(t *testing.T) {
	t.Parallel()
	database, ctx := transactionFixture(t)
	sent := new(storetest.SentStatements)
	p := storetest.SentStore(t, database, sent).Pool
	other, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Release()
	if err := p.WithSessionLock(ctx, "going_plan_writes:store-refusals", func(scoped context.Context) error {
		before := len(sent.Statements())
		refused := func(name string, err error) {
			t.Helper()
			if err == nil {
				t.Fatalf("%s accepted an unguarded operation", name)
			}
		}
		_, err := p.Acquire(scoped)
		refused("Acquire", err)
		refused("AcquireFunc", p.AcquireFunc(scoped, func(*pgxpool.Conn) error {
			t.Fatal("AcquireFunc exposed a raw connection")
			return nil
		}))
		if idle := p.AcquireAllIdle(scoped); len(idle) != 0 {
			for _, conn := range idle {
				conn.Release()
			}
			t.Fatal("AcquireAllIdle exposed raw connections")
		}
		_, err = store.BeginOn(scoped, other, pgx.TxOptions{})
		refused("BeginOn", err)
		_, err = p.Listener(scoped)
		refused("Listener", err)
		_, err = p.Dedicated(scoped, "session-lock-test")
		refused("Dedicated", err)
		_, err = database.Pool.Begin(scoped)
		refused("Begin on another pool", err)
		_, err = p.Exec(scoped, writeItem, 1)
		refused("Exec", err)
		_, err = p.Query(scoped, `insert into classed_items values (2) returning id`)
		refused("Query", err)
		refused("QueryRow", p.QueryRow(scoped, `insert into classed_items values (3) returning id`).Scan(new(int)))
		_, err = p.Exec(scoped, writeBookkeeping, "bare-landing")
		refused("bookkeeping", err)
		var batch pgx.Batch
		batch.Queue(`select 1`)
		batch.Queue(writeItem, 4)
		refused("SendBatch", p.SendBatch(scoped, &batch).Close())
		_, err = p.CopyFrom(scoped, pgx.Identifier{"classed_items"}, []string{"id"}, pgx.CopyFromRows([][]any{{5}}))
		refused("CopyFrom", err)
		_, err = p.BeginTx(scoped, pgx.TxOptions{BeginQuery: "begin"})
		refused("custom BEGIN", err)
		_, err = p.BeginTx(scoped, pgx.TxOptions{CommitQuery: "commit"})
		refused("custom COMMIT", err)
		if got := sent.Statements()[before:]; len(got) != 0 {
			t.Fatalf("refused scoped operations reached PostgreSQL: %+v", got)
		}
		var one int
		if err := p.QueryRow(scoped, `select 1`).Scan(&one); err != nil || one != 1 {
			return fmt.Errorf("ordinary shared read: %d, %w", one, err)
		}
		rooms, err := p.Rooms()
		if err != nil {
			return err
		}
		read, err := store.SnapshotOn(scoped, rooms)
		if err != nil {
			return err
		}
		defer read.Rollback(ctx)
		if err := read.QueryRow(scoped, `select 1`).Scan(&one); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if rows := sessionLockRows(t, ctx, database.Pool); len(rows) != 0 {
		t.Fatalf("refused writes stored %v", rows)
	}
}

func TestSessionLockExplicitAttemptDetachmentKeepsIndependentAccounting(t *testing.T) {
	t.Parallel()
	database, ctx := transactionFixture(t)
	request, attempt := store.WithAttempt(ctx)
	var hooks int
	request = store.WithBeforeCommit(request, func(context.Context, pgx.Tx) error { hooks++; return nil })
	request = store.WithBeforeRequestWriteCommit(request, func(context.Context, pgx.Tx) error { hooks++; return nil })
	var detached []context.Context
	if err := database.Pool.WithSessionLock(request, "going_plan_writes:store-aside", func(scoped context.Context) error {
		owner := sessionLockOwner(t, ctx, database.Pool, "going_plan_writes:store-aside")
		for i, detach := range []func(context.Context) context.Context{store.WithoutAttempt, store.AsideFromAttempt} {
			c := detach(scoped)
			detached = append(detached, context.WithoutCancel(c))
			if store.AttemptFrom(c) != nil {
				t.Fatal("explicit detached work retained the attempt")
			}
			if (store.RoomWaitAttempt(c) == attempt) != (i == 1) {
				t.Fatal("detachment changed the room recovery accounting")
			}
			tx := begin(t, c, database.Pool)
			if store.BackendPID(tx) == owner {
				t.Fatal("explicit detached work borrowed the gate session")
			}
			execute(t, c, tx, writeItem, i+1)
			commit(t, c, tx)
		}
		if hooks != 0 || attempt.MadeDurable() || attempt.WritingTransactions() != 0 {
			t.Fatal("independent writes changed the request's hooks or attempt accounting")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	for i, c := range detached {
		tx := begin(t, c, database.Pool)
		execute(t, c, tx, writeItem, i+3)
		commit(t, c, tx)
	}
	if rows := sessionLockRows(t, ctx, database.Pool); !slices.Equal(rows, []int32{1, 2, 3, 4}) {
		t.Fatalf("independent writes stored %v", rows)
	}
}

func TestSessionLockConflictRetryKeepsSessionHooksAndStatementRecord(t *testing.T) {
	t.Parallel()
	database, ctx := transactionFixture(t)
	const key = "going_plan_writes:store-conflict"
	var records []store.RanStatement
	var hooks, requestHooks int
	if err := database.Pool.WithSessionLock(ctx, key, func(scoped context.Context) error {
		owner := sessionLockOwner(t, ctx, database.Pool, key)
		for i := range 2 {
			attemptCtx, attempt := store.WithAttempt(scoped)
			attemptCtx = store.ObserveStatements(attemptCtx, func(s store.RanStatement) { records = append(records, s) })
			attemptCtx = store.WithBeforeCommit(attemptCtx, func(hookCtx context.Context, tx pgx.Tx) error {
				hooks++
				if store.AttemptFrom(hookCtx) != attempt || store.BackendPID(tx) != owner {
					t.Fatal("commit hook lost its attempt or session")
				}
				if _, err := database.Pool.Exec(hookCtx, writeItem, 9); err == nil {
					t.Fatal("commit hook escaped its scoped binding through a bare write")
				}
				return nil
			})
			attemptCtx = store.WithBeforeRequestWriteCommit(attemptCtx, func(hookCtx context.Context, tx pgx.Tx) error {
				requestHooks++
				_, err := tx.Exec(hookCtx, writeBookkeeping, "retry-landing")
				return err
			})
			if i == 0 {
				if err := attempt.SetConflictFault(store.ConflictFault{Place: store.CommitConflict, SQLState: "40001"}); err != nil {
					return err
				}
			}
			tx := begin(t, attemptCtx, database.Pool)
			if store.BackendPID(tx) != owner {
				t.Fatal("retry changed the lock-owning session")
			}
			execute(t, attemptCtx, tx, writeItem, 1)
			err := tx.Commit(ctx)
			if i == 0 {
				var pg *pgconn.PgError
				if !errors.As(err, &pg) || pg.Code != "40001" || !attempt.RefusedWith(err) || attempt.MadeDurable() {
					t.Fatalf("conflicting commit = %v, durable %t, refusals %+v", err, attempt.MadeDurable(), attempt.Refusals())
				}
				if rows := sessionLockRows(t, ctx, database.Pool); len(rows) != 0 {
					t.Fatalf("conflicting attempt stored %v", rows)
				}
				if got := sessionLockOwner(t, ctx, database.Pool, key); got != owner {
					t.Fatalf("rollback released the gate session %d, got %d", owner, got)
				}
			} else if err != nil || !attempt.MadeDurable() || attempt.WritingTransactions() != 1 {
				t.Fatalf("retry = %v, durable %t, writing transactions %d", err, attempt.MadeDurable(), attempt.WritingTransactions())
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if hooks != 2 || requestHooks != 2 {
		t.Fatalf("hooks = %d, request hooks = %d, want 2 each", hooks, requestHooks)
	}
	if got := slices.DeleteFunc(records, func(s store.RanStatement) bool { return s.Class != store.Write }); len(got) != 2 || got[0].SQL != writeItem || got[1].SQL != writeItem {
		t.Fatalf("classified domain writes %+v, want both attempts", records)
	}
	if rows := sessionLockRows(t, ctx, database.Pool); !slices.Equal(rows, []int32{1}) {
		t.Fatalf("retry stored %v, want [1]", rows)
	}
}

type sessionLockTryTracer struct {
	tried chan struct{}
}

func (s *sessionLockTryTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "pg_try_advisory_lock") {
		select {
		case s.tried <- struct{}{}:
		default:
		}
	}
	return ctx
}

func (*sessionLockTryTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestSessionLockSameKeyWaitersLeaveConnectionsForUnrelatedRunsAcrossPools(t *testing.T) {
	t.Parallel()
	database, ctx := transactionFixture(t)
	tracer := &sessionLockTryTracer{tried: make(chan struct{}, 32)}
	second := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns = 4
		config.ConnConfig.Tracer = tracer
	}).Pool
	const key = "going_plan_writes:store-contention"
	entered := make(chan struct{})
	release := make(chan struct{})
	letGo := sync.OnceFunc(func() { close(release) })
	defer letGo()
	ownerDone := make(chan error, 1)
	go func() {
		ownerDone <- database.Pool.WithSessionLock(ctx, key, func(context.Context) error {
			close(entered)
			<-release
			return nil
		})
	}()
	testwait.Receive(t, "the first run to own the session lock", entered)
	waitCtx, stopWaiters := context.WithCancel(ctx)
	defer stopWaiters()
	waiters := make(chan error, 12)
	for i := range 12 {
		pool := database.Pool
		if i%2 != 0 {
			pool = second
		}
		go func() {
			waiters <- pool.WithSessionLock(waitCtx, key, func(context.Context) error {
				return errors.New("same-key waiter entered before cancellation")
			})
		}()
	}
	testwait.Receive(t, "the other pool to try the already held cross-process key", tracer.tried)
	for _, pool := range []*store.Pool{database.Pool, second} {
		if err := pool.WithSessionLock(ctx, key+":other", func(scoped context.Context) error {
			_ = sessionLockOwner(t, ctx, database.Pool, key)
			tx := begin(t, scoped, pool)
			return tx.Rollback(scoped)
		}); err != nil {
			t.Fatalf("another run could not progress beside same-key contention: %v", err)
		}
		if pool.Stat().AcquiredConns() != 0 {
			t.Fatal("a session gate or its waiters hold a shared request connection")
		}
	}
	stopWaiters()
	for range 12 {
		if err := testwait.Receive(t, "a cancelled same-key waiter", waiters); !errors.Is(err, context.Canceled) {
			t.Fatalf("same-key waiter = %v, want context.Canceled", err)
		}
	}
	letGo()
	if err := testwait.Receive(t, "the owner to release its session", ownerDone); err != nil {
		t.Fatal(err)
	}
	if err := second.WithSessionLock(ctx, key, func(context.Context) error { return nil }); err != nil {
		t.Fatalf("fresh owner after contention: %v", err)
	}
}

func TestSessionLockKeepsSnapshotCutAndBeginOptionRefusals(t *testing.T) {
	t.Parallel()
	database, ctx := transactionFixture(t)
	cut, err := asof.ParseCut("2026-10-01T00:00:00Z")
	if err != nil {
		t.Fatal(err)
	}
	if err := database.Pool.WithSessionLock(asof.WithCut(ctx, cut), "going_plan_writes:store-cut", func(context.Context) error {
		t.Fatal("a cut acquired a session advisory lock")
		return nil
	}); err == nil {
		t.Fatal("WithSessionLock at a cut answered success")
	}
	if err := database.Pool.WithSessionLock(ctx, "going_plan_writes:store-cut", func(scoped context.Context) error {
		tx, err := database.Pool.BeginTx(asof.WithCut(scoped, cut), pgx.TxOptions{AccessMode: pgx.ReadWrite})
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		var readOnly string
		if err := tx.QueryRow(scoped, `show transaction_read_only`).Scan(&readOnly); err != nil || readOnly != "on" {
			return fmt.Errorf("cut read-only setting %q: %v", readOnly, err)
		}
		if _, err := tx.Exec(scoped, writeItem, 1); err == nil {
			t.Fatal("the scoped cut accepted a write")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}

func TestSessionLockRefusesSessionAdvisoryMutationAndPanicReleasesKey(t *testing.T) {
	t.Parallel()
	database, ctx := transactionFixture(t)
	const key = "going_plan_writes:store-cleanup"
	probe, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer probe.Release()
	if err := database.Pool.WithSessionLock(ctx, key, func(scoped context.Context) error {
		tx := begin(t, scoped, database.Pool)
		for _, row := range []struct {
			sql  string
			args []any
		}{
			{`select pg_advisory_lock(hashtextextended($1, 0))`, []any{key}},
			{`select pg_catalog.pg_advisory_lock_shared(hashtextextended($1, 0))`, []any{key}},
			{`select "pg_catalog"."pg_try_advisory_lock"(hashtextextended($1, 0))`, []any{key}},
			{`select PG_TRY_ADVISORY_LOCK_SHARED(hashtextextended($1, 0))`, []any{key}},
			{`select pg_advisory_unlock(hashtextextended($1, 0))`, []any{key}},
			{`select pg_catalog."pg_advisory_unlock_shared"(hashtextextended($1, 0))`, []any{key}},
			{sql: `select pg_advisory_unlock_all()`},
		} {
			_, err := tx.Exec(scoped, row.sql, row.args...)
			var refused *store.RefusedMethodError
			if !errors.As(err, &refused) {
				t.Errorf("scoped session mutation refusal for %s: %v", row.sql, err)
			}
			var batch pgx.Batch
			batch.Queue(row.sql, row.args...)
			if err := tx.SendBatch(scoped, &batch).Close(); !errors.As(err, &refused) {
				t.Errorf("scoped batch session mutation refusal for %s: %v", row.sql, err)
			}
		}
		child := begin(t, scoped, tx)
		if _, err := child.Exec(scoped, `select pg_advisory_unlock_all()`); err == nil {
			t.Error("savepoint accepted a session advisory mutation")
		}
		if err := child.Rollback(scoped); err != nil {
			return err
		}
		if err := store.ExecLockWait(scoped, tx, `select pg_advisory_xact_lock(hashtextextended($1, 0))`, key); err != nil {
			return err
		}
		if err := tx.Rollback(scoped); err != nil {
			return err
		}
		var free bool
		if err := probe.QueryRow(ctx, `select pg_try_advisory_lock(hashtextextended($1, 0))`, key).Scan(&free); err != nil {
			return err
		}
		if free {
			_, _ = probe.Exec(ctx, `select pg_advisory_unlock(hashtextextended($1, 0))`, key)
			t.Fatal("scoped SQL released the gate during the callback")
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	var free bool
	if err := probe.QueryRow(ctx, `select pg_try_advisory_lock(hashtextextended($1, 0))`, key).Scan(&free); err != nil || !free {
		t.Fatalf("session mutations leaked an extra lock after return: %t, %v", free, err)
	}
	if _, err := probe.Exec(ctx, `select pg_advisory_unlock(hashtextextended($1, 0))`, key); err != nil {
		t.Fatal(err)
	}
	panicValue := errors.New("session lock callback panic")
	var recovered any
	func() {
		defer func() { recovered = recover() }()
		_ = database.Pool.WithSessionLock(ctx, key, func(scoped context.Context) error {
			tx := begin(t, scoped, database.Pool)
			execute(t, scoped, tx, writeItem, 99)
			panic(panicValue)
		})
	}()
	if recovered != panicValue {
		t.Fatalf("recovered %v, want the callback's panic", recovered)
	}
	requireSessionKeyFree(t, ctx, database.Pool, key)
	if rows := sessionLockRows(t, ctx, database.Pool); len(rows) != 0 {
		t.Fatalf("panic stored %v", rows)
	}
}

type sessionLockStatementLatch struct {
	sql     string
	entered chan context.Context
	resume  <-chan struct{}
}

func (l *sessionLockStatementLatch) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if data.SQL == l.sql {
		select {
		case l.entered <- ctx:
		default:
		}
		<-l.resume
	}
	return ctx
}

func (*sessionLockStatementLatch) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestSessionLockRetainedDriverStatementCannotWriteAfterReturn(t *testing.T) {
	t.Parallel()
	database, ctx := transactionFixture(t)
	const sql = `insert into classed_items values (71) /* retained */`
	resume := make(chan struct{})
	letGo := sync.OnceFunc(func() { close(resume) })
	defer letGo()
	latch := &sessionLockStatementLatch{sql: sql, entered: make(chan context.Context, 1), resume: resume}
	p := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns = 4
		config.ConnConfig.Tracer = latch
	}).Pool
	request, attempt := store.WithAttempt(ctx)
	hooks := 0
	request = store.WithBeforeCommit(request, func(context.Context, pgx.Tx) error { hooks++; return nil })
	late := make(chan error, 1)
	var driverCtx context.Context
	const key = "going_plan_writes:retained-driver"
	err := p.WithSessionLock(request, key, func(scoped context.Context) error {
		tx := begin(t, scoped, p)
		go func() {
			_, err := tx.Exec(context.WithoutCancel(scoped), sql)
			late <- err
		}()
		driverCtx = testwait.Receive(t, "the retained INSERT to pass pgx's transaction check", latch.entered)
		return nil
	})
	if err == nil {
		t.Fatal("the callback returned with retained transaction work and no error")
	}
	if driverCtx.Err() == nil {
		t.Error("callback return did not cancel the already-admitted driver operation")
	}
	if err := p.WithSessionLock(ctx, key, func(context.Context) error {
		requireSessionKeyFree(t, ctx, database.Pool, key+":other")
		return p.WithSessionLock(ctx, key+":other", func(second context.Context) error {
			tx := begin(t, second, p)
			execute(t, second, tx, writeItem, 72)
			return tx.Commit(second)
		})
	}); err != nil {
		t.Fatalf("fresh owners waited on an abandoned driver: %v", err)
	}
	letGo()
	lateErr := testwait.Receive(t, "the retained INSERT after its gate was released", late)
	if lateErr == nil {
		t.Error("retained INSERT wrote after callback return")
	}
	if rows := sessionLockRows(t, ctx, database.Pool); !slices.Equal(rows, []int32{72}) {
		t.Fatalf("stored rows after retained driver resumed: %v, want [72]", rows)
	}
	if hooks != 0 || attempt.MadeDurable() {
		t.Fatalf("retained driver changed commit accounting: hooks %d, durable %t", hooks, attempt.MadeDurable())
	}
}

func TestSessionLockCancellationAtDriverCommitCannotLand(t *testing.T) {
	t.Parallel()
	for _, detached := range []bool{false, true} {
		t.Run(fmt.Sprintf("WithoutCancel %t", detached), func(t *testing.T) {
			database, ctx := transactionFixture(t)
			resume := make(chan struct{})
			letGo := sync.OnceFunc(func() { close(resume) })
			defer letGo()
			latch := &sessionLockStatementLatch{sql: "commit", entered: make(chan context.Context, 1), resume: resume}
			p := storetest.Reopened(t, database, func(config *pgxpool.Config) {
				config.MaxConns = 4
				config.ConnConfig.Tracer = latch
			}).Pool
			scopedParent, cancel := context.WithCancel(ctx)
			defer cancel()
			const key = "going_plan_writes:driver-commit"
			err := p.WithSessionLock(scopedParent, key, func(scoped context.Context) error {
				tx := begin(t, scoped, p)
				execute(t, scoped, tx, writeItem, 73)
				commitCtx := context.Background()
				if detached {
					commitCtx = context.WithoutCancel(scoped)
				}
				answer := make(chan error, 1)
				go func() { answer <- tx.Commit(commitCtx) }()
				driverCtx := testwait.Receive(t, "COMMIT to reach the driver after the last store check", latch.entered)
				cancel()
				if driverCtx.Err() == nil {
					t.Error("scope cancellation did not cancel the admitted driver COMMIT")
				}
				letGo()
				commitErr := testwait.Receive(t, "COMMIT after cancellation at its driver boundary", answer)
				if commitErr == nil {
					t.Error("COMMIT landed after cancellation at its driver boundary")
				}
				return commitErr
			})
			if err == nil {
				t.Error("cancelled operation answered success")
			}
			if rows := sessionLockRows(t, ctx, database.Pool); len(rows) != 0 {
				t.Fatalf("cancelled driver COMMIT stored %v", rows)
			}
			requireSessionKeyFree(t, ctx, database.Pool, key)
			if err := database.Pool.WithSessionLock(ctx, key, func(context.Context) error { return nil }); err != nil {
				t.Fatalf("fresh owner after cancelled COMMIT: %v", err)
			}
		})
	}
}

func TestSessionLockCancelledEndReleasesTrackingBeforeDetachedCleanup(t *testing.T) {
	t.Parallel()
	for _, commit := range []bool{false, true} {
		t.Run(fmt.Sprintf("commit %t", commit), func(t *testing.T) {
			database, ctx := transactionFixture(t)
			destroyed := make(chan struct{}, 1)
			p := storetest.Reopened(t, database, func(config *pgxpool.Config) {
				config.BeforeClose = func(conn *pgx.Conn) {
					if conn.Config().RuntimeParams["application_name"] == "dispatch-session-locks" {
						select {
						case destroyed <- struct{}{}:
						default:
						}
					}
				}
			}).Pool
			tracked, cancel := context.WithCancel(poolguard.WithTransactionTracking(ctx))
			defer cancel()
			const key = "going_plan_writes:cancelled-end"
			err := p.WithSessionLock(tracked, key, func(scoped context.Context) error {
				tx := begin(t, scoped, p)
				execute(t, scoped, tx, writeItem, 1)
				cancel()
				var endErr error
				if commit {
					endErr = tx.Commit(context.WithoutCancel(scoped))
				} else {
					endErr = tx.Rollback(context.WithoutCancel(scoped))
				}
				if !errors.Is(endErr, context.Canceled) {
					t.Fatalf("cancelled end returned %v", endErr)
				}
				if poolguard.HoldsPooledConnection(scoped) {
					t.Fatal("cancelled transaction end kept the request's pooled-connection hold")
				}
				cleanup := context.WithoutCancel(store.WithoutAttempt(scoped))
				if _, err := p.Exec(cleanup, writeItem, 2); err != nil {
					t.Fatalf("detached cleanup after cancelled transaction end: %v", err)
				}
				return context.Canceled
			})
			if err != context.Canceled {
				t.Fatalf("cancelled callback acquired a spurious cleanup error: %v", err)
			}
			testwait.Receive(t, "the retired idle session to be destroyed through its pool", destroyed)
			requireSessionKeyFree(t, ctx, database.Pool, key)
			if rows := sessionLockRows(t, ctx, database.Pool); !slices.Equal(rows, []int32{2}) {
				t.Fatalf("cancelled transaction and detached cleanup stored %v, want [2]", rows)
			}
		})
	}
}
