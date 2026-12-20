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
	if err != nil || !strings.HasPrefix(sql, "insert into duty_holds") {
		return tag, err
	}
	if tx.failOther {
		_, otherErr := tx.Tx.Exec(ctx, `select 1 / 0`)
		return tag, otherErr
	}
	// CONTROL: let PostgreSQL end this idle transaction, as a paused process's would be. Rather
	// than race a fixed sleep against the bound, read the take's own backend on another connection
	// until the server has ended it, so the test turns on the server acting, not on wall-clock
	// timing: it cannot flake on a loaded host.
	var pid int32
	if scanErr := tx.Tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); scanErr != nil {
		return tag, scanErr
	}
	for {
		var idle bool
		if waitErr := tx.pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity where pid = $1 and state = 'idle in transaction')`, pid).Scan(&idle); waitErr != nil {
			return tag, waitErr
		}
		if !idle {
			break
		}
	}
	return tag, err
}

// PostgreSQL can end a take's idle transaction after the process pauses. That expected abort is a
// retryable warning: the error still names PostgreSQL's answer, a later try may take the hold, and
// the aborted insert left no live row. The wrapper holds the client until the server ends the
// transaction. It targets the idle bound, so it sets a short one of its own (takeIdleShort) rather
// than production's, and runs alone (duty/BUILD.bazel ALONE) because it drives a server timer.
func TestATakeWhoseIdleTransactionWasEndedCanBeTriedAgain(t *testing.T) {
	// Not parallel: it sets a short idle bound (takeIdleShort) and waits out PostgreSQL's
	// idle-transaction timer on the take's own backend, which another test's load beside it could
	// delay.
	database := storetest.Open(t)
	pool := &pausedTakePool{Holds: database.Pool, pool: database.Pool}
	hold, err := duty.TryHold(context.Background(), pool, holdName, uuid.New(), duty.HoldOptions{TTL: time.Hour, Renew: time.Second, Margin: time.Second, TakeIdle: takeIdleShort})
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
// the take fail with division-by-zero. It does not target the idle bound, so it turns it off.
func TestATakeStillReportsAnUnrelatedPostgresError(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	pool := &pausedTakePool{Holds: database.Pool, pool: database.Pool, failOther: true}
	hold, err := duty.TryHold(context.Background(), pool, holdName, uuid.New(), duty.HoldOptions{TTL: time.Hour, Renew: time.Second, Margin: time.Second, TakeIdle: takeIdleTestOff})
	var pgErr *pgconn.PgError
	if hold != nil || !errors.As(err, &pgErr) || pgErr.Code != "22012" || duty.TakeErrorLevel(err) != slog.LevelError {
		t.Fatalf("take with a division-by-zero error = %v, %v; want an error with SQLSTATE 22012", hold, err)
	}
}
