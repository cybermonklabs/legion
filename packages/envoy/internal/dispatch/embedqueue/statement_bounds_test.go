package embedqueue

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// The coverage pass's read of whether rows of another identity exist (foreignRowsExist) runs in
// the pipeline foreignRowsRead builds, read-only under foreignRowsStatementTimeout rather than the
// role's default, which a store that holds no such row reads every covered row past. A read of
// the settings queued after the read, in the same implicit transaction, reads them where the read
// ran. The pool's own are the role's default and read-write before and after: the settings end
// with the pipeline's transaction.
func TestTheForeignRowsReadRunsUnderItsOwnBound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	if before := statementTimeoutOn(t, database.Pool, "on the pool before the read"); before != store.RoleStatementTimeout {
		t.Fatalf("statement_timeout = %s on the pool before the read, want the role's default %s, or this test reads nothing", before, store.RoleStatementTimeout)
	}

	foreign := true
	batch := foreignRowsRead(configuredIdentity, &foreign)
	var milliseconds int64
	var readOnly string
	batch.Queue(`select (select setting::bigint from pg_settings where name = 'statement_timeout'), current_setting('transaction_read_only')`).
		QueryRow(func(row pgx.Row) error { return row.Scan(&milliseconds, &readOnly) })
	if err := database.Pool.SendBatch(ctx, batch).Close(); err != nil {
		t.Fatalf("send the foreign rows read: %v", err)
	}
	if foreign {
		t.Fatalf("the foreign rows read found a row of another identity on an empty store")
	}
	if bound := time.Duration(milliseconds) * time.Millisecond; bound != foreignRowsStatementTimeout || readOnly != "on" {
		t.Fatalf("statement_timeout = %s and transaction_read_only = %s where the foreign rows read ran, want its own bound, %s, and on",
			bound, readOnly, foreignRowsStatementTimeout)
	}

	if after := statementTimeoutOn(t, database.Pool, "on the pool after the read"); after != store.RoleStatementTimeout {
		t.Fatalf("statement_timeout = %s on the pool after the read, want the role's default %s: the bound must not follow a pooled connection",
			after, store.RoleStatementTimeout)
	}
	var after string
	if err := database.Pool.QueryRow(ctx, `show transaction_read_only`).Scan(&after); err != nil || after != "off" {
		t.Fatalf("transaction_read_only = %s (%v) on the pool after the read, want off", after, err)
	}
}

// The queue's scan (scanPending) and its commit (commitEmbeddings) each run their one statement
// under a bound of their own, scanStatementTimeout and commitStatementTimeout, rather than the
// role's default. A statement-level trigger on embeddings, which both statements update, records
// the statement_timeout in force inside each statement, so the bound is read where the statement
// runs. The pool's own is the role's default before and after: the bound is local to each
// statement's own transaction.
func TestTheQueuesScanAndCommitRunUnderTheirOwnBounds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssue(t, database, "BOUND", "BOUND-1", "A bounded title")
	seen := recordStatementTimeouts(t, database, "embeddings")
	deps := Deps{Store: database, Embedder: &fakeEmbedder{}}

	rows, settled, err := scanPending(ctx, deps)
	if err != nil || len(rows) != 1 || settled != 0 {
		t.Fatalf("scanPending = %v, %d settled, %v, want the one pending row", rows, settled, err)
	}
	if got := seen(); !slices.Equal(got, []time.Duration{scanStatementTimeout}) {
		t.Fatalf("the scan's statement ran under statement_timeout %v, want its own bound, [%s]", got, scanStatementTimeout)
	}
	succeeded, permanent, err := commitEmbeddings(ctx, deps, rows, [][]float32{oneVector()})
	if err != nil || succeeded != 1 || len(permanent) != 0 {
		t.Fatalf("commitEmbeddings = %d succeeded, %d permanent, %v, want the one row committed", succeeded, len(permanent), err)
	}
	if got := seen(); !slices.Equal(got, []time.Duration{scanStatementTimeout, commitStatementTimeout}) {
		t.Fatalf("the scan's and the commit's statements ran under statement_timeout %v, want their own bounds, [%s %s]",
			got, scanStatementTimeout, commitStatementTimeout)
	}
	if after := statementTimeoutOn(t, database.Pool, "on the pool after the scan and the commit"); after != store.RoleStatementTimeout {
		t.Fatalf("statement_timeout = %s on the pool after the scan and the commit, want the role's default %s: each bound must end with its statement's transaction",
			after, store.RoleStatementTimeout)
	}
}

// statementTimeoutOn reads the statement_timeout in force on q, as pg_settings holds it in
// milliseconds; where says where for a failure.
func statementTimeoutOn(t *testing.T, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, where string) time.Duration {
	t.Helper()
	var milliseconds int64
	if err := q.QueryRow(context.Background(), `select setting::bigint from pg_settings where name = 'statement_timeout'`).Scan(&milliseconds); err != nil {
		t.Fatalf("read statement_timeout %s: %v", where, err)
	}
	return time.Duration(milliseconds) * time.Millisecond
}

// recordStatementTimeouts puts on table, in the test's own database, a statement-level trigger
// that records the statement_timeout in force inside each statement that inserts, updates or
// deletes rows of it, and answers the function that reads what it recorded, in order.
func recordStatementTimeouts(t *testing.T, database *store.Store, table string) func() []time.Duration {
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
		`create trigger record_statement_timeout after insert or update or delete on ` + table +
			` for each statement execute function record_statement_timeout()`,
	} {
		if _, err := database.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("record the statement_timeout of each statement on %s: %v", table, err)
		}
	}
	return func() []time.Duration {
		t.Helper()
		rows, err := database.Pool.Query(ctx, `select milliseconds from statement_timeouts_seen order by seen`)
		if err != nil {
			t.Fatalf("read the statement_timeouts recorded on %s: %v", table, err)
		}
		defer rows.Close()
		var seen []time.Duration
		for rows.Next() {
			var milliseconds int64
			if err := rows.Scan(&milliseconds); err != nil {
				t.Fatalf("read a statement_timeout recorded on %s: %v", table, err)
			}
			seen = append(seen, time.Duration(milliseconds)*time.Millisecond)
		}
		if err := rows.Err(); err != nil {
			t.Fatalf("read the statement_timeouts recorded on %s: %v", table, err)
		}
		return seen
	}
}
