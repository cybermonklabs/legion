//go:build testhooks

package upkeep

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type configHooks struct {
	enqueued func(ctx context.Context, tx pgx.Tx, key string, action QueueAction) error
}

func (h configHooks) runEnqueued(ctx context.Context, tx pgx.Tx, key string, action QueueAction) error {
	if h.enqueued == nil {
		return nil
	}
	return h.enqueued(ctx, tx, key, action)
}

type runnerHooks struct {
	afterIssueMarks      func(context.Context) error
	beforeBatchCommit    func(context.Context) error
	beforeActivationFill func(context.Context, pgx.Tx) error
	beforeWindowsDrop    func(context.Context) error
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

func (h runnerHooks) runBeforeWindowsDrop(ctx context.Context) error {
	if h.beforeWindowsDrop == nil {
		return nil
	}
	return h.beforeWindowsDrop(ctx)
}

func (h runnerHooks) runBeforeHeldRetry() {
	if h.beforeHeldRetry != nil {
		h.beforeHeldRetry()
	}
}
