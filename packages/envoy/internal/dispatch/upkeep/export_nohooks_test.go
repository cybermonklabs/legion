//go:build !testhooks

package upkeep

import (
	"context"

	"github.com/jackc/pgx/v5"
)

const needsHooks = "this test sets a hook of the search upkeep: run it with -tags testhooks"

func (*Config) OnEnqueue(func(ctx context.Context, tx pgx.Tx, key string, action QueueAction) error) {
}

func (*TestWorker) AfterIssueMarks(func(context.Context) error) {
	panic(needsHooks)
}

func (*TestWorker) BeforeBatchCommit(func(context.Context) error) {
	panic(needsHooks)
}

func (*TestWorker) BeforeActivationFill(func(context.Context, pgx.Tx) error) {
	panic(needsHooks)
}

func (*TestWorker) BeforeHeldRetry(func()) {
	panic(needsHooks)
}

func (*TestWorker) BeforeWindowsDrop(func(context.Context) error) {
	panic(needsHooks)
}
