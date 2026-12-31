//go:build !testhooks

package upkeep

import (
	"context"

	"github.com/jackc/pgx/v5"
)

type runnerHooks struct{}

func (runnerHooks) runAfterIssueMarks(context.Context) error { return nil }

func (runnerHooks) runBeforeBatchCommit(context.Context) error { return nil }

func (runnerHooks) runBeforeActivationFill(context.Context, pgx.Tx) error { return nil }

func (runnerHooks) runBeforeWindowsDrop(context.Context) error { return nil }
