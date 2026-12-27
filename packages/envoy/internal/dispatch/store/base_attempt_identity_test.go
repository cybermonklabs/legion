package store_test

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	enterPostAttemptTestA = "abcdefab-1234-4567-89ab-abcdefabcdef"
	enterPostAttemptTestB = "12345678-abcd-4567-89ab-0123456789ab"
	enterPostAttemptTestC = "fedcba98-7654-4321-8abc-0123456789ab"
)

type enterPostAttemptSettings struct {
	Active string
	Posts  string
}

type enterPostAttemptHeldLock struct {
	Namespace int64
	Key       int64
	SubID     int32
	Mode      string
	Granted   bool
}

type enterPostAttemptAnswer struct {
	Active bool
	Err    error
}

type enterPostAttemptReader interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

func enterPostAttemptDatabase(t *testing.T) *store.Store {
	t.Helper()
	admin := os.Getenv("DISPATCH_TEST_DATABASE_URL")
	if admin == "" {
		testdb.SkipOutsideCI(t, "set DISPATCH_TEST_DATABASE_URL to run the entry helper's database tests")
	}
	database, err := store.Open(context.Background(), testdb.DatabaseOn(t, admin, "", "post_attempt"))
	if err != nil {
		t.Fatalf("open the empty entry database: %v", err)
	}
	t.Cleanup(func() {
		testwait.Returns(t, "the entry database's pool to close", database.Pool.Close)
	})
	return database
}

func enterPostAttemptBegin(t *testing.T, ctx context.Context, database *store.Store) pgx.Tx {
	t.Helper()
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("acquire the entry connection: %v", err)
	}
	t.Cleanup(conn.Release)
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the entry transaction: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	return tx
}

func enterPostAttemptExec(t *testing.T, ctx context.Context, tx pgx.Tx, sql string, args ...any) {
	t.Helper()
	if _, err := tx.Exec(ctx, sql, args...); err != nil {
		t.Fatalf("prepare the entry transaction: %v", err)
	}
}

func enterPostAttemptCreateFlag(t *testing.T, ctx context.Context, database *store.Store, armed bool) {
	t.Helper()
	tx := enterPostAttemptBegin(t, ctx, database)
	enterPostAttemptExec(t, ctx, tx, `
		create table mirror_carry_armed (
		  id boolean primary key default true check (id),
		  armed boolean not null
		);
		insert into mirror_carry_armed (armed) values (false)`)
	if armed {
		enterPostAttemptExec(t, ctx, tx, `update public.mirror_carry_armed set armed = true`)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the flag fixture: %v", err)
	}
}

func enterPostAttemptReadSettings(t *testing.T, ctx context.Context, q enterPostAttemptReader) enterPostAttemptSettings {
	t.Helper()
	var state enterPostAttemptSettings
	if err := q.QueryRow(ctx, `select
		coalesce(current_setting('dispatch.post_attempt_active', true), ''),
		coalesce(current_setting('dispatch.post_attempt_posts', true), '')`).Scan(&state.Active, &state.Posts); err != nil {
		t.Fatalf("read the transaction's entry settings: %v", err)
	}
	return state
}

func enterPostAttemptRequireSettings(t *testing.T, ctx context.Context, tx pgx.Tx, active string, want ...string) enterPostAttemptSettings {
	t.Helper()
	state := enterPostAttemptReadSettings(t, ctx, tx)
	var posts []string
	if err := json.Unmarshal([]byte(state.Posts), &posts); err != nil || posts == nil {
		t.Fatalf("post_attempt_posts = %q, want a JSON array: %v", state.Posts, err)
	}
	slices.Sort(posts)
	ordered := slices.Clone(want)
	slices.Sort(ordered)
	if state.Active != active || !slices.Equal(posts, ordered) {
		t.Fatalf("entry settings = %+v, want active %q and posts %v", state, active, ordered)
	}
	if len(want) == 0 && state.Posts != "[]" {
		t.Fatalf("empty post_attempt_posts = %q, want []", state.Posts)
	}
	return state
}

