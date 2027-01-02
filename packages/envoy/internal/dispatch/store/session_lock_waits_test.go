package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/aborttest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A GitHub GraphQL request waits for its installation's slot past the role's default
// statement_timeout (Pool.TakeGraphQLSlot): a request of another process keeps the slot until it
// has processed GitHub's response. Each side takes the slot through a pool of its own, as two
// processes do, since a second request of one pool waits at a local gate and sends no statement.
// The holder lets go lockWaitPastTheDefault after the other side's session queued behind it, and
// that side then holds the slot.
//
//nolint:paralleltest // each statement of both sides runs under the 200 ms role default it gives its database (lockWaitRoleDefault, testdb.WithRoleStatementTimeout), a wall-clock bound parallel tests' load could push a statement around the wait past.
func TestAGraphQLSlotWaitsPastTheRolesDefault(t *testing.T) {
	ctx := context.Background()
	const installation = int64(7287)
	s := openEmptyTestStore(t)
	setLockWaitRoleDefault(t, s, lockWaitRoleDefault)
	holding, waiting := lanePool(t, s), lanePool(t, s)
	lane, err := waiting.githubGraphQLPool(false)
	if err != nil {
		t.Fatalf("open the waiter's lane: %v", err)
	}
	conn, err := lane.Acquire(ctx)
	if err != nil {
		t.Fatalf("take the lane's connection: %v", err)
	}
	testdb.Warm(t, conn, func(_ context.Context, tx pgx.Tx) error {
		lockWaitTimeoutIn(t, tx)
		return nil
	})
	reading := beginLockWaitSide(t, conn, "read the lane's default")
	before := lockWaitTimeoutIn(t, reading)
	if err := reading.Rollback(ctx); err != nil {
		t.Fatalf("end the read of the lane's default: %v", err)
	}
	conn.Release()
	if before != lockWaitRoleDefault {
		t.Fatalf("a session of the lane starts at statement_timeout %s, want the role's default %s, or this test reads nothing", before, lockWaitRoleDefault)
	}

	release, err := holding.TakeGraphQLSlot(ctx, installation, false)
	if err != nil {
		t.Fatalf("hold the slot: %v", err)
	}
	letGo := sync.OnceFunc(release)
	t.Cleanup(letGo)
	waited := make(chan error, 1)
	go func() {
		taken, err := waiting.TakeGraphQLSlot(ctx, installation, false)
		if err == nil {
			taken()
		}
		waited <- err
	}()
	testwait.UntilBeforeAnswer(t, "the other side to queue behind the held slot", "TakeGraphQLSlot", waited, func() (bool, bool) {
		var queued bool
		if err := s.Pool.QueryRow(ctx, `
			select exists (select from pg_locks where locktype = 'advisory' and not granted
				and database = (select oid from pg_database where datname = current_database()))
		`).Scan(&queued); err != nil {
			t.Fatalf("read whether the other side queued behind the held slot: %v", err)
		}
		return queued, queued
	})
	testwait.Span(t, lockWaitPastTheDefault, lockWaitSpanWhy)
	letGo()
	if err := testwait.Receive(t, "the other side to take the slot once it was let go", waited); err != nil {
		t.Fatalf("TakeGraphQLSlot answered %v after waiting %s past the role's default of %s, want nil: the wait lifts the session's default statement_timeout",
			err, lockWaitPastTheDefault, lockWaitRoleDefault)
	}
}

