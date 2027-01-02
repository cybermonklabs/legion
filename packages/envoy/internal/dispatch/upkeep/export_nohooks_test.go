//go:build !testhooks

package upkeep

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

const needsHooks = "this test sets a hook of the search upkeep: run it with -tags testhooks"

func (*TestWorker) AfterIssueMarks(func(context.Context) error) {
	panic(needsHooks)
}

func (*TestWorker) BeforeBatchCommit(func(context.Context) error) {
	panic(needsHooks)
}

func (*TestWorker) BeforeActivationFill(func(context.Context, pgx.Tx) error) {
	panic(needsHooks)
}

func (*TestWorker) BeforeReconcileWrite(func(context.Context) error) {
	panic(needsHooks)
}

func (*TestWorker) AfterPendingBatch(func(ctx context.Context, at pgtype.Timestamptz, kind, id string) error) {
	panic(needsHooks)
}

func (*TestWorker) BeforeHeldRetry(func()) {
	panic(needsHooks)
}
