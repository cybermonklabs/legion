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

func (h runnerHooks) runBeforeWindowsDrop(ctx context.Context, drop func() error) error {
	if h.beforeWindowsDrop != nil {
		if err := h.beforeWindowsDrop(ctx); err != nil {
			return err
		}
	}
	return drop()
}

func (h runnerHooks) runBeforeHeldRetry() {
	if h.beforeHeldRetry != nil {
		h.beforeHeldRetry()
	}
}
