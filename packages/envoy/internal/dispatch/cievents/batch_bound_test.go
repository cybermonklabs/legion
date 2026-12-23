package cievents

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A replay batch ends at its own bound: while another transaction holds the handler's table ACCESS
// EXCLUSIVE, the parked row's apply waits for it and PostgreSQL ends the statement at
// BatchStatementBound with SQLSTATE 57014, within the 5 s rule, and the batch rolls back with the
// row still parked. Mutant: the batch's plain BEGIN (the apply waits until the caller's context
// ends; fails).
func TestAReplayBatchEndsAtItsBound(t *testing.T) {
	t.Parallel()
	pool := storetest.Open(t).Pool
	fakeRowsTable(t, pool)
	applyCommitted(t, pool, NewRegistry(), deliveryRaw(t, fakeKind, applyEpoch, 7, "delivery-7", `{"object":"run-1"}`))
	ctx := context.Background()
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the holder: %v", err)
	}
	defer func() { _ = holder.Rollback(ctx) }()
	if _, err := holder.Exec(ctx, `lock table ci_fake_rows in access exclusive mode`); err != nil {
		t.Fatalf("hold ci_fake_rows: %v", err)
	}
	reading := Handler{Kind: fakeKind, Effect: "ci_fake_bounded", Version: 1, Apply: func(ctx context.Context, tx pgx.Tx, _ Message) (Applied, error) {
		_, err := tx.Exec(ctx, `select count(*) from ci_fake_rows`)
		return Applied{}, err
	}}
	replayer := NewReplayer(NewRegistry(reading), func(context.Context, contracts.Envelope) error { return nil })
	caller, cancel := context.WithTimeout(ctx, 6*time.Second)
	defer cancel()
	started := time.Now()
	_, err = replayer.Batch(caller, pool, "dispatch-ci", time.Now())
	elapsed := time.Since(started)
	var pgErr *pgconn.PgError
	if !errors.As(err, &pgErr) || pgErr.Code != "57014" || elapsed >= 5*time.Second {
		t.Fatalf("the replay beside the held table answered after %s with %v; want PostgreSQL to end it at its bound with 57014 within 5 s", elapsed, err)
	}
	if _, ok := readParked(t, pool, applyEpoch, 7); !ok {
		t.Errorf("the row is not parked after the bounded replay rolled back")
	}
}