func TestASessionLockStatementThatFailsLeavesNoLockOnThePool(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openEmptyTestStore(t)
	if _, err := s.Pool.Exec(ctx, `
		create function try_lock_then_fail(k bigint) returns boolean language plpgsql as $$
		begin
			perform pg_try_advisory_lock(k);
			raise exception 'failed after taking the lock';
		end $$`); err != nil {
		t.Fatalf("create the function that tries a lock and then fails: %v", err)
	}
	config := s.Pool.Config()
	config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
	opened, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open a pool of one connection: %v", err)
	}
	t.Cleanup(opened.Close)
	single := NewPool(opened)
	for _, row := range []struct {
		name string
		key  int64
		take func(*testing.T, context.Context, *pgxpool.Conn, int64) error
	}{
		{name: "a wait (ExecSessionLockWait)", key: 41001, take: func(t *testing.T, ctx context.Context, conn *pgxpool.Conn, key int64) error {
			t.Helper()
			if _, err := conn.Exec(ctx, `select pg_catalog.pg_advisory_lock($1::pg_catalog.int8)`, key); err != nil {
				t.Fatalf("take the first session advisory lock: %v", err)
			}
			holding := lockWaitConnection(t, s.Pool)
			if _, err := holding.Exec(ctx, `select pg_catalog.pg_advisory_lock($1::pg_catalog.int8)`, key+1); err != nil {
				t.Fatalf("hold the second advisory lock: %v", err)
			}
			defer func() { _, _ = holding.Exec(ctx, `select pg_catalog.pg_advisory_unlock($1::pg_catalog.int8)`, key+1) }()
			waited := make(chan error, 1)
			raw := conn.Conn()
			pid := raw.PgConn().PID()
			t.Cleanup(func() { _ = raw.Close(context.Background()) })
			go func() {
				waited <- ExecSessionLockWait(ctx, conn.Conn(), `select pg_catalog.pg_advisory_lock($1::pg_catalog.int8)`, key+1)
			}()
			testwait.Until(t, "the session to hold the first lock and wait for the second", func() (bool, bool) {
				select {
				case err := <-waited:
					t.Fatalf("the session answered %v before its first lock was granted", err)
				default:
				}
				var granted, queued bool
				if err := s.Pool.QueryRow(ctx, `select
					exists (select 1 from pg_catalog.pg_locks where pid = $1::pg_catalog.int4 and locktype = 'advisory'
						and classid = 0 and objid = $2::pg_catalog.int8 and objsubid = 1 and granted),
					exists (select 1 from pg_catalog.pg_locks where pid = $1::pg_catalog.int4 and locktype = 'advisory'
						and classid = 0 and objid = $3::pg_catalog.int8 and objsubid = 1 and not granted)
						and $4::pg_catalog.int4 = any(pg_catalog.pg_blocking_pids($1::pg_catalog.int4))`,
					pid, key, key+1, holding.Conn().PgConn().PID()).Scan(&granted, &queued); err != nil {
					t.Fatalf("read the granted and waiting session locks: %v", err)
				}
				return granted && queued, granted && queued
			})
			var canceled bool
			if err := s.Pool.QueryRow(ctx, `select pg_catalog.pg_cancel_backend($1::pg_catalog.int4)`, pid).Scan(&canceled); err != nil || !canceled {
				t.Fatalf("cancel backend %d from an independent session: sent %t, error %v", pid, canceled, err)
			}
			err := testwait.Receive(t, "the granted session lock's statement to fail on the backend cancel", waited)
			t.Logf("backend %d held its first lock and waited for its second; pg_cancel_backend sent, client context live", pid)
			return err
		}},
		{name: "a try (duty.CloseSession)", key: 41002, take: func(t *testing.T, ctx context.Context, conn *pgxpool.Conn, key int64) error {
			t.Helper()
			var locked bool
			err := conn.QueryRow(ctx, `select try_lock_then_fail($1::pg_catalog.int8)`, key).Scan(&locked)
			if err == nil {
				t.Fatalf("the try answered %t, want its failure after it took the lock", locked)
			}
			return duty.CloseSession(conn.Conn(), err)
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			conn, err := single.Acquire(ctx)
			if err != nil {
				t.Fatalf("take the pool's connection: %v", err)
			}
			t.Cleanup(conn.Release)
			pid := conn.Conn().PgConn().PID()
			err = row.take(t, ctx, conn, row.key)
			state := ReadSQLState(err)
			if row.key == 41001 {
				if !state.Is(pgerrcode.QueryCanceled) || errors.Is(err, context.Canceled) {
					t.Fatalf("the statement answered %v, want PostgreSQL SQLSTATE 57014 with the client context live", err)
				}
				if ctx.Err() != nil {
					t.Fatalf("the client context ended: %v, want it live after PostgreSQL SQLSTATE 57014", ctx.Err())
				}
			} else if !state.Is(pgerrcode.RaiseException) || !strings.Contains(state.PgError().Message, "failed after taking the lock") {
				t.Fatalf("the statement answered %v, want the function's own failure", err)
			}
			t.Logf("backend %d's lock statement failed with PostgreSQL SQLSTATE %s", pid, state.PgError().Code)
			conn.Release()
			if idle := single.Stat().IdleConns(); idle != 0 {
				t.Errorf("release retained failed backend %d idle in the pool (idle=%d), want immediate retirement", pid, idle)
			}
			holders := func() []int32 {
				var pids []int32
				if err := s.Pool.QueryRow(ctx, `
					select coalesce(array_agg(pid), '{}') from pg_locks
					where locktype = 'advisory' and granted and classid = 0 and objid = $1 and objsubid = 1
						and database = (select oid from pg_database where datname = current_database())
				`, row.key).Scan(&pids); err != nil {
					t.Fatalf("read who holds the lock: %v", err)
				}
				return pids
			}
			next, err := single.Acquire(ctx)
			if err != nil {
				t.Fatalf("take the pool's connection again: %v", err)
			}
			again := next.Conn().PgConn().PID()
			next.Release()
			if again == pid {
				t.Fatalf("the pool handed out backend %d again, the session whose statement failed, and backends %v hold its lock: want that session closed", pid, holders())
			}
			aborttest.RequireBackendGone(t, s.Pool, pid)
			testwait.Until(t, "no backend to hold the failed statement's lock", func() (string, bool) {
				held := holders()
				return fmt.Sprintf("backends %v hold it", held), len(held) == 0
			})
		})
	}
}

