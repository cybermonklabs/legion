//go:build !testhooks

package upkeep

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type runnerHooks struct{}

func (runnerHooks) runAfterIssueMarks(_ context.Context, _ []string, err error) error { return err }

func (runnerHooks) runBeforeBatchCommit(context.Context) error { return nil }

func (runnerHooks) runBeforeActivationFill(_ context.Context, _ pgx.Tx, err error) error { return err }

func (runnerHooks) runBeforeReconcileWrite(_ context.Context, err error) error { return err }

func (runnerHooks) runAfterPendingBatch(_ context.Context, _ pendingKey, _ []item, err error) error {
	return err
}

func (runnerHooks) runBeforeHeldRetry() {}