func enterPostAttemptLocks(t *testing.T, ctx context.Context, database *store.Store, pid uint32) []enterPostAttemptHeldLock {
	t.Helper()
	rows, err := database.Pool.Query(ctx, `
		select classid::bigint, objid::bigint, objsubid::int, mode, granted
		from pg_catalog.pg_locks
		where locktype = 'advisory' and pid = $1
		  and database = (select oid from pg_catalog.pg_database where datname = current_database())
		  and classid in (x'41524D44'::int::oid, x'50415454'::int::oid)
		order by classid, objid, objsubid, mode, granted`, pid)
	if err != nil {
		t.Fatalf("read backend %d's entry locks: %v", pid, err)
	}
	locks, err := pgx.CollectRows(rows, pgx.RowToStructByPos[enterPostAttemptHeldLock])
	if err != nil {
		t.Fatalf("decode backend %d's entry locks: %v", pid, err)
	}
	return locks
}

func enterPostAttemptWantLocks(t *testing.T, ctx context.Context, database *store.Store, arm bool, posts ...string) []enterPostAttemptHeldLock {
	t.Helper()
	var locks []enterPostAttemptHeldLock
	if arm {
		locks = append(locks, enterPostAttemptHeldLock{Namespace: 0x41524D44, Key: 0, SubID: 2, Mode: "ShareLock", Granted: true})
	}
	for _, post := range posts {
		var key int64
		if err := database.Pool.QueryRow(ctx, `select hashtext($1::uuid::text)::bigint & 4294967295`, post).Scan(&key); err != nil {
			t.Fatalf("read the public PATT lock key of %s: %v", post, err)
		}
		lock := enterPostAttemptHeldLock{Namespace: 0x50415454, Key: key, SubID: 2, Mode: "ExclusiveLock", Granted: true}
		if !slices.Contains(locks, lock) {
			locks = append(locks, lock)
		}
	}
	slices.SortFunc(locks, func(a, b enterPostAttemptHeldLock) int {
		if order := cmp.Compare(a.Namespace, b.Namespace); order != 0 {
			return order
		}
		return cmp.Compare(a.Key, b.Key)
	})
	return locks
}

func enterPostAttemptRequireLocks(t *testing.T, ctx context.Context, database *store.Store, tx pgx.Tx, want []enterPostAttemptHeldLock) {
	t.Helper()
	pid := tx.Conn().PgConn().PID()
	if got := enterPostAttemptLocks(t, ctx, database, pid); !slices.Equal(got, want) {
		t.Fatalf("backend %d's entry locks = %+v, want %+v", pid, got, want)
	}
}

func enterPostAttemptEnter(t *testing.T, ctx context.Context, tx pgx.Tx, wantActive bool, posts ...string) {
	t.Helper()
	active, err := store.EnterPostAttemptWrite(ctx, tx, posts)
	if err != nil || active != wantActive {
		t.Fatalf("EnterPostAttemptWrite(%v) = (%t, %v), want (%t, nil)", posts, active, err, wantActive)
	}
}

func enterPostAttemptPrimeActive(t *testing.T, ctx context.Context, database *store.Store) {
	t.Helper()
	tx := enterPostAttemptBegin(t, ctx, database)
	enterPostAttemptEnter(t, ctx, tx, true)
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the confirmed activation: %v", err)
	}
}

func enterPostAttemptAsync(t *testing.T, ctx context.Context, call func(context.Context) enterPostAttemptAnswer) <-chan enterPostAttemptAnswer {
	t.Helper()
	ctx, cancel := context.WithCancel(ctx)
	answered := make(chan enterPostAttemptAnswer, 1)
	done := make(chan struct{})
	go func() {
		defer close(done)
		answered <- call(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.ReceiveInCleanup(t, "the entry worker to stop before its transaction is closed", done)
	})
	return answered
}

func enterPostAttemptRequirePgError(t *testing.T, err error, code string) {
	t.Helper()
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != code {
		t.Fatalf("error = %v, want errors.As(*pgconn.PgError) with SQLSTATE %s", err, code)
	}
}

