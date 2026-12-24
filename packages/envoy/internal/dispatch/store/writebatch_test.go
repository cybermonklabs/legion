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

// A part ends wherever its next statement would pass the bound and after each lift of a lock
// wait's default statement_timeout, so the lock queued after a lift is prepared once the lift
// runs: each statement is sent in exactly one part, in queue order, no part passes the bound but a
// statement alone, and no lift shares its part with a statement after it.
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
	for _, row := range []struct {
		name  string
		lifts []int
	}{
		{name: "the bound alone"},
		{name: "the bound and the lifts", lifts: []int{0, 4, 8}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			lift := func(index int) bool { return slices.Contains(row.lifts, index) }
			var ends []int
			for start := 0; start < len(sizes); {
				end, err := partEnd(start, len(sizes), bound, size, lift)
				if err != nil {
					t.Fatalf("cut the part from statement %d: %v", start, err)
				}
				if end <= start {
					t.Fatalf("the part from statement %d ends at %d, sending nothing", start, end)
				}
				if total := sum(start, end); total > bound && end-start > 1 {
					t.Errorf("statements %d to %d carry %d bytes, past the bound of %d", start, end-1, total, bound)
				}
				for index := start; index < end-1; index++ {
					if lift(index) {
						t.Errorf("statement %d, a lift, shares the part of statements %d to %d with the statements after it", index, start, end-1)
					}
				}
				if end < len(sizes) && !lift(end-1) && sum(start, end+1) <= bound {
					t.Errorf("the part from statement %d ends at %d although statement %d fits under the bound of %d and no lift ends the part", start, end, end, bound)
				}
				ends = append(ends, end)
				start = end
			}
			if len(ends) < 2 || ends[len(ends)-1] != len(sizes) {
				t.Fatalf("the parts end at %v, want the phase cut and every one of its %d statements sent", ends, len(sizes))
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
	noLift := func(int) bool { return false }
	if end, err := partEnd(0, 4, 8, size, noLift); end != 2 || !errors.Is(err, failed) {
		t.Fatalf("the part ends at %d with %v, want it to end at the failed statement 2 with its failure", end, err)
	}
	if end, err := partEnd(2, 4, 8, size, noLift); end != 2 || !errors.Is(err, failed) {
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
