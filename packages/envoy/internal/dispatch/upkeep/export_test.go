package upkeep

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
)

var (
	AgeFillBatch     = ageFillBatch
	ReconcilePending = reconcilePending
)

type TestWorker struct{ runner }

func NewTestWorker(leases Leases, holder uuid.UUID) *TestWorker {
	return &TestWorker{runner{Config: Config{Leases: leases, Logger: slog.Default()}, holder: holder}}
}

func ReleaseBound(c Config) time.Duration { return c.releaseBound() }

const RollbackTimeout = rollbackTimeout

const BatchSize = batchSize

const HasText = hasText

func (w *TestWorker) Batch(ctx context.Context) (bool, error) { return w.batch(ctx) }
func (w *TestWorker) Activate(ctx context.Context) error      { return w.activate(ctx) }
func (w *TestWorker) GateOff(ctx context.Context) error       { return w.gateOff(ctx) }
func (w *TestWorker) FillCounts(ctx context.Context) error    { return w.fillCounts(ctx) }

func (w *TestWorker) UnderHoldWithNoTick(ctx context.Context, hold *duty.Hold, wake <-chan struct{}) error {
	w.Wake = wake
	return w.underHold(ctx, hold, nil)
}

func (w *TestWorker) ReconcileBatchSize(n int) { w.reconcileBatchSize = n }

func (w *TestWorker) MarkBatchSize(n int) { w.markBatchSize = n }

func (w *TestWorker) ReadActivityFrom(relation string) { w.activity = relation }

func (w *TestWorker) ApplyIssue(ctx context.Context, tx pgx.Tx, key string) error {
	_, err := w.applyIssues(ctx, tx, []string{key})
	return err
}