func TestASessionLockWaitRefusesASessionInsideATransaction(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openEmptyTestStore(t)
	conn, wire := openSessionSenderPool(t, s.Pool.Config())
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a transaction on the connection: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	const key = 41003
	const before = `select 41003`
	if _, err := tx.Exec(ctx, before); err != nil {
		t.Fatalf("leave a known last statement in the transaction: %v", err)
	}
	wire.reset()
	if err := ExecSessionLockWait(ctx, conn.Conn(), `select pg_catalog.pg_advisory_lock($1::pg_catalog.int8)`, key); err == nil || len(wire.snapshot()) != 0 || conn.Conn().IsClosed() {
		t.Fatalf("the transactional session must refuse without sending or closing: error=%v, wire=%x, closed=%t", err, wire.snapshot(), conn.Conn().IsClosed())
	}
	var last string
	if err := s.Pool.QueryRow(ctx, `select query from pg_stat_activity where pid = $1`,
		conn.Conn().PgConn().PID()).Scan(&last); err != nil || last != before {
		t.Fatalf("the refused session last sent %q, error %v; want %q unchanged", last, err, before)
	}
	var held bool
	if err := s.Pool.QueryRow(ctx, `
		select exists (select 1 from pg_locks where locktype = 'advisory' and classid = 0 and objid = $1 and objsubid = 1
			and database = (select oid from pg_database where datname = current_database()))
	`, key).Scan(&held); err != nil {
		t.Fatalf("read whether the lock is held: %v", err)
	}
	if held {
		t.Fatal("the refused wait left its lock held")
	}
	var still uint32
	if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&still); err != nil || still != conn.Conn().PgConn().PID() {
		t.Fatalf("the refused connection no longer runs its transaction on the same backend: pid %d, error %v", still, err)
	}
}

