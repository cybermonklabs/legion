package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	beforeTextTreesRetire    = 20261201082432
	textTreeDoneAtVersion    = 20261202100000
	textTreesRetireVersion   = 20261202100001
	textTreesDropVersion     = 20261202100002
	textTreesAgeIndexVersion = 20261202100003
)

const threeTreeCursors = `
	insert into text_tree_rebuild (version, through, done) values
		(3, '2026-11-01 00:00:00+00', true),
		(5, '2026-11-02 00:00:00+00', true),
		(6, '2026-11-03 00:00:00+00', false)`

func TestTheTextTreesRetireEmptiesTheTableAndKeepsItsShape(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	st := openMigratedTestStore(t, beforeTextTreesRetire)
	if _, err := st.Pool.Exec(ctx, `
		insert into text_trees (sum, mode, version, tree) values ('a', 0, 3, '{}'), ('b', 1, 6, '{}');
		`+threeTreeCursors); err != nil {
		t.Fatal(err)
	}
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var count int
	var retired bool
	if err := st.Pool.QueryRow(ctx, `select count(*), to_regclass('text_trees_retired') is not null from text_trees`).Scan(&count, &retired); err != nil {
		t.Fatal(err)
	}
	if count != 0 || retired {
		t.Errorf("text_trees holds %d rows and text_trees_retired exists: %t; want an empty cache and no retired table", count, retired)
	}

	type column struct{ Name, Type, Nullable, Default string }
	rows, err := st.Pool.Query(ctx, `
		select column_name, data_type, is_nullable, coalesce(column_default, '')
		from information_schema.columns
		where table_schema = current_schema() and table_name = 'text_trees'
		order by ordinal_position`)
	if err != nil {
		t.Fatal(err)
	}
	columns, err := pgx.CollectRows(rows, pgx.RowToStructByPos[column])
	if err != nil {
		t.Fatal(err)
	}
	wantColumns := []column{
		{"sum", "bytea", "NO", ""},
		{"mode", "smallint", "NO", ""},
		{"version", "integer", "NO", ""},
		{"tree", "bytea", "NO", ""},
		{"created_at", "timestamp with time zone", "NO", "now()"},
	}
	if !slices.Equal(columns, wantColumns) {
		t.Errorf("text_trees columns = %v, want %v", columns, wantColumns)
	}
	var keyName, keyDefinition string
	if err := st.Pool.QueryRow(ctx, `
		select conname, pg_get_constraintdef(oid) from pg_constraint
		where conrelid = 'text_trees'::regclass and contype = 'p'`).Scan(&keyName, &keyDefinition); err != nil {
		t.Fatal(err)
	}
	if keyName != "text_trees_version_mode_sum" || keyDefinition != "PRIMARY KEY (version, mode, sum)" {
		t.Errorf("text_trees primary key = %s %s, want text_trees_version_mode_sum PRIMARY KEY (version, mode, sum)", keyName, keyDefinition)
	}
	var ageIndex bool
	if err := st.Pool.QueryRow(ctx, `
		select exists (
			select from pg_index
			where indexrelid = to_regclass('text_trees_created_at') and indrelid = 'text_trees'::regclass
				and indisvalid and not indisunique and indpred is null and indnatts = 1
				and pg_get_indexdef(indexrelid, 1, false) = 'created_at'
		)`).Scan(&ageIndex); err != nil {
		t.Fatal(err)
	}
	if !ageIndex {
		t.Error("text_trees lacks a valid non-unique text_trees_created_at index on created_at")
	}

	type cursor struct {
		Version int
		Through time.Time
		Done    bool
		DoneAt  *time.Time
	}
	rows, err = st.Pool.Query(ctx, `select version, through, done, done_at from text_tree_rebuild order by version`)
	if err != nil {
		t.Fatal(err)
	}
	cursors, err := pgx.CollectRows(rows, pgx.RowToStructByPos[cursor])
	if err != nil {
		t.Fatal(err)
	}
	wantCursors := []cursor{
		{3, time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), true, nil},
		{5, time.Date(2026, 11, 2, 0, 0, 0, 0, time.UTC), true, nil},
	}
	if !slices.Equal(cursors, wantCursors) {
		t.Errorf("text_tree_rebuild cursors = %+v, want %+v", cursors, wantCursors)
	}
}

