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
// role's default, a bound set when foreignRows read every covered row of a store that held no such
// row; foreignRows now reads two indexes (#7062). A read of the settings queued after the read, in
// the same implicit transaction, reads them where the read ran. The pool's own are the role's
// default and read-write before and after: the settings end with the pipeline's transaction.
func TestTheForeignRowsReadRunsUnderItsOwnBound(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	if before := storetest.StatementTimeoutIn(t, database.Pool, "on the pool before the read"); before != store.RoleStatementTimeout {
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

	if after := storetest.StatementTimeoutIn(t, database.Pool, "on the pool after the read"); after != store.RoleStatementTimeout {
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
	seen := storetest.RecordStatementTimeouts(t, database, "embeddings", "insert or update or delete")
	deps := Deps{Store: database, Embedder: &fakeEmbedder{}}

	rows, settled, err := scanPending(ctx, deps)
	if err != nil || len(rows) != 1 || settled != 0 {
		t.Fatalf("scanPending = %v, %d settled, %v, want the one pending row", rows, settled, err)
	}
	if got := seen(database.Pool); !slices.Equal(got, []time.Duration{scanStatementTimeout}) {
		t.Fatalf("the scan's statement ran under statement_timeout %v, want its own bound, [%s]", got, scanStatementTimeout)
	}
	succeeded, permanent, err := commitEmbeddings(ctx, deps, rows, [][]float32{oneVector()})
	if err != nil || succeeded != 1 || len(permanent) != 0 {
		t.Fatalf("commitEmbeddings = %d succeeded, %d permanent, %v, want the one row committed", succeeded, len(permanent), err)
	}
	if got := seen(database.Pool); !slices.Equal(got, []time.Duration{scanStatementTimeout, commitStatementTimeout}) {
		t.Fatalf("the scan's and the commit's statements ran under statement_timeout %v, want their own bounds, [%s %s]",
			got, scanStatementTimeout, commitStatementTimeout)
	}
	if after := storetest.StatementTimeoutIn(t, database.Pool, "on the pool after the scan and the commit"); after != store.RoleStatementTimeout {
		t.Fatalf("statement_timeout = %s on the pool after the scan and the commit, want the role's default %s: each bound must end with its statement's transaction",
			after, store.RoleStatementTimeout)
	}
}
