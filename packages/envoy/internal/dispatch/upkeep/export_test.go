package upkeep

import (
	"context"
	"log/slog"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

var AgeFillBatch = ageFillBatch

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

func (w *TestWorker) MarkBatchSize(n int) { w.markBatchSize = n }

func (w *TestWorker) ReadActivityFrom(relation string) { w.activity = relation }

func (w *TestWorker) ReadIssueText(ctx context.Context, tx pgx.Tx, key string) (*IssueTextState, error) {
	states, err := w.readIssueTexts(ctx, tx, []string{key})
	return states[key], err
}

func (w *TestWorker) ApplyIssue(ctx context.Context, tx pgx.Tx, key string) error {
	_, err := w.applyIssues(ctx, tx, []string{key})
	return err
}

func (w *TestWorker) ServeAs(commit string, embeds bool) { w.Commit, w.Embeds = commit, embeds }

func (w *TestWorker) MessageBatchSize(n int) { w.messages.batchSize = n }

func (w *TestWorker) DeleteMessageRows(ctx context.Context) (bool, error) {
	err := w.deleteMessageRows(ctx)
	return w.messages.done, err
}

func RunWithMessagesAtOnce(ctx context.Context, cfg Config) { newRunner(cfg, 0).run(ctx) }
