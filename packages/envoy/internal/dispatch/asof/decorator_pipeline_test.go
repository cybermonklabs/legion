package asof_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A batch that Pipeline sends on a transaction at a cut runs its statements in order and stops at
// the first that fails: the setting queued before that statement has run, the statement after it
// has not, and a savepoint the batch ran inside hands the transaction back usable once it is
// rolled back to and released, the setting undone with it. The failing statement names a table
// Bind shadows, so the pipeline prepares it by name before the batch and closes it after, failed
// as the batch is. It ends by cancelling its own backend, so Postgres raises 57014 on that one
// statement with no timer deciding it.
func TestAPipelineAtACutStopsAtItsFailedStatementAndTheSavepointHandsTheTransactionBack(t *testing.T) {
	t.Parallel()
	const failing = `select case when pg_cancel_backend(pg_backend_pid()) then pg_sleep(5) end, (select count(*) from issues)`
	p := beginPipelineAtACut(t, failing)
	var before string
	if err := p.tx.QueryRow(p.atCut, "show statement_timeout").Scan(&before); err != nil {
		t.Fatalf("read statement_timeout before the batch: %v", err)
	}

	var set string
	ran, after := false, false
	batch := &pgx.Batch{}
	batch.Queue(`select set_config('statement_timeout', '4321', true)`).QueryRow(func(row pgx.Row) error { return row.Scan(&set) })
	batch.Queue(failing).Exec(func(pgconn.CommandTag) error { ran = true; return nil })
	batch.Queue(`select 1`).Exec(func(pgconn.CommandTag) error { after = true; return nil })
	err := asof.Pipeline(p.atCut, p.tx, batch)
	if failure := store.ReadSQLState(err); !failure.Is(pgerrcode.QueryCanceled) {
		t.Fatalf("Pipeline = %v, want the failing statement's 57014", err)
	}
	if set != "4321ms" || ran || after {
		t.Fatalf("the setting before the failing statement answered %q, the failing statement answered %t and the one after it %t; "+
			"want the setting run (4321ms, as Postgres shows it) and neither of the other two", set, ran, after)
	}

	if _, err := p.tx.Exec(p.atCut, "rollback to savepoint pipeline_failure"); err != nil {
		t.Fatalf("roll back to the savepoint: %v", err)
	}
	if _, err := p.tx.Exec(p.atCut, "release savepoint pipeline_failure"); err != nil {
		t.Fatalf("release the savepoint: %v", err)
	}
	var timeout string
	if err := p.tx.QueryRow(p.atCut, "show statement_timeout").Scan(&timeout); err != nil {
		t.Fatalf("the transaction after the savepoint's end: %v, want it usable", err)
	}
	if timeout != before {
		t.Errorf("statement_timeout = %q after the savepoint's end, want %q: the rollback to the savepoint undoes the batch's setting", timeout, before)
	}
	p.requireNothingPrepared(t, "the failed statement's")
}

// A batch whose later statement Postgres refuses to parse, after the pipeline prepared an earlier
// statement, answers that refusal and closes the earlier statement anyway: each statement of the
// batch names a table Bind shadows, so each is prepared before the batch runs any of them.
func TestAPipelineAtACutClosesWhatItPreparedWhenALaterPrepareFails(t *testing.T) {
	t.Parallel()
	const earlier, later = `select count(*) from issues`, `select no_such_column from issues`
	p := beginPipelineAtACut(t, earlier)

	batch := &pgx.Batch{}
	batch.Queue(earlier)
	batch.Queue(later)
	if err := asof.Pipeline(p.atCut, p.tx, batch); !store.ReadSQLState(err).Is(pgerrcode.UndefinedColumn) {
		t.Fatalf("Pipeline = %v, want the later statement's 42703", err)
	}

	if _, err := p.tx.Exec(p.atCut, "rollback to savepoint pipeline_failure"); err != nil {
		t.Fatalf("roll back to the savepoint: %v", err)
	}
	p.requireNothingPrepared(t, "the earlier statement's")
}

// pipelineAtACut is a transaction begun at a cut with the savepoint pipeline_failure open in it,
// and bound, the text Bind made at that cut of the statement whose prepared statement the test
// looks for once the batch has answered.
type pipelineAtACut struct {
	atCut context.Context
	tx    pgx.Tx
	bound string
}

// beginPipelineAtACut begins the transaction of pipelineAtACut on a store of the test's own. It
// fails unless Bind changes statement, since Pipeline prepares by name only a statement Bind
// changed, and an unchanged one would leave nothing for requireNothingPrepared to find.
func beginPipelineAtACut(t *testing.T, statement string) pipelineAtACut {
	t.Helper()
	database := storetest.Open(t)
	cut := asof.CutAt(time.Now())
	atCut := asof.WithCut(context.Background(), cut)
	tx, err := database.Pool.Begin(atCut)
	if err != nil {
		t.Fatalf("begin a transaction at the cut: %v", err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(atCut, "savepoint pipeline_failure"); err != nil {
		t.Fatalf("open the savepoint: %v", err)
	}
	bound, err := asof.Bind(statement, cut)
	if err != nil || bound == statement {
		t.Fatalf("asof.Bind(%q) = %q, %v, want the statement with its shadow in front", statement, bound, err)
	}
	return pipelineAtACut{atCut: atCut, tx: tx, bound: bound}
}

// requireNothingPrepared fails unless the transaction's connection holds no prepared statement of
// the bound text; whose names that statement in the failure.
func (p pipelineAtACut) requireNothingPrepared(t *testing.T, whose string) {
	t.Helper()
	var left int
	if err := p.tx.QueryRow(p.atCut, "select count(*) from pg_prepared_statements where statement = $1", p.bound).Scan(&left); err != nil {
		t.Fatalf("read the connection's prepared statements: %v", err)
	}
	if left != 0 {
		t.Errorf("the connection holds %d prepared statements of %s bound text, want 0: the pipeline closes each statement it prepared", left, whose)
	}
}
