package upkeep

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The activation's batch reads that the plan tests explain.
var (
	AgeFillBatch     = ageFillBatch
	ReconcilePending = reconcilePending
)

// TestWorker drives the production transactions separately, with barriers only at
// the points where a test must let another connection commit.
type TestWorker struct{ runner }

func NewTestWorker(leases *pgxpool.Pool, holder uuid.UUID) *TestWorker {
	return &TestWorker{runner{Config: Config{Leases: leases, Logger: slog.Default()}, holder: holder}}
}

// ReleaseBound is how long Run's release of its hold may take under c (Config.releaseBound).
func ReleaseBound(c Config) time.Duration { return c.releaseBound() }

func (w *TestWorker) Batch(ctx context.Context) (bool, error) { return w.batch(ctx) }
func (w *TestWorker) Activate(ctx context.Context) error      { return w.activate(ctx) }
func (w *TestWorker) GateOff(ctx context.Context) error       { return w.gateOff(ctx) }

// ApplyIssue is the worker's application of a batch, for one issue.
func (w *TestWorker) ApplyIssue(ctx context.Context, tx pgx.Tx, key string) error {
	_, err := w.applyIssues(ctx, tx, []string{key})
	return err
}
