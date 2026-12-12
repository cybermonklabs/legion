//go:build testhooks

package upkeep

import (
	"context"

	"github.com/jackc/pgx/v5/pgtype"
)

// TestWorker's setters of the worker's test seams (runnerSeams), which only the testhooks build
// holds.

func (w *TestWorker) AfterIssueMarks(fn func(context.Context) error) { w.seams.afterIssueMarks = fn }
func (w *TestWorker) BeforeBatchCommit(fn func(context.Context) error) {
	w.seams.beforeBatchCommit = fn
}
func (w *TestWorker) BeforeActivationFill(fn func(context.Context) error) {
	w.seams.beforeActivationFill = fn
}
func (w *TestWorker) BeforeReconcileWrite(fn func(context.Context) error) {
	w.seams.beforeReconcileWrite = fn
}

// ReconcileBatchSize sets the number of items each batch of the reconcile reads, batchSize
// where it is not set.
func (w *TestWorker) ReconcileBatchSize(n int) { w.seams.reconcileBatchSize = n }

// AfterPendingBatch runs fn after each batch of the reconcile's pass over the pending rows
// commits, outside its transaction, with the pass's cursor: the embeddings_pending key
// (next_attempt_at, kind, id) of the batch's last row. A nil fn clears it.
func (w *TestWorker) AfterPendingBatch(fn func(ctx context.Context, at pgtype.Timestamptz, kind, id string) error) {
	w.seams.afterPendingBatch = fn
}

// ReadActivityFrom has the activation's wait set read backends from relation, a relation with
// pg_stat_activity's pid, datname, usesysid and backend_type, in place of pg_stat_activity.
func (w *TestWorker) ReadActivityFrom(relation string) { w.seams.activity = relation }