// previousTreeStatements holds the SQL of the release before this change, not this build's SQL.
var previousTreeStatements = [...]struct{ name, sql string }{
	{"store_trees", `
		insert into text_trees (sum, mode, version, tree)
		select stored.sum, stored.mode, $1, stored.tree
		from unnest($2::bytea[], $3::smallint[], $4::bytea[]) as stored (sum, mode, tree)
		order by stored.sum, stored.mode
		on conflict do nothing
	`},
	{"read_trees", `
		select sum, mode, tree from text_trees where version = $1 and mode = any($2) and sum = any($3)
	`},
	{"retain", `
		with newest as (
			select distinct version from text_trees order by version desc limit 2
		), oldest as (
			select least(min(version), $1::integer) as version from newest
		), trees as (
			delete from text_trees where version < (select version from oldest) returning 1
		), cursors as (
			delete from text_tree_rebuild where version < (select version from oldest) returning 1
		)
		select (select count(*) from trees), (select count(*) from cursors)
	`},
	{"open_cursor", `insert into text_tree_rebuild (version, through) values ($1, now()) on conflict do nothing`},
	{"read_cursor", `select through, done from text_tree_rebuild where version = $1`},
	{"move_cursor", `update text_tree_rebuild set through = $2 where version = $1`},
	{"finish_cursor", `update text_tree_rebuild set done = true where version = $1`},
}

const (
	priorStoreTrees = iota
	priorReadTrees
	priorRetain
	priorOpenCursor
	priorReadCursor
	priorMoveCursor
	priorFinishCursor
)

func previousTreeArguments() [len(previousTreeStatements)][]any {
	sum := sha256.Sum256([]byte("a tree from the release before"))
	const (
		version = 6
		mode    = int16(0)
	)
	return [len(previousTreeStatements)][]any{
		{version, [][]byte{sum[:]}, []int16{mode}, [][]byte{[]byte(`{"tree":"from the release before"}`)}},
		{version, []int16{mode}, [][]byte{sum[:]}},
		{version}, {version}, {version},
		{version, time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)}, {version},
	}
}

func treeMigrationConn(t *testing.T, ctx context.Context, st *Store) *pgx.Conn {
	t.Helper()
	conn, err := pgx.ConnectConfig(ctx, st.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.Close(context.Background()) })
	return conn
}

func preparePreviousTreeStatements(t *testing.T, ctx context.Context, conn *pgx.Conn, statements ...int) {
	t.Helper()
	for _, i := range statements {
		stmt := previousTreeStatements[i]
		if _, err := conn.Prepare(ctx, stmt.name, stmt.sql); err != nil {
			t.Fatalf("prepare %s before the migration: %v", stmt.name, err)
		}
	}
}

func TestThePreviousReleasesTreeStatementsRunAcrossTheRename(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	st := openMigratedTestStore(t, beforeTextTreesRetire)
	var before, after uint32
	if err := st.Pool.QueryRow(ctx, `select 'text_trees'::regclass::oid`).Scan(&before); err != nil {
		t.Fatal(err)
	}
	conn := treeMigrationConn(t, ctx, st)
	preparePreviousTreeStatements(t, ctx, conn, priorStoreTrees, priorReadTrees, priorRetain,
		priorOpenCursor, priorReadCursor, priorMoveCursor, priorFinishCursor)
	if err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if err := st.Pool.QueryRow(ctx, `select 'text_trees'::regclass::oid`).Scan(&after); err != nil {
		t.Fatal(err)
	}
	if before == after {
		t.Errorf("text_trees still has its pre-migration OID %d", before)
	}

	// Use the same prepared names on the same connection. Do not re-prepare a statement whose
	// cached plan was invalidated by the rename.
	args := previousTreeArguments()
	execOne := func(i int) {
		t.Helper()
		name := previousTreeStatements[i].name
		tag, err := conn.Exec(ctx, name, args[i]...)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("%s after the migration: %s, %v; want one row written", name, tag, err)
		}
	}
	execOne(priorStoreTrees)
	var sum, tree []byte
	var mode int16
	if err := conn.QueryRow(ctx, "read_trees", args[priorReadTrees]...).Scan(&sum, &mode, &tree); err != nil {
		t.Fatal(err)
	}
	wrote := args[priorStoreTrees]
	if !bytes.Equal(sum, wrote[1].([][]byte)[0]) || mode != wrote[2].([]int16)[0] || !bytes.Equal(tree, wrote[3].([][]byte)[0]) {
		t.Errorf("the prepared read returned (%x, %d, %s), not the tree the prepared insert wrote", sum, mode, tree)
	}
	var trees, cursors int64
	if err := conn.QueryRow(ctx, "retain", args[priorRetain]...).Scan(&trees, &cursors); err != nil {
		t.Fatal(err)
	}
	if trees != 0 || cursors != 0 {
		t.Errorf("retain deleted %d trees and %d cursors; want neither", trees, cursors)
	}
	execOne(priorOpenCursor)
	var through time.Time
	var done bool
	if err := conn.QueryRow(ctx, "read_cursor", args[priorReadCursor]...).Scan(&through, &done); err != nil {
		t.Fatal(err)
	}
	if through.IsZero() || done {
		t.Errorf("new cursor = (%s, done=%t), want a timestamp and not done", through, done)
	}
	execOne(priorMoveCursor)
	execOne(priorFinishCursor)
	var doneAt *time.Time
	if err := st.Pool.QueryRow(ctx, `select through, done, done_at from text_tree_rebuild where version = 6`).Scan(&through, &done, &doneAt); err != nil {
		t.Fatal(err)
	}
	if !through.Equal(args[priorMoveCursor][1].(time.Time)) || !done || doneAt != nil {
		t.Errorf("updated cursor = (%s, done=%t, done_at=%v), want the moved cursor marked done with no done_at", through, done, doneAt)
	}
}

