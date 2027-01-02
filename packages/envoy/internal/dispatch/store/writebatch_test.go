//go:build testhooks

package store

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func TestPartsKeepEveryStatementInOrderWithinTheBound(t *testing.T) {
	t.Parallel()
	const advisory = `select pg_catalog.pg_advisory_xact_lock(1)`
	const rowLock = `select 1 from part_rows for no key update`
	for _, test := range []struct {
		name  string
		sql   []string
		sizes []int
		bound int
		ends  []int
	}{
		{
			name: "advisory lock waits share one part",
			sql: []string{
				SaveStatementTimeout, LiftDefaultStatementTimeout, advisory, RestoreStatementTimeout,
				SaveStatementTimeout, LiftDefaultStatementTimeout, advisory, RestoreStatementTimeout,
			},
			bound: 16, ends: []int{8},
		},
		{
			name: "row lock waits split after only the first lift",
			sql: []string{
				SaveStatementTimeout, LiftDefaultStatementTimeout, rowLock, RestoreStatementTimeout,
				SaveStatementTimeout, LiftDefaultStatementTimeout, rowLock, RestoreStatementTimeout,
			},
			bound: 16, ends: []int{2, 8},
		},
		{
			name:  "an unknown function lifts before its prepare",
			sql:   []string{SaveStatementTimeout, LiftDefaultStatementTimeout, `select pg_catalog.pg_advisory_xact_lock(k) from custom_lock_keys($1) k`, RestoreStatementTimeout},
			bound: 16, ends: []int{2, 4},
		},
		{
			name:  "a composite descriptor lifts before its prepare",
			sql:   []string{SaveStatementTimeout, LiftDefaultStatementTimeout, `select pg_catalog.pg_advisory_xact_lock((row(1)::part_rows).k)`, RestoreStatementTimeout},
			bound: 16, ends: []int{2, 4},
		},
		{
			name:  "a dotted field function lifts before its prepare",
			sql:   []string{SaveStatementTimeout, LiftDefaultStatementTimeout, `select pg_catalog.pg_advisory_xact_lock(v.lock_key) from (values (1)) as v(k)`, RestoreStatementTimeout},
			bound: 16, ends: []int{2, 4},
		},
		{
			name:  "an unpinned owner overload lifts before its prepare",
			sql:   []string{SaveStatementTimeout, LiftDefaultStatementTimeout, `select locked_key from public.owner_lock('exclusive', $1, $2::pg_catalog.text[], 0, 0) as owner_lock`, RestoreStatementTimeout},
			bound: 16, ends: []int{2, 4},
		},
		{
			name:  "the registry's wait over owner keys shares one part with its lift",
			sql:   []string{SaveStatementTimeout, LiftDefaultStatementTimeout, ownerKeysWait, RestoreStatementTimeout},
			bound: 16, ends: []int{4},
		},
		{
			name: "an unqualified derived lock lifts before its prepare",
			sql: []string{SaveStatementTimeout, LiftDefaultStatementTimeout,
				pullRequestHeadsLock,
				RestoreStatementTimeout},
			bound: 16, ends: []int{2, 4},
		},
		{
			name: "a size end before a lift needs the lift in its own part",
			sql: []string{
				"select 0", SaveStatementTimeout, LiftDefaultStatementTimeout, rowLock, RestoreStatementTimeout,
				SaveStatementTimeout, LiftDefaultStatementTimeout, rowLock, RestoreStatementTimeout,
			},
			bound: 2, ends: []int{2, 3, 5, 7, 9},
		},
		{
			name: "a size end during a lift starts the next part lifted",
			sql: []string{
				SaveStatementTimeout, LiftDefaultStatementTimeout, rowLock, RestoreStatementTimeout,
				SaveStatementTimeout, LiftDefaultStatementTimeout, rowLock, RestoreStatementTimeout,
			},
			sizes: []int{0, 0, 3, 1, 0, 0, 0, 0},
			bound: 3, ends: []int{2, 3, 8},
		},
		{
			name: "an advisory lock before a row lock splits at the row locks lift",
			sql: []string{
				SaveStatementTimeout, LiftDefaultStatementTimeout, advisory, RestoreStatementTimeout,
				SaveStatementTimeout, LiftDefaultStatementTimeout, rowLock, RestoreStatementTimeout,
			},
			bound: 16, ends: []int{6, 8},
		},
		{
			name: "metadata, primary owners and their retakes share one part",
			sql: []string{
				"update head_metadata set digest = null", "insert into applied_effects values (1)",
				SaveStatementTimeout, LiftDefaultStatementTimeout, ownerKeysWait, RestoreStatementTimeout,
				SaveStatementTimeout, LiftDefaultStatementTimeout, ownerKeysWait, RestoreStatementTimeout,
				"select 1 from owner_rows for no key update", "insert into owner_events values (1)",
				SaveStatementTimeout, LiftDefaultStatementTimeout, ownerKeysWait, RestoreStatementTimeout,
				"select 1 from owner_rows for no key update", "insert into owner_events values (2)",
				"update linked_reads set due = true",
			},
			bound: 32, ends: []int{19},
		},
		{
			name:  "one statement may exceed the size bound",
			sql:   []string{"select 0", "select 1", "select 2", "select 3"},
			sizes: []int{3, 9, 2, 1},
			bound: 4, ends: []int{1, 2, 4},
		},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			var batch pgx.Batch
			for _, sql := range test.sql {
				batch.Queue(sql)
			}
			size := func(index int) (int, error) {
				if test.sizes != nil {
					return test.sizes[index], nil
				}
				return 1, nil
			}
			var ends, sent []int
			lifted := false
			for start := 0; start < len(test.sql); {
				end, nextLifted, err := partEnd(batch.QueuedQueries, start, test.bound, size, lifted)
				if err != nil {
					t.Fatalf("cut the part from statement %d: %v", start, err)
				}
				if end <= start || end > len(test.sql) {
					t.Fatalf("part from %d ends at %d, outside the remaining statements", start, end)
				}
				total := 0
				for index := start; index < end; index++ {
					bytes, _ := size(index)
					total += bytes
					sent = append(sent, index)
				}
				if total > test.bound && end-start > 1 {
					t.Errorf("part [%d:%d] carries %d bytes above its bound %d", start, end, total, test.bound)
				}
				ends = append(ends, end)
				for index := start; index < end; index++ {
					batch.QueuedQueries[index] = nil
				}
				start, lifted = end, nextLifted
			}
			if !slices.Equal(ends, test.ends) {
				t.Errorf("parts end at %v, want %v", ends, test.ends)
			}
			want := make([]int, len(test.sql))
			for index := range want {
				want[index] = index
			}
			if !slices.Equal(sent, want) {
				t.Errorf("sent statement indices %v, want %v once each in queue order", sent, want)
			}
		})
	}
}

