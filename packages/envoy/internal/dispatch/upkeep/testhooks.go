//go:build testhooks

package upkeep

import (
	"context"

	"github.com/jackc/pgx/v5/pgtype"
)

// runnerSeams holds the worker's test seams, which only TestWorker's setters set
// (export_hooks_test.go). The production build's twin is struct{}, and its methods answer nil, 0
// and "".
type runnerSeams struct {
	afterIssueMarks      func(context.Context) error
	beforeBatchCommit    func(context.Context) error
	beforeActivationFill func(context.Context) error
	beforeReconcileWrite func(context.Context) error
	// afterPendingBatch runs after each batch of the reconcile's first pass commits, with the
	// pass's cursor, and reconcileBatchSize replaces batchSize in the reconcile (reconcileLimit).
	afterPendingBatch  func(ctx context.Context, at pgtype.Timestamptz, kind, id string) error
	reconcileBatchSize int
	// activity is the relation the activation's wait set reads backends from in place of
	// pg_catalog.pg_stat_activity, with its pid, datname, usesysid and backend_type: a test that
	// stands in a backend of another type sets it.
	activity string
}

// issueMarksHook is what the batch's read of an issue's marks runs once it has read them
// (IssueTextReadOptions.afterMarks): nil unless a test set one.
func (s runnerSeams) issueMarksHook() func(context.Context) error { return s.afterIssueMarks }

// batchCommitHook runs the hook a test set before a batch commits, and answers nil where none is.
func (s runnerSeams) batchCommitHook(ctx context.Context) error {
	if s.beforeBatchCommit == nil {
		return nil
	}
	return s.beforeBatchCommit(ctx)
}

// activationFillHook runs the hook a test set before the activation's fill, and answers nil where
// none is.
func (s runnerSeams) activationFillHook(ctx context.Context) error {
	if s.beforeActivationFill == nil {
		return nil
	}
	return s.beforeActivationFill(ctx)
}

// reconcileWriteHook runs the hook a test set before a reconcile batch writes, and answers nil
// where none is.
func (s runnerSeams) reconcileWriteHook(ctx context.Context) error {
	if s.beforeReconcileWrite == nil {
		return nil
	}
	return s.beforeReconcileWrite(ctx)
}

// pendingBatchHook runs the hook a test set after a batch of the reconcile's first pass commits,
// with the pass's cursor, and answers nil where none is.
func (s runnerSeams) pendingBatchHook(ctx context.Context, at pgtype.Timestamptz, kind, id string) error {
	if s.afterPendingBatch == nil {
		return nil
	}
	return s.afterPendingBatch(ctx, at, kind, id)
}

// reconcileBatch is the reconcile's batch size a test set, 0 for batchSize.
func (s runnerSeams) reconcileBatch() int { return s.reconcileBatchSize }

// activityRelation is the relation a test set in place of pg_stat_activity, "" for it.
func (s runnerSeams) activityRelation() string { return s.activity }
