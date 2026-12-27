package upkeep

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"
)

var (
	AgeFillBatch     = ageFillBatch
	ReconcilePending = reconcilePending
)

type TestWorker struct{ runner }

func NewTestWorker(leases *pgxpool.Pool, holder uuid.UUID) *TestWorker {
	return &TestWorker{runner{Config: Config{Leases: leases, Logger: slog.Default()}, holder: holder}}
}

func ReleaseBound(c Config) time.Duration { return c.releaseBound() }

const RollbackTimeout = rollbackTimeout

const BatchSize = batchSize

const HasText = hasText

func (w *TestWorker) Batch(ctx context.Context) (bool, error)          { return w.batch(ctx) }
func (w *TestWorker) Activate(ctx context.Context) error               { return w.activate(ctx) }
func (w *TestWorker) GateOff(ctx context.Context) error                { return w.gateOff(ctx) }
func (w *TestWorker) FillCounts(ctx context.Context) error             { return w.fillCounts(ctx) }
func (w *TestWorker) AfterIssueMarks(fn func(context.Context) error)   { w.afterIssueMarks = fn }
func (w *TestWorker) BeforeBatchCommit(fn func(context.Context) error) { w.beforeBatchCommit = fn }
func (w *TestWorker) BeforeActivationFill(fn func(context.Context) error) {
	w.beforeActivationFill = func(ctx context.Context, _ pgx.Tx) error { return fn(ctx) }
}
func (w *TestWorker) InActivationFill(fn func(context.Context, pgx.Tx) error) {
	w.beforeActivationFill = fn
}
func (w *TestWorker) BeforeReconcileWrite(fn func(context.Context) error) {
	w.beforeReconcileWrite = fn
}

func (w *TestWorker) ReconcileBatchSize(n int) { w.reconcileBatchSize = n }

func (w *TestWorker) MarkBatchSize(n int) { w.markBatchSize = n }

func (w *TestWorker) MetHeldOwner(fn func()) { w.metHeldOwner = fn }

func (w *TestWorker) AfterPendingBatch(fn func(ctx context.Context, at pgtype.Timestamptz, kind, id string) error) {
	w.afterPendingBatch = fn
}

func (w *TestWorker) ReadActivityFrom(relation string) { w.activity = relation }

func (w *TestWorker) ApplyIssue(ctx context.Context, tx pgx.Tx, key string) error {
	_, err := w.applyIssues(ctx, tx, []string{key})
	return err
}