func enterPostAttemptRequireInactive(t *testing.T, database *store.Store) {
	t.Helper()
	ctx := testwait.Context(t)
	tx := enterPostAttemptBegin(t, ctx, database)
	before := enterPostAttemptReadSettings(t, ctx, tx)
	enterPostAttemptEnter(t, ctx, tx, false, enterPostAttemptTestA)
	enterPostAttemptRequireSettings(t, ctx, tx, "off")
	enterPostAttemptRequireLocks(t, ctx, database, tx, enterPostAttemptWantLocks(t, ctx, database, true))
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the inactive writer: %v", err)
	}
	enterPostAttemptRequireLocks(t, ctx, database, tx, nil)
	if after := enterPostAttemptReadSettings(t, ctx, tx.Conn()); after != before {
		t.Fatalf("entry settings escaped the transaction: before %+v, after %+v", before, after)
	}
}

func TestEnterPostAttemptWriteNoTable(t *testing.T) {
	t.Parallel()
	enterPostAttemptRequireInactive(t, enterPostAttemptDatabase(t))
}

func TestEnterPostAttemptWriteUnarmed(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := enterPostAttemptDatabase(t)
	enterPostAttemptCreateFlag(t, ctx, database, false)
	enterPostAttemptRequireInactive(t, database)
}

func TestEnterPostAttemptWriteInactiveWriterBlocksArm(t *testing.T) {
	t.Parallel()
	for _, exists := range []bool{false, true} {
		t.Run(fmt.Sprintf("table_exists_%t", exists), func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := enterPostAttemptDatabase(t)
			if exists {
				enterPostAttemptCreateFlag(t, ctx, database, false)
			}
			writer := enterPostAttemptBegin(t, ctx, database)
			enterPostAttemptEnter(t, ctx, writer, false)
			arm := enterPostAttemptBegin(t, ctx, database)
			armed := enterPostAttemptAsync(t, ctx, func(ctx context.Context) enterPostAttemptAnswer {
				if _, err := arm.Exec(ctx, `select pg_advisory_xact_lock(x'41524D44'::int, 0)`); err != nil {
					return enterPostAttemptAnswer{Err: err}
				}
				if !exists {
					if _, err := arm.Exec(ctx, `create table mirror_carry_armed (
						id boolean primary key default true check (id), armed boolean not null);
						insert into mirror_carry_armed (armed) values (false)`); err != nil {
						return enterPostAttemptAnswer{Err: err}
					}
				}
				if _, err := arm.Exec(ctx, `update public.mirror_carry_armed set armed = true`); err != nil {
					return enterPostAttemptAnswer{Err: err}
				}
				return enterPostAttemptAnswer{Err: arm.Commit(ctx)}
			})
			if answer, early := storetest.WaitForQueuedBehind(t, writer, arm.Conn().PgConn().PID(), armed); early {
				t.Fatalf("arm finished before the inactive writer committed: %+v", answer)
			}
			enterPostAttemptRequireSettings(t, ctx, writer, "off")
			if err := writer.Commit(ctx); err != nil {
				t.Fatalf("commit the inactive writer: %v", err)
			}
			if answer := testwait.Receive(t, "the arm to commit after the inactive writer", armed); answer.Err != nil {
				t.Fatal(answer.Err)
			}
			next := enterPostAttemptBegin(t, ctx, database)
			enterPostAttemptEnter(t, ctx, next, true, enterPostAttemptTestA)
			enterPostAttemptRequireSettings(t, ctx, next, "on", enterPostAttemptTestA)
		})
	}
}

