package delivery

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A mergeability answer behind a facts row another transaction holds past 5 s opens no
// transaction that stays open past 5 s, and records the answer once the row is given back.
func TestMergeabilityWaitsForAHeldFactsRowOutsideItsTransaction(t *testing.T) {
	t.Parallel()
	r, database := windowRowsReconcile(t, &windowTestCI{present: true})
	started := time.Now()
	storetest.RowWait(t, database, "%pull_request_window_facts%",
		func(ctx context.Context, tx pgx.Tx) error {
			_, err := tx.Exec(ctx, heldFactsRow)
			return err
		},
		func(ctx context.Context) error {
			return r.writeMergeableTarget(ctx, windowMergeableTarget{repo: "acme/widgets", number: 7, head: "head-7", base: "main"}, "MERGEABLE", started)
		})
	var head string
	if err := r.pool.QueryRow(t.Context(), `select coalesce(mergeable_head, '') from pull_request_window_facts where repo = 'acme/widgets' and number = 7`).Scan(&head); err != nil || head != "head-7" {
		t.Fatalf("mergeable head %q, error %v; want head-7", head, err)
	}
}