func TestASessionLockWaitRefusesAStatementThatMayDependOnARelation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openEmptyTestStore(t)
	if _, err := s.Pool.Exec(ctx, `create table session_lock_relation (k bigint);
		insert into session_lock_relation values (41008);
		create function session_lock_key() returns bigint language sql as 'select 41008::bigint'`); err != nil {
		t.Fatalf("create the relation and function the refused statements name: %v", err)
	}
	holder, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the table holder's transaction: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `lock table session_lock_relation in access exclusive mode`); err != nil {
		t.Fatalf("hold the relation against cold prepares: %v", err)
	}
	for _, row := range []struct {
		name string
		sql  string
	}{
		{"a named table", `select pg_catalog.pg_advisory_lock(k) from session_lock_relation`},
		{"a qualified clause word", `select pg_catalog.pg_advisory_lock(t.k)
			from (values (1)) v("offset") join (values (1)) w(n)
				on v.offset = w.n, session_lock_relation t`},
		{"a record function's composite descriptor", `select pg_catalog.pg_advisory_lock(k)
			from pg_catalog.jsonb_populate_record(NULL::session_lock_relation, '{"k":41008}')`},
		{"a composite row's field descriptor", `select pg_catalog.pg_advisory_lock((ROW(41008)::session_lock_relation).k)`},
		{"an unknown function", `select pg_catalog.pg_advisory_lock(session_lock_key())`},
	} {
		t.Run(row.name, func(t *testing.T) {
			config := s.Pool.Config()
			config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
			config.ConnConfig.RuntimeParams["statement_timeout"] = "200ms"
			wire := observeSessionLockWire(config)
			opened, err := pgxpool.NewWithConfig(ctx, config)
			if err != nil {
				t.Fatalf("open a fresh pool with a bounded cold prepare: %v", err)
			}
			defer opened.Close()
			conn, err := opened.Acquire(ctx)
			if err != nil {
				t.Fatalf("open the cold session: %v", err)
			}
			defer conn.Release()
			pid := conn.Conn().PgConn().PID()
			const before = `select 41008`
			if _, err := conn.Exec(ctx, before); err != nil {
				t.Fatalf("leave a known last statement on the session: %v", err)
			}
			wire.reset()
			err = ExecSessionLockWait(ctx, conn.Conn(), row.sql)
			var pgErr *pgconn.PgError
			if err == nil || errors.As(err, &pgErr) {
				t.Errorf("the unsafe session lock answered %v, want a pre-send refusal", err)
			}
			if sent := wire.snapshot(); len(sent) != 0 {
				t.Errorf("the refused statement sent protocol bytes: %x", sent)
			}
			var last string
			var locks int
			if err := s.Pool.QueryRow(ctx, `select query,
				(select count(*) from pg_locks where pid = $1 and locktype = 'advisory')
				from pg_stat_activity where pid = $1`, pid).Scan(&last, &locks); err != nil {
				t.Fatalf("read what the refused session sent and locked: %v", err)
			}
			if last != before || locks != 0 {
				t.Errorf("the refused session last sent %q and holds %d advisory locks, want %q and none", last, locks, before)
			}
			var still uint32
			if err := conn.QueryRow(ctx, `select pg_backend_pid()`).Scan(&still); err != nil || still != pid {
				t.Fatalf("the refusal closed its session: pid %d, error %v; want backend %d still usable", still, err, pid)
			}
		})
	}
}

type sessionLockBatchTrace struct {
	queries int
	batches []*pgx.Batch
}

func (trace *sessionLockBatchTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	trace.queries++
	return ctx
}