func TestEnterPostAttemptWriteWaitsForArmCommit(t *testing.T) {
	t.Parallel()
	for _, exists := range []bool{false, true} {
		t.Run(fmt.Sprintf("table_exists_%t", exists), func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := enterPostAttemptDatabase(t)
			if exists {
				enterPostAttemptCreateFlag(t, ctx, database, false)
			}
			arm := enterPostAttemptBegin(t, ctx, database)
			enterPostAttemptExec(t, ctx, arm, `select pg_advisory_xact_lock(x'41524D44'::int, 0)`)
			if !exists {
				enterPostAttemptExec(t, ctx, arm, `create table mirror_carry_armed (
					id boolean primary key default true check (id), armed boolean not null);
					insert into mirror_carry_armed (armed) values (false)`)
			}
			enterPostAttemptExec(t, ctx, arm, `update public.mirror_carry_armed set armed = true`)
			writer := enterPostAttemptBegin(t, ctx, database)
			entered := enterPostAttemptAsync(t, ctx, func(ctx context.Context) enterPostAttemptAnswer {
				active, err := store.EnterPostAttemptWrite(ctx, writer, []string{enterPostAttemptTestA})
				return enterPostAttemptAnswer{Active: active, Err: err}
			})
			if answer, early := storetest.WaitForQueuedBehind(t, arm, writer.Conn().PgConn().PID(), entered); early {
				t.Fatalf("entry answered before the arm committed: %+v", answer)
			}
			if err := arm.Commit(ctx); err != nil {
				t.Fatalf("commit the arm: %v", err)
			}
			answer := testwait.Receive(t, "entry to observe the arm's commit", entered)
			if answer.Err != nil || !answer.Active {
				t.Fatalf("entry after the arm committed = %+v, want active with no error", answer)
			}
			enterPostAttemptRequireSettings(t, ctx, writer, "on", enterPostAttemptTestA)
			enterPostAttemptRequireLocks(t, ctx, database, writer, enterPostAttemptWantLocks(t, ctx, database, true, enterPostAttemptTestA))
		})
	}
}

