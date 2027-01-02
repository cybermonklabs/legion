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

func (h runnerHooks) runAfterIssueMarks(ctx context.Context, keys []string, err error) error {
	if err != nil || len(keys) == 0 || h.afterIssueMarks == nil {
		return err
	}
	return h.afterIssueMarks(ctx)
}

func (h runnerHooks) runBeforeBatchCommit(ctx context.Context) error {
	if h.beforeBatchCommit == nil {
		return nil
	}
	return h.beforeBatchCommit(ctx)
}

func (h runnerHooks) runBeforeActivationFill(ctx context.Context, tx pgx.Tx, err error) error {
	if err != nil || h.beforeActivationFill == nil {
		return err
	}
	return h.beforeActivationFill(ctx, tx)
}

func (h runnerHooks) runBeforeReconcileWrite(ctx context.Context, err error) error {
	if err != nil || h.beforeReconcileWrite == nil {
		return err
	}
	return h.beforeReconcileWrite(ctx)
}

func (h runnerHooks) runAfterPendingBatch(ctx context.Context, last pendingKey, page []item, err error) error {
	if err != nil || len(page) == 0 || h.afterPendingBatch == nil {
		return err
	}
	return h.afterPendingBatch(ctx, last.at, last.kind, last.id)
}

func (h runnerHooks) runBeforeHeldRetry() {
	if h.beforeHeldRetry != nil {
		h.beforeHeldRetry()
	}
}
