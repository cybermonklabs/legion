//go:build !testhooks

package upkeep

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type configHooks struct{}

func (configHooks) runEnqueued(context.Context, pgx.Tx, string, QueueAction) error { return nil }

type runnerHooks struct{}

func (runnerHooks) runAfterIssueMarks(_ context.Context, _ []string, err error) error { return err }

func (runnerHooks) runBeforeBatchCommit(context.Context) error { return nil }

func (runnerHooks) runBeforeActivationFill(_ context.Context, _ pgx.Tx, err error) error { return err }

func (runnerHooks) runBeforeWindowsDrop(_ context.Context, drop func() error) error { return drop() }

func (runnerHooks) runBeforeHeldRetry() {}