func TestEnterPostAttemptWriteActiveLocksCanonicalPosts(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := enterPostAttemptDatabase(t)
	enterPostAttemptCreateFlag(t, ctx, database, true)
	tx := enterPostAttemptBegin(t, ctx, database)
	before := enterPostAttemptReadSettings(t, ctx, tx)
	enterPostAttemptExec(t, ctx, tx, `set local lock_timeout = '173ms'; set local statement_timeout = '3s'`)
	enterPostAttemptEnter(t, ctx, tx, true, strings.ToUpper(enterPostAttemptTestA), enterPostAttemptTestB, enterPostAttemptTestA)
	enterPostAttemptRequireSettings(t, ctx, tx, "on", enterPostAttemptTestA, enterPostAttemptTestB)
	enterPostAttemptRequireLocks(t, ctx, database, tx, enterPostAttemptWantLocks(t, ctx, database, true, enterPostAttemptTestA, enterPostAttemptTestB))
	var lockTimeout, statementTimeout string
	if err := tx.QueryRow(ctx, `select current_setting('lock_timeout'), current_setting('statement_timeout')`).Scan(&lockTimeout, &statementTimeout); err != nil {
		t.Fatal(err)
	}
	if lockTimeout != "173ms" || statementTimeout != "3s" {
		t.Fatalf("timeouts after entry = (%s, %s), want (173ms, 3s)", lockTimeout, statementTimeout)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	enterPostAttemptRequireLocks(t, ctx, database, tx, nil)
	if after := enterPostAttemptReadSettings(t, ctx, tx.Conn()); after != before {
		t.Fatalf("entry settings escaped the active transaction: before %+v, after %+v", before, after)
	}

	arm := enterPostAttemptBegin(t, ctx, database)
	enterPostAttemptExec(t, ctx, arm, `select pg_advisory_xact_lock(x'41524D44'::int, 0)`)
	enterPostAttemptExec(t, ctx, arm, `lock table public.mirror_carry_armed in access exclusive mode`)
	var sent storetest.SentStatements
	secondPool := storetest.SentStore(t, database, &sent)
	second := enterPostAttemptBegin(t, ctx, secondPool)
	if second.Conn().PgConn().PID() == tx.Conn().PgConn().PID() {
		t.Fatal("the activation-cache probe reused the first backend")
	}
	enterPostAttemptExec(t, ctx, second, `set local lock_timeout = '50ms'; set local statement_timeout = '200ms'`)
	start := len(sent.Statements())
	enterPostAttemptEnter(t, ctx, second, true)
	statements := sent.Statements()[start:]
	if blind := sent.Blind(); len(blind) != 0 {
		t.Fatalf("the wire recorder could not observe every statement: %v", blind)
	}
	for _, statement := range statements {
		for _, lookup := range []string{"mirror_carry_armed", "to_regclass", "pg_class", "pg_namespace", "pg_attribute"} {
			if strings.Contains(strings.ToLower(statement.SQL), lookup) {
				t.Errorf("confirmed activation sent a schema lookup again: %s", statement.SQL)
			}
		}
	}
	enterPostAttemptRequireSettings(t, ctx, second, "on")
	enterPostAttemptRequireLocks(t, ctx, database, second, nil)
}

func TestEnterPostAttemptWriteOppositePostOrdersFinish(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := enterPostAttemptDatabase(t)
	enterPostAttemptCreateFlag(t, ctx, database, true)
	enterPostAttemptPrimeActive(t, ctx, database)
	var low, high string
	var lowHash, highHash int32
	if err := database.Pool.QueryRow(ctx, `
		select (array_agg(post order by hashtext(post::uuid::text)))[1],
		       (array_agg(post order by hashtext(post::uuid::text)))[2],
		       min(hashtext(post::uuid::text)), max(hashtext(post::uuid::text))
		from unnest($1::text[]) as posts(post)`, []string{enterPostAttemptTestA, enterPostAttemptTestB}).Scan(&low, &high, &lowHash, &highHash); err != nil {
		t.Fatal(err)
	}
	if lowHash == highHash {
		t.Fatal("the lock-order fixture needs two distinct PATT hashes")
	}
	holder := enterPostAttemptBegin(t, ctx, database)
	enterPostAttemptExec(t, ctx, holder, `select pg_advisory_xact_lock(x'50415454'::int, hashtext($1::uuid::text))`, low)
	first := enterPostAttemptBegin(t, ctx, database)
	second := enterPostAttemptBegin(t, ctx, database)
	start := func(tx pgx.Tx, posts []string) <-chan enterPostAttemptAnswer {
		return enterPostAttemptAsync(t, ctx, func(ctx context.Context) enterPostAttemptAnswer {
			active, err := store.EnterPostAttemptWrite(ctx, tx, posts)
			if err == nil {
				err = tx.Commit(ctx)
			}
			return enterPostAttemptAnswer{Active: active, Err: err}
		})
	}
	firstDone := start(first, []string{high, low})
	if answer, early := storetest.WaitForQueuedBehind(t, holder, first.Conn().PgConn().PID(), firstDone); early {
		t.Fatalf("the high-first writer did not wait for the lower hash: %+v", answer)
	}
	waiting := enterPostAttemptWantLocks(t, ctx, database, false, low)
	waiting[0].Granted = false
	enterPostAttemptRequireLocks(t, ctx, database, first, waiting)
	secondDone := start(second, []string{low, high})
	if answer, early := storetest.WaitForQueuedBehind(t, holder, second.Conn().PgConn().PID(), secondDone); early {
		t.Fatalf("the low-first writer did not wait for the lower hash: %+v", answer)
	}
	enterPostAttemptRequireLocks(t, ctx, database, second, waiting)
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	for _, done := range []<-chan enterPostAttemptAnswer{firstDone, secondDone} {
		if answer := testwait.Receive(t, "both opposite-order writers to commit", done); answer.Err != nil || !answer.Active {
			t.Fatalf("opposite-order writer = %+v, want active and committed", answer)
		}
	}
}

func TestEnterPostAttemptWriteRepeatedCalls(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := enterPostAttemptDatabase(t)
	enterPostAttemptCreateFlag(t, ctx, database, true)
	tx := enterPostAttemptBegin(t, ctx, database)
	enterPostAttemptEnter(t, ctx, tx, true)
	enterPostAttemptRequireSettings(t, ctx, tx, "on")
	enterPostAttemptEnter(t, ctx, tx, true, enterPostAttemptTestA, enterPostAttemptTestB)
	state := enterPostAttemptRequireSettings(t, ctx, tx, "on", enterPostAttemptTestA, enterPostAttemptTestB)
	locks := enterPostAttemptLocks(t, ctx, database, tx.Conn().PgConn().PID())
	for _, posts := range [][]string{nil, {strings.ToUpper(enterPostAttemptTestA)}, {enterPostAttemptTestB, enterPostAttemptTestA, enterPostAttemptTestA}} {
		enterPostAttemptEnter(t, ctx, tx, true, posts...)
		if after := enterPostAttemptReadSettings(t, ctx, tx); after != state {
			t.Fatalf("repeated entry %v changed the recorded settings: %+v became %+v", posts, state, after)
		}
		enterPostAttemptRequireLocks(t, ctx, database, tx, locks)
	}
	for _, posts := range [][]string{{enterPostAttemptTestC}, {enterPostAttemptTestA, enterPostAttemptTestC}} {
		if _, err := store.EnterPostAttemptWrite(ctx, tx, posts); err == nil {
			t.Fatalf("late allocation %v succeeded after posts were recorded", posts)
		}
		if after := enterPostAttemptReadSettings(t, ctx, tx); after != state {
			t.Fatalf("refused late allocation changed settings: %+v became %+v", state, after)
		}
		enterPostAttemptRequireLocks(t, ctx, database, tx, locks)
	}
	enterPostAttemptEnter(t, ctx, tx, true)
}

func TestEnterPostAttemptWriteBrokenFlagTableReturnsError(t *testing.T) {
	t.Parallel()
	for _, missing := range []string{"column", "row"} {
		t.Run(missing, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := enterPostAttemptDatabase(t)
			if missing == "column" {
				if _, err := database.Pool.Exec(ctx, `create table public.mirror_carry_armed (id boolean primary key default true check (id));
					insert into public.mirror_carry_armed default values`); err != nil {
					t.Fatal(err)
				}
			} else {
				enterPostAttemptCreateFlag(t, ctx, database, false)
				if _, err := database.Pool.Exec(ctx, `delete from public.mirror_carry_armed`); err != nil {
					t.Fatal(err)
				}
			}
			tx := enterPostAttemptBegin(t, ctx, database)
			active, err := store.EnterPostAttemptWrite(ctx, tx, nil)
			if active || err == nil {
				t.Fatalf("entry with missing %s = (%t, %v), want an error, not inactive", missing, active, err)
			}
			if missing == "column" {
				enterPostAttemptRequirePgError(t, err, "42703")
			}
		})
	}
}

