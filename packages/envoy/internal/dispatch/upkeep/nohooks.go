//go:build !testhooks

package upkeep

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type configHooks struct{}

func (configHooks) runEnqueued(context.Context, pgx.Tx, string, QueueAction) error { return nil }

type runnerHooks struct{}

func (runnerHooks) runAfterIssueMarks(context.Context) error { return nil }

func (runnerHooks) runBeforeBatchCommit(context.Context) error { return nil }

func (runnerHooks) runBeforeActivationFill(context.Context, pgx.Tx) error { return nil }

func (runnerHooks) runBeforeWindowsDrop(context.Context) error { return nil }

func (runnerHooks) runBeforeHeldRetry() {}
