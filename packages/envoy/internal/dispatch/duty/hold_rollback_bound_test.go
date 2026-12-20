package duty_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type stalledRollbackPool struct {
	duty.Holds
	pool    *store.Pool
	reached chan context.Context
	release chan struct{}
}

func (p *stalledRollbackPool) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &stalledRollbackTx{Tx: tx, pool: p}, nil
}
func (p *stalledRollbackPool) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	tx, err := p.pool.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &stalledRollbackTx{Tx: tx, pool: p}, nil
}

type stalledRollbackTx struct {
	pgx.Tx
	pool *stalledRollbackPool
}

func (tx *stalledRollbackTx) Rollback(ctx context.Context) error {
	tx.pool.reached <- ctx
	select {
	case <-ctx.Done():
	case <-tx.pool.release:
	}
	return tx.Tx.Rollback(context.Background())
}

// A rollback whose database never answers must not hold a refused take forever. The wrapper
// stalls rollback until its context ends; the fake hold clock drives the renewal interval.
func TestARefusedTakeBoundsItsRollback(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	_, err := database.Pool.Exec(ctx, `insert into duty_holds (name, holder, token, expires_at)
		values ($1, $2, '', now() + interval '1 hour')`, holdName, uuid.New())
	if err != nil {
		t.Fatal(err)
	}
	fake := clocktest.New(time.Now())
	pool := &stalledRollbackPool{Holds: database.Pool, pool: database.Pool, reached: make(chan context.Context, 1), release: make(chan struct{})}
	type answer struct {
		hold *duty.Hold
		err  error
	}
	done := make(chan answer, 1)
	finished := make(chan struct{})
	t.Cleanup(func() {
		close(pool.release)
		testwait.Receive(t, "the rollback test's take to finish", finished)
	})
	go func() {
		defer close(finished)
		hold, err := duty.TryHold(ctx, pool, holdName, uuid.New(), duty.HoldOptions{TTL: time.Hour, Renew: time.Second, Margin: time.Second, Clock: fake})
		done <- answer{hold, err}
	}()
	rollback := testwait.Receive(t, "the refused take to start rollback", pool.reached)
	if rollback.Done() == nil {
		t.Fatal("rollback has no deadline or cancellation")
	}
	fake.Advance(time.Second)
	result := testwait.Receive(t, "the refused take to end after its rollback bound", done)
	if result.err != nil || result.hold != nil {
		t.Fatalf("refused take = %v, %v; want nil, nil", result.hold, result.err)
	}
	if rollback.Err() != context.DeadlineExceeded {
		t.Fatalf("rollback ended with %v, want its deadline", rollback.Err())
	}
}
