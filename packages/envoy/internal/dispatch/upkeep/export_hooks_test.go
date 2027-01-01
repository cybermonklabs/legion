//go:build testhooks

package upkeep

import (
	"context"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
)

func (w *TestWorker) AfterIssueMarks(fn func(context.Context) error) {
	w.afterIssueMarks = fn
}

func (w *TestWorker) BeforeBatchCommit(fn func(context.Context) error) {
	w.beforeBatchCommit = fn
}

func (w *TestWorker) BeforeActivationFill(fn func(context.Context, pgx.Tx) error) {
	w.beforeActivationFill = fn
}

func (w *TestWorker) BeforeReconcileWrite(fn func(context.Context) error) {
	w.beforeReconcileWrite = fn
}

func (w *TestWorker) AfterPendingBatch(fn func(ctx context.Context, at pgtype.Timestamptz, kind, id string) error) {
	w.afterPendingBatch = fn
}

func (w *TestWorker) BeforeHeldRetry(fn func()) {
	w.beforeHeldRetry = fn
}