func TestEnterPostAttemptWriteActivationIsDatabaseScoped(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	activeDatabase := enterPostAttemptDatabase(t)
	enterPostAttemptCreateFlag(t, ctx, activeDatabase, true)
	enterPostAttemptPrimeActive(t, ctx, activeDatabase)
	for _, flagTableExists := range []bool{false, true} {
		database := enterPostAttemptDatabase(t)
		if flagTableExists {
			enterPostAttemptCreateFlag(t, ctx, database, false)
		}
		enterPostAttemptRequireInactive(t, database)
	}
	anotherPool := storetest.SecondProcess(t, activeDatabase)
	tx := enterPostAttemptBegin(t, ctx, anotherPool)
	enterPostAttemptEnter(t, ctx, tx, true, enterPostAttemptTestA)
	enterPostAttemptRequireSettings(t, ctx, tx, "on", enterPostAttemptTestA)
	enterPostAttemptRequireLocks(t, ctx, activeDatabase, tx, enterPostAttemptWantLocks(t, ctx, activeDatabase, false, enterPostAttemptTestA))
}

func TestEnterPostAttemptWriteSavepointRollbackRestoresEntry(t *testing.T) {
	t.Parallel()
	for _, entered := range []bool{false, true} {
		t.Run(fmt.Sprintf("outer_entered_%t", entered), func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := enterPostAttemptDatabase(t)
			enterPostAttemptCreateFlag(t, ctx, database, true)
			outer := enterPostAttemptBegin(t, ctx, database)
			if entered {
				enterPostAttemptEnter(t, ctx, outer, true)
			}
			before := enterPostAttemptReadSettings(t, ctx, outer)
			locks := enterPostAttemptLocks(t, ctx, database, outer.Conn().PgConn().PID())
			savepoint, err := outer.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			enterPostAttemptEnter(t, ctx, savepoint, true, enterPostAttemptTestA)
			enterPostAttemptRequireSettings(t, ctx, savepoint, "on", enterPostAttemptTestA)
			enterPostAttemptRequireLocks(t, ctx, database, savepoint, enterPostAttemptWantLocks(t, ctx, database, true, enterPostAttemptTestA))
			if err := savepoint.Rollback(ctx); err != nil {
				t.Fatal(err)
			}
			if after := enterPostAttemptReadSettings(t, ctx, outer); after != before {
				t.Fatalf("savepoint rollback did not restore settings: before %+v, after %+v", before, after)
			}
			enterPostAttemptRequireLocks(t, ctx, database, outer, locks)
			enterPostAttemptEnter(t, ctx, outer, true, enterPostAttemptTestB)
			enterPostAttemptRequireSettings(t, ctx, outer, "on", enterPostAttemptTestB)
			enterPostAttemptRequireLocks(t, ctx, database, outer, enterPostAttemptWantLocks(t, ctx, database, entered, enterPostAttemptTestB))
		})
	}
}

