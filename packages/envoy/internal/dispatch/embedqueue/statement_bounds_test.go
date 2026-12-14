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

// The queue's scan (scanPending) and its store of vectors (storeQueued, which commitEmbeddings
// calls) each run their one statement under a bound of their own, scanStatementTimeout and
// commitStatementTimeout, rather than the role's default. The scan only reads, so its bound is
// read in the scan's own pipeline (queueScan), by a read queued just after it: the pipeline runs
// in one implicit transaction, and the scan leaves the setting as it found it. A statement-level
// trigger on embeddings, which the store writes, records the statement_timeout in force inside the
// store's statement: its insert … on conflict do update fires the insert's and the update's
// statement-level triggers, both inside the one statement. The pool's own is the role's default
// after: the scan's bound ends with its pipeline's transaction, and the store's transaction gives
// the statements after its statement the bound in force before it.
func TestTheQueuesScanAndCommitRunUnderTheirOwnBounds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	seedIssue(t, database, "BOUND", "BOUND-1", "A bounded title")
	deps, _ := takeTestQueue(t, legacyQueueDeps(t, Deps{Store: database, Embedder: &fakeEmbedder{}}))
	seen := storetest.RecordStatementTimeouts(t, database, "embeddings", "insert or update or delete")

	batch := &pgx.Batch{}
	scanned := queueScan(batch, deps, nil)
	var inScan time.Duration
	batch.Queue(`select setting::bigint from pg_settings where name = 'statement_timeout'`).QueryRow(func(row pgx.Row) error {
		var milliseconds int64
		err := row.Scan(&milliseconds)
		inScan = time.Duration(milliseconds) * time.Millisecond
		return err
	})
	if err := database.Pool.SendBatch(ctx, batch).Close(); err != nil {
		t.Fatalf("send the scan's pipeline: %v", err)
	}
	if len(*scanned) != 1 || inScan != scanStatementTimeout {
		t.Fatalf("the scan's pipeline read %d rows under statement_timeout %s, want the one pending row under its own bound, %s",
			len(*scanned), inScan, scanStatementTimeout)
	}
	rows, err := scanPending(ctx, deps, nil)
	if err != nil || len(rows) != 1 {
		t.Fatalf("scanPending = %v, %v, want the one pending row", rows, err)
	}
	if got := seen(database.Pool); len(got) != 0 {
		t.Fatalf("the scan wrote embeddings under statement_timeout %v, want no write", got)
	}
	succeeded, permanent, err := commitEmbeddings(ctx, deps, rows, [][]float32{oneVector()})
	if err != nil || succeeded != 1 || len(permanent) != 0 {
		t.Fatalf("commitEmbeddings = %d succeeded, %d permanent, %v, want the one row committed", succeeded, len(permanent), err)
	}
	if got := seen(database.Pool); len(got) == 0 || slices.ContainsFunc(got, func(bound time.Duration) bool { return bound != commitStatementTimeout }) {
		t.Fatalf("the commit's statement ran under statement_timeout %v, want its own bound, %s", got, commitStatementTimeout)
	}
	if after := storetest.StatementTimeoutIn(t, database.Pool, "on the pool after the scan and the commit"); after != store.RoleStatementTimeout {
		t.Fatalf("statement_timeout = %s on the pool after the scan and the commit, want the role's default %s: each bound must end with its statement's transaction",
			after, store.RoleStatementTimeout)
	}
}
