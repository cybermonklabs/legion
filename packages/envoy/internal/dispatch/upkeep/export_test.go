package upkeep

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// TestWorker drives the production transactions separately, with barriers only at
// the points where a test must let another connection commit.
type TestWorker struct{ runner }

func NewTestWorker(leases *pgxpool.Pool, holder uuid.UUID) *TestWorker {
	return &TestWorker{runner{Config: Config{Leases: leases, Logger: slog.Default()}, holder: holder}}
}

// ReleaseBound is how long Run's release of its hold may take under c (Config.releaseBound).
func ReleaseBound(c Config) time.Duration { return c.releaseBound() }

func (w *TestWorker) Batch(ctx context.Context) (bool, error)          { return w.batch(ctx) }
func (w *TestWorker) Activate(ctx context.Context) error               { return w.activate(ctx) }
func (w *TestWorker) GateOff(ctx context.Context) error                { return w.gateOff(ctx) }
func (w *TestWorker) AfterIssueMarks(fn func(context.Context) error)   { w.afterIssueMarks = fn }
func (w *TestWorker) BeforeBatchCommit(fn func(context.Context) error) { w.beforeBatchCommit = fn }
func (w *TestWorker) BeforeActivationFill(fn func(context.Context) error) {
	w.beforeActivationFill = fn
}
func (w *TestWorker) BeforeReconcileWrite(fn func(context.Context) error) {
	w.beforeReconcileWrite = fn
}

// ApplyIssue is the worker's application of a batch, for one issue.
func (w *TestWorker) ApplyIssue(ctx context.Context, tx pgx.Tx, key string) error {
	_, err := w.applyIssues(ctx, tx, []string{key})
	return err
}