func TestAFailedBuildEndsThePartAtItsStatement(t *testing.T) {
	t.Parallel()
	failed := errors.New("encode the arguments")
	size := func(index int) (int, error) {
		if index == 2 {
			return 0, failed
		}
		return 1, nil
	}
	var batch pgx.Batch
	for range 4 {
		batch.Queue("select 1")
	}
	if end, _, err := partEnd(batch.QueuedQueries, 0, 8, size, false); end != 2 || !errors.Is(err, failed) {
		t.Fatalf("the part ends at %d with %v, want it to end at the failed statement 2 with its failure", end, err)
	}
	if end, _, err := partEnd(batch.QueuedQueries, 2, 8, size, false); end != 2 || !errors.Is(err, failed) {
		t.Fatalf("a part starting at the failed statement ends at %d with %v, want 2 and its failure, so nothing of it is sent", end, err)
	}
}

func TestAWritePhasePastTheSendBoundRunsEveryStatementInOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	admin := adminDatabaseURL(t)
	config, err := ConnConfig(testdb.DatabaseOn(t, admin.String(), "", "dispatch_test"))
	if err != nil {
		t.Fatalf("parse the test database's URL: %v", err)
	}
	sent := &sentBatches{}
	config.Tracer = sent
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("connect to the test database: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `create temporary table parted_send (
		position bigserial primary key,
		statement int not null,
		bytes int not null
	)`); err != nil {
		t.Fatalf("create the table the write phase inserts into: %v", err)
	}

	const statements = 12
	payload := strings.Repeat("x", sendBound/4+1)

	const insert = `insert into parted_send (statement, bytes) values ($1, length($2::text))`
	var batch WriteBatch
	var ran []int
	var built []int
	for index := range statements {
		var queued Queued
		if index%2 == 0 {
			queued = batch.Queue("insert a statement's row", insert, index, payload)
		} else {
			queued = batch.QueueBuilt("insert a statement's row", insert, func() ([]any, error) {
				built = append(built, index)
				return []any{index, payload}, nil
			})
		}
		queued.Exec(func(pgconn.CommandTag) error {
			ran = append(ran, index)
			return nil
		})
	}
	if err := batch.Send(ctx, tx); err != nil {
		t.Fatalf("send the write phase: %v", err)
	}
	if len(sent.batches) < 2 {
		t.Fatalf("the write phase went as the batches %v, want more than one", sent.batches)
	}

	rows, err := tx.Query(ctx, `select statement, bytes from parted_send order by position`)
	if err != nil {
		t.Fatalf("read the rows the write phase inserted: %v", err)
	}
	defer rows.Close()
	var inserted []int
	for rows.Next() {
		var statement, bytes int
		if err := rows.Scan(&statement, &bytes); err != nil {
			t.Fatalf("scan a row the write phase inserted: %v", err)
		}
		if bytes != len(payload) {
			t.Errorf("statement %d inserted a payload of %d bytes, want %d", statement, bytes, len(payload))
		}
		inserted = append(inserted, statement)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the rows the write phase inserted: %v", err)
	}

	want := make([]int, statements)
	for index := range want {
		want[index] = index
	}
	if !slices.Equal(inserted, want) {
		t.Errorf("the table holds rows, in insert order, of statements %v, want %v, each once and in order", inserted, want)
	}
	if !slices.Equal(ran, want) {
		t.Errorf("the callbacks ran for statements %v, want %v, each once and in order", ran, want)
	}
	if want := []int{1, 3, 5, 7, 9, 11}; !slices.Equal(built, want) {
		t.Errorf("the lazy statements built %v, want %v once each in queue order, including at size ends", built, want)
	}
	var missing []int
	for _, carried := range sent.batches {
		if first := carried[len(carried)-1] + 1; first < statements && !slices.Contains(inserted, first) {
			missing = append(missing, first)
		}
	}
	if len(missing) > 0 {
		t.Errorf("statements %v begin the parts after the batches %v, but the table holds no row of them", missing, sent.batches)
	}
}

func TestOnlyTheStatementOfALongListIsPlannedForItsValues(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	admin := adminDatabaseURL(t)
	conn, err := pgx.Connect(ctx, testdb.DatabaseOn(t, admin.String(), "", "dispatch_test"))
	if err != nil {
		t.Fatalf("connect to the test database: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	const mode = `select pg_catalog.current_setting('plan_cache_mode')`
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatalf("begin a transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, "set local plan_cache_mode = force_generic_plan"); err != nil {
		t.Fatal(err)
	}
	names := []string{"a long list", "after it", "a short list", "a second long list", "after both"}
	modes := make([]string, len(names))
	if err := RunWrite(ctx, tx, func(b *WriteBatch) error {
		for index, queued := range []Queued{
			b.QueueList(longList, names[0], mode),
			b.Queue(names[1], mode),
			b.QueueList(longList-1, names[2], mode),
			b.QueueList(longList, names[3], mode),
			b.Queue(names[4], mode),
		} {
			queued.QueryRow(func(row pgx.Row) error { return row.Scan(&modes[index]) })
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if want := []string{"force_custom_plan", "force_generic_plan", "force_generic_plan", "force_custom_plan", "force_generic_plan"}; !slices.Equal(modes, want) {
		t.Errorf("%v ran under %v, want %v", names, modes, want)
	}

	failing, err := tx.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := RunWrite(ctx, failing, func(b *WriteBatch) error {
		b.QueueList(longList, "fail", "select 1/0")
		return nil
	}); err == nil {
		t.Fatal("the statement of a long list that divides by zero succeeded")
	}
	if err := failing.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	var after string
	if err := tx.QueryRow(ctx, mode).Scan(&after); err != nil || after != "force_generic_plan" {
		t.Errorf("after the savepoint of a failed long list the transaction runs under %q, want force_generic_plan: %v", after, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(ctx, mode).Scan(&after); err != nil || after != "auto" {
		t.Errorf("after the transaction its connection runs under %q, want auto: %v", after, err)
	}
}

func TestDeferredOwnerStatementsKeepTheirScopeAndRunLast(t *testing.T) {
	t.Parallel()
	background := context.Background()
	system, request := openRequestProbe(t)
	ctx := WithOwnerRules(WithViewer(background, Viewer{Sees: []string{"PUB"}}), "PATCH /probe", []ownerrule.Rule{probeRule})
	for _, statement := range []string{
		`create table deferred_owner_probe (wanted int[] not null, seen int[] not null)`,
		`create function record_deferred_owner_probe(wanted int[]) returns void
			language sql security definer set search_path = pg_catalog, public, pg_temp as $$
			insert into deferred_owner_probe
			select wanted, array_agg(id order by id) from rls_probe
		$$`,
		`revoke all on function record_deferred_owner_probe(int[]) from public, dispatch_app`,
	} {
		if _, err := system.Pool.Exec(background, statement); err != nil {
			t.Fatal(err)
		}
	}
	record := func(values []any) (string, string, []any) {
		ids := make([]int, len(values))
		for index, value := range values {
			ids[index] = value.(int)
		}
		return "record the deferred owner write", `select record_deferred_owner_probe($1::int[])`, []any{ids}
	}
	insertPublic := func(values []any) (string, string, []any) {
		ids := make([]int, len(values))
		for index, value := range values {
			ids[index] = value.(int)
		}
		return "write deferred request rows", `insert into rls_probe
			select id, 'PUB' from unnest($1::int[]) id where current_user = 'dispatch_app'`, []any{ids}
	}
	begin := func(t *testing.T) pgx.Tx {
		tx, err := request.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(background) })
		return tx
	}
	t.Run("request cannot call private maintenance", func(t *testing.T) {
		if _, err := request.Exec(ctx, `select record_deferred_owner_probe(array[40])`); !refusedByPolicy(err) {
			t.Fatalf("private maintenance returned %v, want insufficient privilege", err)
		}
	})
	t.Run("grouped owner work follows ordinary writes and restores each scope", func(t *testing.T) {
		tx := begin(t)
		var batch WriteBatch
		batch.QueueLast("shared key", 12, insertPublic)
		QueueAsOwner(&batch, probeRule, func(b *WriteBatch) {
			b.QueueLast("shared key", 40, record)
		})
		batch.Queue("", `insert into rls_probe values (10, 'PUB')`)
		QueueAsOwner(&batch, probeRule, func(b *WriteBatch) {
			QueueAsOwner(b, probeRule, func(b *WriteBatch) {
				b.QueueLast("shared key", 41, record)
			})
			b.Queue("", `insert into rls_probe values (11, 'PRIV')`)
		})
		batch.QueueLast("after the owner", 13, insertPublic)
		if err := batch.Send(ctx, tx); err != nil {
			t.Fatal(err)
		}
		if got := readProbe(t, ctx, tx); !slices.Equal(got, []int{1, 10, 12, 13}) {
			t.Fatalf("request rows after deferred work = %v, want [1 10 12 13]", got)
		}
		if err := AsOwner(ctx, tx, probeRule, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `select wanted, seen from deferred_owner_probe`)
			if err != nil {
				return err
			}
			defer rows.Close()
			if !rows.Next() {
				t.Fatalf("deferred owner work recorded no call: %v", rows.Err())
			}
			var wanted, seen []int
			if err := rows.Scan(&wanted, &seen); err != nil {
				return err
			}
			if !slices.Equal(wanted, []int{40, 41}) || !slices.Equal(seen, []int{1, 2, 3, 10, 11, 12}) {
				t.Errorf("deferred owner call wanted=%v seen=%v, want [40 41] and [1 2 3 10 11 12]", wanted, seen)
			}
			if rows.Next() {
				t.Error("the grouped deferred owner statement ran more than once")
			}
			return rows.Err()
		}); err != nil {
			t.Fatal(err)
		}
		if err := RunWrite(ctx, tx, func(b *WriteBatch) error {
			b.Queue("", `insert into rls_probe values (14, 'PRIV')`)
			return nil
		}); !refusedByPolicy(err) {
			t.Fatalf("later request write returned %v, want row-security refusal", err)
		}
	})
	t.Run("undeclared deferred rule sends no statements", func(t *testing.T) {
		tx := begin(t)
		undeclared := WithOwnerRules(ctx, "PATCH /undeclared", nil)
		var batch WriteBatch
		batch.Queue("", `insert into rls_probe values (30, 'PUB')`)
		QueueAsOwner(&batch, probeRule, func(b *WriteBatch) {
			b.QueueLast("private maintenance", 40, record)
		})
		if err := batch.Send(undeclared, tx); !errors.Is(err, ErrOwnerRuleNotDeclared) || !strings.Contains(err.Error(), "PATCH /undeclared") {
			t.Fatalf("undeclared deferred work returned %v, want route owner-rule refusal", err)
		}
		if got := readProbe(t, ctx, tx); !slices.Equal(got, []int{1}) {
			t.Fatalf("refused batch wrote rows: %v", got)
		}
	})
	t.Run("system transaction remains the owner", func(t *testing.T) {
		tx, err := system.Pool.Begin(background)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = tx.Rollback(background) }()
		var batch WriteBatch
		QueueAsOwner(&batch, probeRule, func(b *WriteBatch) {
			b.QueueLast("private maintenance", 40, record)
		})
		if err := batch.Send(background, tx); err != nil {
			t.Fatal(err)
		}
		if got := readProbe(t, background, tx); !slices.Equal(got, []int{1, 2, 3}) {
			t.Fatalf("system rows after deferred work = %v, want [1 2 3]", got)
		}
		var role string
		if err := tx.QueryRow(background, `select current_user::text`).Scan(&role); err != nil || IsRequestRole(role) {
			t.Fatalf("system role after deferred work = %q, error %v", role, err)
		}
	})
}

func TestAWritePhaseRefusesLazyBuildsInOrder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openEmptyTestStore(t)
	for _, prefix := range []bool{false, true} {
		t.Run(fmt.Sprintf("a sent prefix %t", prefix), func(t *testing.T) {
			t.Parallel()
			tx, err := database.Pool.Begin(ctx)
			if err != nil {
				t.Fatalf("begin the write's transaction: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, `create temporary table lazy_refusal (id int primary key)`); err != nil {
				t.Fatalf("create the write's table: %v", err)
			}
			var batch WriteBatch
			var built, ran []int
			if prefix {
				batch.QueueBuilt("write the prefix", `insert into lazy_refusal values (1)`, func() ([]any, error) {
					built = append(built, 0)
					return nil, nil
				}).Exec(func(pgconn.CommandTag) error {
					ran = append(ran, 0)
					return nil
				})
				batch.QueueLockWait("lock the prefix", `select 1 from lazy_refusal for no key update`)
			}
			refused := errors.New("invalid graph values")
			batch.QueueBuilt("refuse the write", `select 1`, func() ([]any, error) {
				built = append(built, 1)
				if prefix && !slices.Equal(ran, []int{0}) {
					return nil, errors.New("built beyond the lift before sending its prefix")
				}
				return nil, refused
			})
			batch.QueueBuilt("must not build", `insert into lazy_refusal values (2)`, func() ([]any, error) {
				built = append(built, 2)
				return nil, nil
			})
			if err := batch.Send(ctx, tx); !errors.Is(err, refused) || err.Error() != "refuse the write: invalid graph values" {
				t.Fatalf("send the refused write: %v, want its wrapped build refusal", err)
			}
			wantBuilt, wantRows := []int{1}, 0
			if prefix {
				wantBuilt, wantRows = []int{0, 1}, 1
			}
			if !slices.Equal(built, wantBuilt) {
				t.Errorf("built %v, want %v once each, ending at the refusal", built, wantBuilt)
			}
			var rows int
			if err := tx.QueryRow(ctx, `select count(*) from lazy_refusal`).Scan(&rows); err != nil {
				t.Fatalf("read what ran before the refusal: %v", err)
			}
			if rows != wantRows {
				t.Errorf("the refused write inserted %d rows, want its %d prefix rows alone", rows, wantRows)
			}
		})
	}
}

func TestAnOwnerLockBatchPreservesItsLockAndReadFailures(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, owners := openOwnerLockStore(t)
	t.Run("a guarded read that finds no row", func(t *testing.T) {
		t.Parallel()
		conn, err := pgx.ConnectConfig(ctx, database.Pool.Config().ConnConfig.Copy())
		if err != nil {
			t.Fatalf("open the guarded read's connection: %v", err)
		}
		defer func() { _ = conn.Close(ctx) }()
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the guarded read's transaction: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		const sql = `select title from issues where key = $1`
		var title string
		if err := LockOwnerAndRead(ctx, tx, owners.issueA, sql, []any{owners.issueA.Key}, &title); err != nil {
			t.Fatalf("warm the guarded read's statements: %v", err)
		}
		var wire bytes.Buffer
		conn.PgConn().Frontend().Trace(&wire, pgproto3.TracerOptions{SuppressTimestamps: true})
		for _, missing := range []string{"absent", "absent-again"} {
			wire.Reset()
			err = LockOwnerAndRead(ctx, tx, owners.issueA, sql, []any{missing}, &title)
			if err != pgx.ErrNoRows {
				t.Fatalf("the guarded read answered %v, want pgx.ErrNoRows with no lock-failure wrapper", err)
			}
			if strings.Contains(wire.String(), "\tParse\t") || strings.Contains(wire.String(), "\tClose\t") {
				t.Fatalf("an expected missing row invalidated warmed statements:\n%s", wire.String())
			}
		}
	})
	t.Run("a guarded read whose scan fails", func(t *testing.T) {
		t.Parallel()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the guarded read's transaction: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		var n int
		err = LockOwnerAndRead(ctx, tx, owners.issueA, `select 'not an integer'::text`, nil, &n)
		var scanErr pgx.ScanArgError
		if !errors.As(err, &scanErr) || strings.HasPrefix(err.Error(), "lock ") {
			t.Fatalf("the guarded read answered %v, want its scan failure with no lock-failure wrapper", err)
		}
	})
	t.Run("a batch error after an absent guarded read", func(t *testing.T) {
		t.Parallel()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the guarded read's transaction: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		var title string
		err = LockOwnerAndRead(ctx, failAfterGuardedRead{Tx: tx}, owners.issueA,
			`select title from issues where key = $1`, []any{"absent"}, &title)
		if !ReadSQLState(err).Is(pgerrcode.DivisionByZero) {
			t.Fatalf("the failed batch answered %v, want its SQLSTATE 22012 rather than the read's absence", err)
		}
	})
	t.Run("a lock whose context already ended", func(t *testing.T) {
		t.Parallel()
		tx, err := database.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the lock's transaction: %v", err)
		}
		defer func() { _ = tx.Rollback(ctx) }()
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		err = LockOwner(canceled, tx, owners.issueB)
		if !errors.Is(err, context.Canceled) || !strings.HasPrefix(err.Error(), "lock issue FLT-2: ") {
			t.Fatalf("the lock answered %v, want its owner-named context cancellation", err)
		}
	})
	t.Run("a guarded read whose lock fails before any result", func(t *testing.T) {
		t.Parallel()
		config := database.Pool.Config().ConnConfig.Copy()
		config.DefaultQueryExecMode = pgx.QueryExecModeExec
		conn, err := pgx.ConnectConfig(ctx, config)
		if err != nil {
			t.Fatalf("connect in the exec mode: %v", err)
		}
		defer func() { _ = conn.Close(ctx) }()
		tx, err := conn.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the guarded read's transaction: %v", err)
		}
		canceled, cancel := context.WithCancel(ctx)
		cancel()
		var title string
		err = LockOwnerAndRead(canceled, tx, owners.issueB, `select title from issues where key = $1`, []any{owners.issueB.Key}, &title)
		if !errors.Is(err, context.Canceled) || !strings.HasPrefix(err.Error(), "lock issue FLT-2: ") {
			t.Fatalf("the guarded read answered %v, want its lock's owner-named context cancellation", err)
		}
	})
}

type failAfterGuardedRead struct{ pgx.Tx }

func (tx failAfterGuardedRead) SendBatch(ctx context.Context, batch *pgx.Batch) pgx.BatchResults {
	batch.Queue(`select 1/0`)
	return tx.Tx.SendBatch(ctx, batch)
}

type sentBatches struct{ batches [][]int }

func (s *sentBatches) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	var carried []int
	for _, query := range data.Batch.QueuedQueries {
		statement, _ := query.Arguments[0].(int)
		carried = append(carried, statement)
	}
	s.batches = append(s.batches, carried)
	return ctx
}

func (*sentBatches) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*sentBatches) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (*sentBatches) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	return ctx
}

func (*sentBatches) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
