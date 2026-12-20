package duty_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

type pausedTakePool struct {
	duty.Holds
	pool      *store.Pool
	failOther bool
}

func (p *pausedTakePool) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &pausedTakeTx{Tx: tx, pool: p.pool, failOther: p.failOther}, nil
}
func (p *pausedTakePool) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	tx, err := p.pool.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &pausedTakeTx{Tx: tx, pool: p.pool, failOther: p.failOther}, nil
}

type pausedTakeTx struct {
	pgx.Tx
	pool      *store.Pool
	failOther bool
}

func (tx *pausedTakeTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tag, err := tx.Tx.Exec(ctx, sql, args...)
	if err == nil && strings.HasPrefix(sql, "insert into duty_holds") {
		if tx.failOther {
			_, otherErr := tx.Tx.Exec(ctx, `select 1 / 0`)
			return tag, otherErr
		}
		// CONTROL: leave the transaction idle past its 500 ms server bound, as a paused process can.
		if _, pauseErr := tx.pool.Exec(ctx, `select pg_sleep(0.8)`); pauseErr != nil {
			return tag, pauseErr
		}
	}
	return tag, err
}

// PostgreSQL can end a take's idle transaction after the process pauses. That expected abort is a
// retryable warning: the error still names PostgreSQL's answer, a later try may take the hold, and
// the aborted insert left no live row. The wrapper holds the client past the idle bound.
func TestATakeWhoseIdleTransactionWasEndedCanBeTriedAgain(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	pool := &pausedTakePool{Holds: database.Pool, pool: database.Pool}
	hold, err := duty.TryHold(context.Background(), pool, holdName, uuid.New(), duty.HoldOptions{TTL: time.Hour, Renew: time.Second, Margin: time.Second})
	var pgErr *pgconn.PgError
	if hold != nil || !errors.Is(err, duty.ErrTakeIdleTimeout) || !errors.As(err, &pgErr) || pgErr.Code != "25P03" || duty.TakeErrorLevel(err) != slog.LevelWarn {
		t.Fatalf("take after its idle transaction ended = %v, %v; want SQLSTATE 25P03 and a retryable warning", hold, err)
	}
	left, _, err := duty.Expiry(context.Background(), database.Pool, holdName)
	if err != nil || left > 0 {
		t.Fatalf("the aborted take left %s on its hold: %v", left, err)
	}
	retried, err := duty.TryHold(context.Background(), database.Pool, holdName, uuid.New(), duty.HoldOptions{TTL: time.Hour, Renew: time.Second, Margin: time.Second})
	if err != nil || retried == nil {
		t.Fatalf("the next take = %v, %v; want the free hold", retried, err)
	}
	t.Cleanup(func() { _ = retried.Release(context.Background()) })
}

// An unrelated PostgreSQL failure stays an error, not a warning. The wrapper makes a statement in
// the take fail with division-by-zero.
func TestATakeStillReportsAnUnrelatedPostgresError(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	pool := &pausedTakePool{Holds: database.Pool, pool: database.Pool, failOther: true}
	hold, err := duty.TryHold(context.Background(), pool, holdName, uuid.New(), duty.HoldOptions{TTL: time.Hour, Renew: time.Second, Margin: time.Second})
	var pgErr *pgconn.PgError
	if hold != nil || !errors.As(err, &pgErr) || pgErr.Code != "22012" || duty.TakeErrorLevel(err) != slog.LevelError {
		t.Fatalf("take with a division-by-zero error = %v, %v; want an error with SQLSTATE 22012", hold, err)
	}
}
