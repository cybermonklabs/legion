package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

func TestPartsKeepEveryStatementInOrderWithinTheBound(t *testing.T) {
	t.Parallel()
	const bound = 8
	sizes := []int{3, 4, 2, 9, 1, 1, 12, 5, 8, 0}
	size := func(index int) (int, error) { return sizes[index], nil }
	sum := func(from, to int) int {
		total := 0
		for _, bytes := range sizes[from:to] {
			total += bytes
		}
		return total
	}

	var ends []int
	for start := 0; start < len(sizes); {
		end, err := partEnd(start, len(sizes), bound, size)
		if err != nil {
			t.Fatalf("cut the part from statement %d: %v", start, err)
		}
		if end <= start {
			t.Fatalf("the part from statement %d ends at %d, sending nothing", start, end)
		}
		if total := sum(start, end); total > bound && end-start > 1 {
			t.Errorf("statements %d to %d carry %d bytes, past the bound of %d", start, end-1, total, bound)
		}
		if end < len(sizes) && sum(start, end+1) <= bound {
			t.Errorf("the part from statement %d ends at %d although statement %d fits under the bound of %d", start, end, end, bound)
		}
		ends = append(ends, end)
		start = end
	}
	if len(ends) < 2 || ends[len(ends)-1] != len(sizes) {
		t.Fatalf("the parts end at %v, want the phase cut and every one of its %d statements sent", ends, len(sizes))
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
	if end, err := partEnd(0, 4, 8, size); end != 2 || !errors.Is(err, failed) {
		t.Fatalf("the part ends at %d with %v, want it to end at the failed statement 2 with its failure", end, err)
	}
	if end, err := partEnd(2, 4, 8, size); end != 2 || !errors.Is(err, failed) {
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
	for index := range statements {
		var queued Queued
		if index%2 == 0 {
			queued = batch.Queue("insert a statement's row", insert, index, payload)
		} else {
			queued = batch.QueueBuilt("insert a statement's row", insert, func() ([]any, error) {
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

func TestDeferredOwnerStatementsKeepTheirScopeAndRunLast(t *testing.T) {
	t.Parallel()
	background := context.Background()
	system, request := openRequestProbe(t)
	ctx := WithOwnerRules(WithViewer(background, Viewer{Sees: []string{"PUB"}}), "PATCH /probe", []OwnerRule{probeRule})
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
		if err := tx.QueryRow(background, `select current_user::text`).Scan(&role); err != nil || role == RequestRole {
			t.Fatalf("system role after deferred work = %q, error %v", role, err)
		}
	})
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
