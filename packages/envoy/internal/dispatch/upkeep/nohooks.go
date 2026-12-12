//go:build !testhooks

package upkeep

import (
	"context"

	"github.com/jackc/pgx/v5/pgtype"
)

// runnerSeams is empty: the production build's worker runs no test seam. The testhooks build's
// twin holds the seams TestWorker's setters set.
type runnerSeams struct{}

// issueMarksHook answers nil: the production build runs nothing once a batch has read an issue's
// marks.
func (runnerSeams) issueMarksHook() func(context.Context) error { return nil }

// batchCommitHook answers nil: the production build runs nothing before a batch commits.
func (runnerSeams) batchCommitHook(context.Context) error { return nil }

// activationFillHook answers nil: the production build runs nothing before the activation's fill.
func (runnerSeams) activationFillHook(context.Context) error { return nil }

// reconcileWriteHook answers nil: the production build runs nothing before a reconcile batch
// writes.
func (runnerSeams) reconcileWriteHook(context.Context) error { return nil }

// pendingBatchHook answers nil: the production build runs nothing after a batch of the
// reconcile's first pass commits.
func (runnerSeams) pendingBatchHook(context.Context, pgtype.Timestamptz, string, string) error {
	return nil
}

// reconcileBatch answers 0: the production build's reconcile reads batchSize items a batch.
func (runnerSeams) reconcileBatch() int { return 0 }

// activityRelation answers "": the production build's activation reads pg_stat_activity.
func (runnerSeams) activityRelation() string { return "" }