func TestEnterPostAttemptWriteRejectsInvalidInput(t *testing.T) {
	t.Parallel()
	t.Run("isolation", func(t *testing.T) {
		t.Parallel()
		ctx := testwait.Context(t)
		database := enterPostAttemptDatabase(t)
		enterPostAttemptCreateFlag(t, ctx, database, true)
		for _, cached := range []bool{false, true} {
			if cached {
				enterPostAttemptPrimeActive(t, ctx, database)
			}
			for _, isolation := range []pgx.TxIsoLevel{pgx.RepeatableRead, pgx.Serializable} {
				tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: isolation})
				if err != nil {
					t.Fatal(err)
				}
				_, entryErr := store.EnterPostAttemptWrite(ctx, tx, nil)
				_ = tx.Rollback(ctx)
				if entryErr == nil {
					t.Fatalf("entry at %s with cached=%t succeeded, want an isolation error", isolation, cached)
				}
			}
		}
	})
	for _, invalid := range []string{"not-a-uuid", "", "x" + enterPostAttemptTestA + "y"} {
		t.Run("uuid_"+invalid, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := enterPostAttemptDatabase(t)
			enterPostAttemptCreateFlag(t, ctx, database, true)
			holder := enterPostAttemptBegin(t, ctx, database)
			enterPostAttemptExec(t, ctx, holder, `select pg_advisory_xact_lock(x'41524D44'::int, 0)`)
			enterPostAttemptExec(t, ctx, holder, `select pg_advisory_xact_lock(x'50415454'::int, hashtext($1::uuid::text))`, enterPostAttemptTestA)
			tx := enterPostAttemptBegin(t, ctx, database)
			enterPostAttemptExec(t, ctx, tx, `set local lock_timeout = '50ms'; set local statement_timeout = '200ms'`)
			active, err := store.EnterPostAttemptWrite(ctx, tx, []string{enterPostAttemptTestA, invalid})
			if active || err == nil {
				t.Fatalf("entry with %q = (%t, %v), want a UUID error", invalid, active, err)
			}
			var pgErr *pgconn.PgError
			if errors.As(err, &pgErr) && (pgErr.Code == "55P03" || pgErr.Code == "57014") {
				t.Fatalf("entry waited on a lock before rejecting UUID %q: %v", invalid, err)
			}
			enterPostAttemptRequireLocks(t, ctx, database, tx, nil)
		})
	}
}