// seedLargeTreeCache writes 8 KiB trees that do not compress below the TOAST threshold.
func seedLargeTreeCache(t *testing.T, ctx context.Context, st *Store) {
	t.Helper()
	var tree [8 << 10]byte
	rand.NewChaCha8([32]byte{}).Read(tree[:])
	if _, err := st.Pool.Exec(ctx, `
		insert into text_trees (sum, mode, version, tree)
		select int4send(n), 0, 6, $1 from generate_series(1, 512) as n`, tree[:]); err != nil {
		t.Fatal(err)
	}
}

// previousTreeTraffic runs ordinary calls on separate connections so a queued read does not keep
// the insert from reaching PostgreSQL. Each worker owns its connection until its loop ends.
type previousTreeTraffic struct {
	pid       uint32
	completed atomic.Uint64
}

func startPreviousTreeTraffic(t *testing.T, ctx context.Context, st *Store, start <-chan struct{}, lockLimit time.Duration, statements ...int) *previousTreeTraffic {
	t.Helper()
	conn := treeMigrationConn(t, ctx, st)
	if lockLimit > 0 {
		if _, err := conn.Exec(ctx, `select set_config('lock_timeout', $1, false)`, lockLimit.String()); err != nil {
			t.Fatal(err)
		}
	}
	preparePreviousTreeStatements(t, ctx, conn, statements...)
	traffic := &previousTreeTraffic{pid: conn.PgConn().PID()}
	stop, stopped := make(chan struct{}), make(chan struct{})
	var longest [len(previousTreeStatements)]time.Duration
	var trafficErr error
	t.Cleanup(func() {
		close(stop)
		testwait.Receive(t, "the previous release's traffic to stop", stopped)
		for _, i := range statements {
			t.Logf("%s longest call: %s", previousTreeStatements[i].name, longest[i])
		}
		if trafficErr != nil {
			t.Error(trafficErr)
		}
		if traffic.completed.Load() == 0 {
			t.Error("the previous release's traffic did not complete a loop")
		}
	})
	go func() {
		defer close(stopped)
		select {
		case <-start:
		case <-stop:
			return
		}
		args := previousTreeArguments()
		for {
			for _, i := range statements {
				name := previousTreeStatements[i].name
				started := time.Now()
				call, cancel := context.WithTimeout(context.Background(), time.Second)
				_, err := conn.Exec(call, name, args[i]...)
				cancel()
				elapsed := time.Since(started)
				longest[i] = max(longest[i], elapsed)
				if err != nil || elapsed > time.Second {
					trafficErr = fmt.Errorf("%s took %s (limit 1 s): %v", name, elapsed, err)
					return
				}
			}
			traffic.completed.Add(1)
			select {
			case <-stop:
				return
			case <-time.After(10 * time.Millisecond):
			}
		}
	}()
	return traffic
}

// requireTreeTrafficContinues waits for a fresh cycle on every connection, not a cycle that
// could have completed before the migration reached its lock.
func requireTreeTrafficContinues(t *testing.T, traffic ...*previousTreeTraffic) {
	t.Helper()
	before := make([]uint64, len(traffic))
	for i, worker := range traffic {
		before[i] = worker.completed.Load()
	}
	testwait.WithinPolling(t, 2*time.Second, 5*time.Millisecond, "another cycle of the previous release's statements", func() bool {
		for i, worker := range traffic {
			if worker.completed.Load() <= before[i] {
				return false
			}
		}
		return true
	})
}

