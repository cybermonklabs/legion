package storetest

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testcleanup"
)

// RowQuerier is what a statement_timeout is read on: a pool, a transaction or a connection.
type RowQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

const statementTimeoutRead = `select setting::bigint from pg_settings where name = 'statement_timeout'`

// StatementTimeoutIn reads the statement_timeout in force on q, as pg_settings holds it in
// milliseconds; where says where for a failure.
func StatementTimeoutIn(t testing.TB, q RowQuerier, where string) time.Duration {
	t.Helper()
	var milliseconds int64
	if err := q.QueryRow(context.Background(), statementTimeoutRead).Scan(&milliseconds); err != nil {
		t.Fatalf("read statement_timeout %s: %v", where, err)
	}
	return time.Duration(milliseconds) * time.Millisecond
}

// BoundedTransaction begins a transaction on database's pool that sets bound of its own, as a
// caller's transaction with a bound of its own does; t's cleanup rolls it back.
func BoundedTransaction(t testing.TB, database *store.Store, bound time.Duration) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the caller's transaction: %v", err)
	}
	testcleanup.Add(t, func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(ctx, store.StatementTimeoutSetting(bound)); err != nil {
		t.Fatalf("bound the caller's transaction: %v", err)
	}
	return tx
}

// RecordStatementTimeouts puts on table, in database, a statement-level trigger that records the
// statement_timeout in force inside each statement of events on it (`insert`, `insert or update`,
// `insert or update or delete`), and answers the function that reads, on q, what it recorded, in
// order. The table it records into, statement_timeouts_seen, and the trigger's function are the
// database's own, so a database takes one recording.
func RecordStatementTimeouts(t testing.TB, database *store.Store, table, events string) func(q RowQuerier) []time.Duration {
	t.Helper()
	ctx := context.Background()
	for _, statement := range []string{
		`create table statement_timeouts_seen (seen bigserial primary key, milliseconds bigint not null)`,
		`create function record_statement_timeout() returns trigger language plpgsql as $$
		begin
			insert into statement_timeouts_seen (milliseconds)
			select setting::bigint from pg_settings where name = 'statement_timeout';
			return null;
		end $$`,
		`create trigger record_statement_timeout after ` + events + ` on ` + table +
			` for each statement execute function record_statement_timeout()`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("record the statement_timeout of each statement on %s: %v", table, err)
		}
	}
	return func(q RowQuerier) []time.Duration {
		t.Helper()
		var milliseconds []int64
		if err := q.QueryRow(ctx, `select coalesce(array_agg(milliseconds order by seen), '{}') from statement_timeouts_seen`).Scan(&milliseconds); err != nil {
			t.Fatalf("read the statement_timeouts recorded on %s: %v", table, err)
		}
		seen := make([]time.Duration, len(milliseconds))
		for index, each := range milliseconds {
			seen[index] = time.Duration(each) * time.Millisecond
		}
		return seen
	}
}

// ProbeRestores answers batch with a read of the statement_timeout in force queued just before
// each statement that gives a bounded statement's transaction its earlier bound back
// (store.RestoreStatementTimeout), each read adding what it reads to seen: the bound the statement
// before it ran under, read in the same transaction with nothing between them. A test's probe
// sends the answer where the code under test sent batch.
func ProbeRestores(batch *pgx.Batch, seen *[]time.Duration) *pgx.Batch {
	probed := &pgx.Batch{}
	for _, queued := range batch.QueuedQueries {
		if queued.SQL == store.RestoreStatementTimeout {
			probed.QueuedQueries = append(probed.QueuedQueries, boundProbe(func(bound time.Duration) { *seen = append(*seen, bound) }))
		}
		probed.QueuedQueries = append(probed.QueuedQueries, queued)
	}
	return probed
}

// ProbeAfter answers batch with a read of the statement_timeout in force queued right after each
// query whose text is statement, each read handing what it reads to record: the bound statement ran
// under, for a batch that sets none between the two. It suits a wait whose batch gives no earlier
// bound back, where ProbeRestores finds nothing to read before.
func ProbeAfter(batch *pgx.Batch, statement string, record func(time.Duration)) *pgx.Batch {
	probed := &pgx.Batch{}
	for _, queued := range batch.QueuedQueries {
		probed.QueuedQueries = append(probed.QueuedQueries, queued)
		if queued.SQL == statement {
			probed.QueuedQueries = append(probed.QueuedQueries, boundProbe(record))
		}
	}
	return probed
}

func boundProbe(record func(time.Duration)) *pgx.QueuedQuery {
	probe := &pgx.QueuedQuery{SQL: statementTimeoutRead}
	probe.QueryRow(func(row pgx.Row) error {
		var milliseconds int64
		if err := row.Scan(&milliseconds); err != nil {
			return err
		}
		record(time.Duration(milliseconds) * time.Millisecond)
		return nil
	})
	return probe
}

// WithoutStatementTimeout runs write in a transaction of its own on db with its statement_timeout
// off, transaction-local, so no pooled connection carries it on: for a corpus's write of a size no
// statement of production's writes, which the role's default (store.RoleStatementTimeout) would
// cut on a busy machine, while the code under test keeps it.
func WithoutStatementTimeout(ctx context.Context, db interface {
	Begin(context.Context) (pgx.Tx, error)
}, write func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, db, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `select set_config('statement_timeout', '0', true)`); err != nil {
			return fmt.Errorf("turn the statement_timeout off: %w", err)
		}
		return write(tx)
	})
}
