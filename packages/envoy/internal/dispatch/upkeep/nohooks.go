//go:build !testhooks

package upkeep

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

type runnerHooks struct{}

func (runnerHooks) runAfterIssueMarks(context.Context) error { return nil }

func (runnerHooks) runBeforeBatchCommit(context.Context) error { return nil }

func (runnerHooks) runBeforeActivationFill(context.Context, pgx.Tx) error { return nil }

func (runnerHooks) runBeforeReconcileWrite(context.Context) error { return nil }

func (runnerHooks) runAfterPendingBatch(context.Context, pgtype.Timestamptz, string, string) error {
	return nil
}

func (runnerHooks) runBeforeHeldRetry() {}