func (*sessionLockBatchTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (trace *sessionLockBatchTrace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	trace.batches = append(trace.batches, data.Batch)
	return ctx
}

func (*sessionLockBatchTrace) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*sessionLockBatchTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func TestASessionLockWaitTakesTheCallSitesLocks(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openEmptyTestStore(t)
	trace := &sessionLockBatchTrace{}
	if _, err := s.Pool.Exec(ctx, `
		create table public.text (k bigint);
		create function public.pg_advisory_lock(bigint) returns void language plpgsql as $$
			begin raise exception 'shadow advisory lock called'; end $$;
		create function public.hashtext(pg_catalog.text) returns integer language plpgsql as $$
			begin raise exception 'shadow hashtext called'; end $$;
		create function public.hashtextextended(pg_catalog.text, bigint) returns bigint language plpgsql as $$
			begin raise exception 'shadow hashtextextended called'; end $$;
		create function public.set_config(pg_catalog.text, pg_catalog.text, boolean)
			returns setof public.text language sql as 'select k from public.text';
		create function public.current_setting(pg_catalog.text) returns pg_catalog.text language plpgsql as $$
			begin raise exception 'shadow current_setting called'; end $$;
		create function public.current_setting(pg_catalog.text, boolean) returns pg_catalog.text language plpgsql as $$
			begin raise exception 'shadow current_setting called'; end $$;
		create function public.shadow_concat(pg_catalog.text, pg_catalog.text) returns pg_catalog.text language plpgsql as $$
			begin raise exception 'shadow concatenation called'; end $$;
		create operator public.|| (leftarg = pg_catalog.text, rightarg = pg_catalog.text,
			function = public.shadow_concat)`); err != nil {
		t.Fatalf("create shadow functions, operator and composite type: %v", err)
	}
	holder, err := s.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the composite type's table hold: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `lock table public.text in access exclusive mode`); err != nil {
		t.Fatalf("hold the shadow type's table against cold prepares: %v", err)
	}
	config := s.Pool.Config()
	config.ConnConfig.Tracer = trace
	config.ConnConfig.RuntimeParams["search_path"] = "public, pg_catalog"
	config.ConnConfig.RuntimeParams["statement_timeout"] = "5s"
	wire := observeSessionLockWire(config)
	opened, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatalf("open a pool with the session-lock tracer: %v", err)
	}
	pool := NewPool(opened)
	t.Cleanup(opened.Close)
	legacyConfig := config.Copy()
	legacyConfig.ConnConfig.RuntimeParams["search_path"] = "pg_catalog, public"
	legacyOpened, err := pgxpool.NewWithConfig(ctx, legacyConfig)
	if err != nil {
		t.Fatalf("open a pool with ordinary catalog resolution: %v", err)
	}
	legacyPool := NewPool(legacyOpened)
	t.Cleanup(legacyOpened.Close)
	for _, row := range []struct {
		name string
		sql  string
		args []any
		pool *Pool
	}{
		{"an unqualified integer", `select pg_advisory_lock($1)`, []any{int64(41009)}, legacyPool},
		{"a document room", `select pg_advisory_lock(hashtext($1))`, []any{"dispatch-test-session-room"}, legacyPool},
		{"a GraphQL slot", `select pg_advisory_lock(` + graphQLSlotSQLKey + `)`, []any{int64(41010), false}, legacyPool},
		{"a qualified integer bypasses public shadows", `select pg_catalog.pg_advisory_lock($1::pg_catalog.int8)`, []any{int64(41009)}, pool},
		{"a qualified room bypasses public shadows", `select pg_catalog.pg_advisory_lock(pg_catalog.hashtext($1::pg_catalog.text))`, []any{"dispatch-test-session-room"}, pool},
	} {
		t.Run(row.name, func(t *testing.T) {
			conn := lockWaitConnection(t, row.pool)
			defer func() { _, _ = conn.Exec(ctx, `select pg_advisory_unlock_all()`) }()
			trace.queries, trace.batches = 0, nil
			if err := ExecSessionLockWait(ctx, conn.Conn(), row.sql, row.args...); err != nil {
				t.Fatalf("take the session-level lock: %v", err)
			}
			if trace.queries != 0 || len(trace.batches) != 1 {
				t.Fatalf("the session lock sent %d individual queries and %d batches, want one batch", trace.queries, len(trace.batches))
			}
			queries := trace.batches[0].QueuedQueries
			if len(queries) != 2 || queries[0].SQL != LiftDefaultStatementTimeout || queries[1].SQL != row.sql ||
				len(queries[0].Arguments) != 0 || !slices.Equal(queries[1].Arguments, row.args) {
				t.Fatalf("the session lock batch = %v, want the lift then %q with arguments %v", queries, row.sql, row.args)
			}
			var held int
			if err := s.Pool.QueryRow(ctx, `select count(*) from pg_locks
				where pid = $1 and locktype = 'advisory' and granted`, conn.Conn().PgConn().PID()).Scan(&held); err != nil {
				t.Fatalf("read the session's advisory lock: %v", err)
			}
			if held != 1 {
				t.Fatalf("the session holds %d advisory locks, want the one its statement took", held)
			}
		})
	}
	t.Run("shadowed names refuse without sending", func(t *testing.T) {
		conn := lockWaitConnection(t, pool)
		pid := conn.Conn().PgConn().PID()
		for _, sql := range []string{
			`select pg_advisory_lock(41011::pg_catalog.int8)`,
			`select pg_catalog.pg_advisory_lock(hashtext($1::pg_catalog.text))`,
			`select pg_catalog.pg_advisory_lock(pg_catalog.hashtext($1::text))`,
			`select pg_catalog.pg_advisory_lock(pg_catalog.hashtext('key:' || $1::pg_catalog.text))`,
			`select pg_catalog.pg_advisory_lock(` + graphQLSlotSQLKey + `)`,
		} {
			wire.reset()
			var args []any
			if strings.Contains(sql, "$1") {
				args = []any{"shadowed"}
			}
			err := ExecSessionLockWait(ctx, conn.Conn(), sql, args...)
			if sent := wire.snapshot(); err == nil || len(sent) != 0 {
				t.Fatalf("shadowed SQL %q answered %v and sent protocol bytes: %x", sql, err, sent)
			}
		}
		var still uint32
		if err := conn.QueryRow(ctx, `select pg_catalog.pg_backend_pid()`).Scan(&still); err != nil || still != pid {
			t.Fatalf("the shadow-name refusal lost backend %d: pid %d, error %v", pid, still, err)
		}
	})
}