func TestTheTextTreesRetireStopsNoReadOrWriteForMoreThanASecond(t *testing.T) {
	t.Run("TOAST vacuum", func(t *testing.T) {
		ctx, cancel := context.WithCancel(testwait.Context(t))
		defer cancel()
		st := openMigratedTestStore(t, beforeTextTreesRetire)
		if _, err := st.Pool.Exec(ctx, `alter table text_trees set (autovacuum_enabled = false, toast.autovacuum_enabled = false)`); err != nil {
			t.Fatal(err)
		}
		seedLargeTreeCache(t, ctx, st)
		var heapOID, toastOID uint32
		var toast string
		if err := st.Pool.QueryRow(ctx, `
			select oid, reltoastrelid, reltoastrelid::regclass::text
			from pg_class where oid = 'text_trees'::regclass`).Scan(&heapOID, &toastOID, &toast); err != nil {
			t.Fatal(err)
		}
		vacuum := treeMigrationConn(t, ctx, st)
		if _, err := vacuum.Exec(ctx, `set vacuum_cost_delay = '30ms'; set vacuum_cost_limit = 1`); err != nil {
			t.Fatal(err)
		}
		vacuumPID := vacuum.PgConn().PID()
		vacuumDone := make(chan struct{})
		var vacuumErr error
		t.Cleanup(func() { testwait.Receive(t, "the TOAST vacuum to end", vacuumDone) })
		go func() {
			defer close(vacuumDone)
			_, vacuumErr = vacuum.Exec(ctx, `vacuum (disable_page_skipping) `+toast)
		}()
		testwait.WithinPolling(t, 5*time.Second, 5*time.Millisecond, "VACUUM to lock the TOAST relation", func() bool {
			select {
			case <-vacuumDone:
				if isSQLState(vacuumErr, "42501") {
					t.Fatalf("this test needs a PostgreSQL login allowed to VACUUM the pg_toast relation (CI uses a superuser): %v", vacuumErr)
				}
				t.Fatalf("the TOAST vacuum ended before taking its lock: %v", vacuumErr)
			default:
			}
			var held bool
			if err := st.Pool.QueryRow(ctx, `
				select exists (select from pg_locks where pid = $1 and relation = $2
					and granted and mode = 'ShareUpdateExclusiveLock')`, vacuumPID, toastOID).Scan(&held); err != nil {
				t.Fatal(err)
			}
			return held
		})

		start := make(chan struct{})
		write := startPreviousTreeTraffic(t, ctx, st, start, 0, priorStoreTrees)
		read := startPreviousTreeTraffic(t, ctx, st, start, 0, priorReadTrees)
		fill := startPreviousTreeTraffic(t, ctx, st, start, 0, priorRetain, priorOpenCursor, priorReadCursor, priorMoveCursor, priorFinishCursor)
		close(start)
		requireTreeTrafficContinues(t, write, read, fill)
		if err := st.MigrateThrough(ctx, textTreeDoneAtVersion); err != nil {
			t.Fatal(err)
		}
		started := time.Now()
		if err := st.MigrateThrough(ctx, textTreesRetireVersion); err != nil {
			t.Fatal(err)
		}
		elapsed := time.Since(started)
		t.Logf("the rename committed in %s (including runner setup)", elapsed)
		if elapsed > 500*time.Millisecond {
			t.Errorf("the rename took %s beside VACUUM, want at most 500 ms", elapsed)
		}

		migrated := make(chan error, 1)
		go func() { migrated <- st.Migrate(ctx) }()
		testwait.WithinPolling(t, 5*time.Second, 5*time.Millisecond, "the drop to first-lock the old heap and wait for its TOAST vacuum", func() bool {
			select {
			case err := <-migrated:
				t.Fatalf("migrate completed without waiting for the TOAST vacuum: %v", err)
			default:
			}
			var waiting bool
			if err := st.Pool.QueryRow(ctx, `
				select exists (
					select from pg_locks first_lock join pg_locks waiting using (pid, database)
					where first_lock.relation = $1 and first_lock.granted
						and first_lock.mode = 'ShareUpdateExclusiveLock' and waiting.relation = $2
						and not waiting.granted and waiting.mode = 'AccessExclusiveLock'
						and $3 = any(pg_blocking_pids(waiting.pid))
				)`, heapOID, toastOID, vacuumPID).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			return waiting
		})
		requireTreeTrafficContinues(t, write, read, fill)
		var cancelled bool
		if err := st.Pool.QueryRow(ctx, `select pg_cancel_backend($1)`, vacuumPID).Scan(&cancelled); err != nil || !cancelled {
			t.Fatalf("cancel TOAST vacuum: %t, %v", cancelled, err)
		}
		testwait.Receive(t, "the cancelled TOAST vacuum", vacuumDone)
		if !isSQLState(vacuumErr, "57014") {
			t.Fatalf("TOAST vacuum did not wait until cancelled: %v", vacuumErr)
		}
		if err := testwait.Receive(t, "migrations after cancelling the vacuum", migrated); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("open reader", func(t *testing.T) {
		ctx, cancel := context.WithCancel(testwait.Context(t))
		defer cancel()
		st := openMigratedTestStore(t, beforeTextTreesRetire)
		if err := st.MigrateThrough(ctx, textTreeDoneAtVersion); err != nil {
			t.Fatal(err)
		}
		var logs logtest.Buffer
		logtest.SetDefault(t, slog.NewTextHandler(&logs, nil))
		start := make(chan struct{})
		// A statement queued behind the rename waits at most the rename's own 500 ms
		// lock_timeout, since the rename gives up then. Each statement's own lock_timeout sits
		// above that wait and under the 1 s bound: at an equal 500 ms, a statement that began
		// waiting just after the rename timed out first and failed the test it should pass.
		const queuedLockLimit = 800 * time.Millisecond
		write := startPreviousTreeTraffic(t, ctx, st, start, queuedLockLimit, priorStoreTrees)
		read := startPreviousTreeTraffic(t, ctx, st, start, queuedLockLimit, priorReadTrees)
		fill := startPreviousTreeTraffic(t, ctx, st, start, queuedLockLimit, priorRetain, priorOpenCursor, priorReadCursor, priorMoveCursor, priorFinishCursor)
		holder := treeMigrationConn(t, ctx, st)
		lock, err := holder.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer lock.Rollback(context.Background())
		if _, err := lock.Exec(ctx, `lock table text_trees in access share mode`); err != nil {
			t.Fatal(err)
		}
		releaseAt := time.Now().Add(3 * time.Second)
		migrated := make(chan error, 1)
		go func() { migrated <- st.Migrate(ctx) }()
		testwait.WithinPolling(t, time.Second, 5*time.Millisecond, "the rename to queue its lock upgrade", func() bool {
			var waiting bool
			if err := st.Pool.QueryRow(ctx, `
				select exists (select from pg_locks where database = (select oid from pg_database where datname = current_database())
					and relation = 'text_trees'::regclass and mode = 'AccessExclusiveLock' and not granted
					and clock_timestamp() - waitstart >= interval '25 milliseconds')`).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			return waiting
		})
		// Start the calls after the upgrade queues, so their 500 ms PostgreSQL lock timeout
		// expires after the upgrade's. The 1 s wall-clock bound also includes round-trip time
		// and time when the client is not scheduled.
		close(start)
		testwait.WithinPolling(t, time.Second, 5*time.Millisecond, "both the old read and the old insert to queue behind the rename", func() bool {
			var waiting int
			if err := st.Pool.QueryRow(ctx, `
				select count(distinct pid) from pg_locks
				where pid in ($1, $2) and relation = 'text_trees'::regclass and not granted`, read.pid, write.pid).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			return waiting == 2
		})
		requireTreeTrafficContinues(t, write, read, fill)
		time.Sleep(time.Until(releaseAt))
		if err := lock.Commit(ctx); err != nil {
			t.Fatal(err)
		}
		if err := testwait.Receive(t, "migrations after the reader committed", migrated); err != nil {
			t.Fatal(err)
		}
		retries := logs.Lines("migration=20261202100001_text_trees_retire.up.sql")
		// The retry log can show the runner's default timeout rather than the SET LOCAL value.
		// The queued calls enforce their lock bound in PostgreSQL, independently of that log.
		if !strings.Contains(retries, "the runner tries it again") || !strings.Contains(retries, "attempt=1 ") ||
			!strings.Contains(retries, "gave up waiting for AccessExclusiveLock on text_trees") {
			t.Errorf("the rename did not report timing out on the held table and retrying:\n%s", logs.String())
		}
		if got := schemaVersion(t, st); got < textTreesAgeIndexVersion {
			t.Errorf("schema version after retries = %d, want at least %d", got, textTreesAgeIndexVersion)
		}
	})
}