func TestEnterPostAttemptWritePreservesLockTimeoutAndPgError(t *testing.T) {
	t.Parallel()
	for _, lock := range []string{"ARMD", "PATT"} {
		t.Run(lock, func(t *testing.T) {
			t.Parallel()
			ctx := testwait.Context(t)
			database := enterPostAttemptDatabase(t)
			enterPostAttemptCreateFlag(t, ctx, database, lock == "PATT")
			if lock == "PATT" {
				enterPostAttemptPrimeActive(t, ctx, database)
			}
			holder := enterPostAttemptBegin(t, ctx, database)
			if lock == "ARMD" {
				enterPostAttemptExec(t, ctx, holder, `select pg_advisory_xact_lock(x'41524D44'::int, 0)`)
			} else {
				enterPostAttemptExec(t, ctx, holder, `select pg_advisory_xact_lock(x'50415454'::int, hashtext($1::uuid::text))`, enterPostAttemptTestA)
			}
			tx := enterPostAttemptBegin(t, ctx, database)
			enterPostAttemptExec(t, ctx, tx, `set local lock_timeout = '50ms'; set local statement_timeout = '200ms'`)
			_, err := store.EnterPostAttemptWrite(ctx, tx, []string{enterPostAttemptTestA})
			enterPostAttemptRequirePgError(t, err, "55P03")
		})
	}
}

func TestCommentAttemptAndLegacyAttemptTranslateStoredAliases(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	database := enterPostAttemptDatabase(t)
	tx := enterPostAttemptBegin(t, ctx, database)
	enterPostAttemptExec(t, ctx, tx, `
		create table public.comment_deliveries (
			comment_id uuid not null,
			target text not null,
			attempt integer not null,
			post_attempt integer
		)`)
	enterPostAttemptExec(t, ctx, tx, `
		insert into public.comment_deliveries (comment_id, target, attempt, post_attempt) values
			($1, 'role:reviewer', 1, 1),
			($1, 'session:b', 1, 2),
			($1, 'role:reviewer', 2, 3),
			($1, 'session:b', 2, null),
			($2, 'role:reviewer', 1, 7)
	`, enterPostAttemptTestA, enterPostAttemptTestB)
	enterPostAttemptExec(t, ctx, tx, `set local search_path = ''`)

	for _, row := range []struct {
		post, target  string
		local, legacy int
	}{
		{enterPostAttemptTestA, "role:reviewer", 1, 1},
		{enterPostAttemptTestA, "session:b", 1, 2},
		{enterPostAttemptTestA, "role:reviewer", 2, 3},
		{enterPostAttemptTestB, "role:reviewer", 1, 7},
	} {
		target, local, err := store.CommentAttempt(ctx, tx, row.post, row.legacy)
		if err != nil || target != row.target || local != row.local {
			t.Fatalf("CommentAttempt(%s, %d) = %q, %d, %v; want %q, %d, nil",
				row.post, row.legacy, target, local, err, row.target, row.local)
		}
		legacy, err := store.LegacyAttempt(ctx, tx, row.post, row.target, row.local)
		if err != nil || legacy != row.legacy {
			t.Fatalf("LegacyAttempt(%s, %q, %d) = %d, %v; want %d, nil",
				row.post, row.target, row.local, legacy, err, row.legacy)
		}
	}

	if _, _, err := store.CommentAttempt(ctx, tx, enterPostAttemptTestA, 7); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("CommentAttempt for another post's alias = %v, want pgx.ErrNoRows", err)
	}
	if _, err := store.LegacyAttempt(ctx, tx, enterPostAttemptTestA, "session:b", 2); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("LegacyAttempt for unassigned alias = %v, want pgx.ErrNoRows", err)
	}
	savepoint, err := tx.Begin(ctx)
	if err != nil {
		t.Fatalf("begin error savepoint: %v", err)
	}
	defer savepoint.Rollback(ctx)
	_, _, err = store.CommentAttempt(ctx, savepoint, "not-a-uuid", 1)
	enterPostAttemptRequirePgError(t, err, "22P02")
}