// A GraphQL slot take that fails on a live connection closes its session (Pool.TakeGraphQLSlot):
// here the session's own lock_timeout ends its wait behind another process's slot. The lane keeps
// no idle connection and hands that backend out to no later take, the backend ends, and no
// connection the lane keeps holds an advisory lock.
func TestAGraphQLSlotTakeThatFailsClosesItsSession(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	const installation = int64(7288)
	s := openEmptyTestStore(t)
	holding := lanePool(t, s)
	waiting := NewPool(lockTimeoutPool(t, s, 4))
	t.Cleanup(waiting.Close)
	lane, err := waiting.githubGraphQLPool(false)
	if err != nil {
		t.Fatalf("open the waiter's lane: %v", err)
	}
	conn, err := lane.Acquire(ctx)
	if err != nil {
		t.Fatalf("take the lane's connection: %v", err)
	}
	pid := conn.Conn().PgConn().PID()
	conn.Release()

	release, err := holding.TakeGraphQLSlot(ctx, installation, false)
	if err != nil {
		t.Fatalf("hold the slot: %v", err)
	}
	t.Cleanup(release)
	_, err = waiting.TakeGraphQLSlot(ctx, installation, false)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != pgerrcode.LockNotAvailable {
		t.Fatalf("the take behind the held slot answered %v, want its session's lock_timeout (%s)", err, pgerrcode.LockNotAvailable)
	}
	requireSessionClosed(t, s, lane, pid)
}

func lockTimeoutPool(t *testing.T, database *Store, maxConns int32) *pgxpool.Pool {
	t.Helper()
	config := database.Pool.Config()
	config.MaxConns, config.MinConns, config.MinIdleConns = maxConns, 0, 0
	config.ConnConfig.RuntimeParams["lock_timeout"] = "100ms"
	opened, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatalf("open a pool whose sessions wait for a lock at most 100 ms: %v", err)
	}
	t.Cleanup(opened.Close)
	return opened
}

func requireSessionClosed(t *testing.T, database *Store, pool *pgxpool.Pool, pid uint32) {
	t.Helper()
	if idle := pool.Stat().IdleConns(); idle != 0 {
		t.Fatalf("the pool keeps %d idle connections after the take on backend %d failed, want that session closed", idle, pid)
	}
	next, err := pool.Acquire(context.Background())
	if err != nil {
		t.Fatalf("take a connection of the pool again: %v", err)
	}
	again := next.Conn().PgConn().PID()
	next.Release()
	if again == pid {
		t.Fatalf("the pool handed out backend %d again, the session whose take failed", pid)
	}
	aborttest.RequireBackendGone(t, database.Pool, pid)
	if kept := aborttest.KeptLockHolders(t, pool, database.Pool); len(kept) != 0 {
		t.Errorf("the pool keeps backends %v that hold an advisory lock", kept)
	}
}

func lanePool(t *testing.T, database *Store) *Pool {
	t.Helper()
	config := database.Pool.Config()
	config.MaxConns, config.MinConns, config.MinIdleConns = 4, 0, 0
	opened, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatalf("open a pool of its own: %v", err)
	}
	pool := NewPool(opened)
	t.Cleanup(pool.Close)
	return pool
}
