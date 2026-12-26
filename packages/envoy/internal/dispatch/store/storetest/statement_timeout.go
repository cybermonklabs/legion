package storetest

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

type RowQuerier interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}

const statementTimeoutRead = `select setting::bigint from pg_settings where name = 'statement_timeout'`

func StatementTimeoutIn(t testing.TB, q RowQuerier, where string) time.Duration {
	t.Helper()
	var milliseconds int64
	if err := q.QueryRow(context.Background(), statementTimeoutRead).Scan(&milliseconds); err != nil {
		t.Fatalf("read statement_timeout %s: %v", where, err)
	}
	return time.Duration(milliseconds) * time.Millisecond
}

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

func ProbeRestores(batch *pgx.Batch, seen *[]time.Duration) *pgx.Batch {
	probed := &pgx.Batch{}
	for _, queued := range batch.QueuedQueries {
		if queued.SQL == store.RestoreStatementTimeout {
			probe := &pgx.QueuedQuery{SQL: statementTimeoutRead}
			probe.QueryRow(func(row pgx.Row) error {
				var milliseconds int64
				if err := row.Scan(&milliseconds); err != nil {
					return err
				}
				*seen = append(*seen, time.Duration(milliseconds)*time.Millisecond)
				return nil
			})
			probed.QueuedQueries = append(probed.QueuedQueries, probe)
		}
		probed.QueuedQueries = append(probed.QueuedQueries, queued)
	}
	return probed
}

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
