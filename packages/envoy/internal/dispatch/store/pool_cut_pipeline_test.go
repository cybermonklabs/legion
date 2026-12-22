package store

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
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
	database := openTestStore(t)
	cut := asof.CutAt(time.Now())
	atCut := asof.WithCut(context.Background(), cut)
	tx, err := database.Pool.Begin(atCut)
	if err != nil {
		t.Fatalf("begin a transaction at the cut: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	var before string
	if err := tx.QueryRow(atCut, "show statement_timeout").Scan(&before); err != nil {
		t.Fatalf("read statement_timeout before the savepoint: %v", err)
	}
	if _, err := tx.Exec(atCut, "savepoint pipeline_failure"); err != nil {
		t.Fatalf("open the savepoint: %v", err)
	}
	const failing = `select case when pg_cancel_backend(pg_backend_pid()) then pg_sleep(5) end, (select count(*) from issues)`
	bound, err := asof.Bind(failing, cut)
	if err != nil || bound == failing {
		t.Fatalf("asof.Bind(%q) = %q, %v, want the statement with its shadow in front", failing, bound, err)
	}

	var set string
	ran, after := false, false
	batch := &pgx.Batch{}
	batch.Queue(`select set_config('statement_timeout', '4321', true)`).QueryRow(func(row pgx.Row) error { return row.Scan(&set) })
	batch.Queue(failing).Exec(func(pgconn.CommandTag) error { ran = true; return nil })
	batch.Queue(`select 1`).Exec(func(pgconn.CommandTag) error { after = true; return nil })
	err = Pipeline(atCut, tx, batch)
	if failure := ReadSQLState(err); !failure.Is(pgerrcode.QueryCanceled) {
		t.Fatalf("Pipeline = %v, want the failing statement's 57014", err)
	}
	if set != "4321ms" || ran || after {
		t.Fatalf("the setting before the failing statement answered %q, the failing statement answered %t and the one after it %t; "+
			"want the setting run (4321ms, as Postgres shows it) and neither of the other two", set, ran, after)
	}

	if _, err := tx.Exec(atCut, "rollback to savepoint pipeline_failure"); err != nil {
		t.Fatalf("roll back to the savepoint: %v", err)
	}
	if _, err := tx.Exec(atCut, "release savepoint pipeline_failure"); err != nil {
		t.Fatalf("release the savepoint: %v", err)
	}
	var timeout string
	if err := tx.QueryRow(atCut, "show statement_timeout").Scan(&timeout); err != nil {
		t.Fatalf("the transaction after the savepoint's end: %v, want it usable", err)
	}
	if timeout != before {
		t.Errorf("statement_timeout = %q after the savepoint's end, want %q: the rollback to the savepoint undoes the batch's setting", timeout, before)
	}
	var left int
	if err := tx.QueryRow(atCut, "select count(*) from pg_prepared_statements where statement = $1", bound).Scan(&left); err != nil {
		t.Fatalf("read the connection's prepared statements: %v", err)
	}
	if left != 0 {
		t.Errorf("the connection holds %d prepared statements of the failed statement's bound text, want 0: the pipeline closes each statement it prepared", left)
	}
}

// A batch whose later statement Postgres refuses to parse, after the pipeline prepared an earlier
// statement, answers that refusal and closes the earlier statement anyway: each statement of the
// batch names a table Bind shadows, so each is prepared before the batch runs any of them.
func TestAPipelineAtACutClosesWhatItPreparedWhenALaterPrepareFails(t *testing.T) {
	t.Parallel()
	database := openTestStore(t)
	cut := asof.CutAt(time.Now())
	atCut := asof.WithCut(context.Background(), cut)
	tx, err := database.Pool.Begin(atCut)
	if err != nil {
		t.Fatalf("begin a transaction at the cut: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	if _, err := tx.Exec(atCut, "savepoint pipeline_failure"); err != nil {
		t.Fatalf("open the savepoint: %v", err)
	}
	const earlier, later = `select count(*) from issues`, `select no_such_column from issues`
	bound, err := asof.Bind(earlier, cut)
	if err != nil || bound == earlier {
		t.Fatalf("asof.Bind(%q) = %q, %v, want the statement with its shadow in front", earlier, bound, err)
	}

	batch := &pgx.Batch{}
	batch.Queue(earlier)
	batch.Queue(later)
	if err := Pipeline(atCut, tx, batch); !ReadSQLState(err).Is(pgerrcode.UndefinedColumn) {
		t.Fatalf("Pipeline = %v, want the later statement's 42703", err)
	}

	if _, err := tx.Exec(atCut, "rollback to savepoint pipeline_failure"); err != nil {
		t.Fatalf("roll back to the savepoint: %v", err)
	}
	var left int
	if err := tx.QueryRow(atCut, "select count(*) from pg_prepared_statements where statement = $1", bound).Scan(&left); err != nil {
		t.Fatalf("read the connection's prepared statements: %v", err)
	}
	if left != 0 {
		t.Errorf("the connection holds %d prepared statements of the earlier statement's bound text, want 0: the pipeline closes each statement it prepared", left)
	}
}
