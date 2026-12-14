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

// RollbackTimeout is the bound of each deferred rollback of a search upkeep transaction.
const RollbackTimeout = rollbackTimeout

// LockState takes the state row in tx, as each worker transaction that reads or changes the gate
// does (lockState).
func LockState(ctx context.Context, tx pgx.Tx) error { return lockState(ctx, tx) }

// LockInputs takes the counts' input relations in tx, as a worker batch does (lockInputs).
func LockInputs(ctx context.Context, tx pgx.Tx) error { return lockInputs(ctx, tx) }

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

// ReconcileBatchSize sets the number of items each batch of the reconcile reads, batchSize
// where it is not set.
func (w *TestWorker) ReconcileBatchSize(n int) { w.reconcileBatchSize = n }

// AfterPendingBatch runs fn after each batch of the reconcile's pass over the pending rows
// commits, outside its transaction, with the pass's cursor: the embeddings_pending key
// (next_attempt_at, kind, id) of the batch's last row. A nil fn clears it.
func (w *TestWorker) AfterPendingBatch(fn func(ctx context.Context, at pgtype.Timestamptz, kind, id string) error) {
	w.afterPendingBatch = fn
}

// ReadActivityFrom has the activation's wait set read backends from relation, a relation with
// pg_stat_activity's pid, datname, usesysid and backend_type, in place of pg_stat_activity.
func (w *TestWorker) ReadActivityFrom(relation string) { w.activity = relation }

// ApplyIssue is the worker's application of a batch, for one issue.
func (w *TestWorker) ApplyIssue(ctx context.Context, tx pgx.Tx, key string) error {
	_, err := w.applyIssues(ctx, tx, []string{key})
	return err
}
