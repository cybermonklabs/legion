//go:build testhooks

package upkeep

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

type runnerHooks struct {
	afterIssueMarks      func(context.Context) error
	beforeBatchCommit    func(context.Context) error
	beforeActivationFill func(context.Context, pgx.Tx) error
	beforeReconcileWrite func(context.Context) error
	afterPendingBatch    func(ctx context.Context, at pgtype.Timestamptz, kind, id string) error
	beforeHeldRetry      func()
}

func (h runnerHooks) runAfterIssueMarks(ctx context.Context) error {
	if h.afterIssueMarks == nil {
		return nil
	}
	return h.afterIssueMarks(ctx)
}

func (h runnerHooks) runBeforeBatchCommit(ctx context.Context) error {
	if h.beforeBatchCommit == nil {
		return nil
	}
	return h.beforeBatchCommit(ctx)
}

func (h runnerHooks) runBeforeActivationFill(ctx context.Context, tx pgx.Tx) error {
	if h.beforeActivationFill == nil {
		return nil
	}
	return h.beforeActivationFill(ctx, tx)
}

func (h runnerHooks) runBeforeReconcileWrite(ctx context.Context) error {
	if h.beforeReconcileWrite == nil {
		return nil
	}
	return h.beforeReconcileWrite(ctx)
}

func (h runnerHooks) runAfterPendingBatch(ctx context.Context, at pgtype.Timestamptz, kind, id string) error {
	if h.afterPendingBatch == nil {
		return nil
	}
	return h.afterPendingBatch(ctx, at, kind, id)
}

func (h runnerHooks) runBeforeHeldRetry() {
	if h.beforeHeldRetry != nil {
		h.beforeHeldRetry()
	}
}
