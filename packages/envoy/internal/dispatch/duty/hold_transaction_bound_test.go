package duty_test

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type takeBounds struct{ idle, lock int64 }

type observingTakePool struct {
	duty.Holds
	pool   *store.Pool
	bounds chan takeBounds
}

func (p *observingTakePool) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := p.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	return &observingTakeTx{Tx: tx, bounds: p.bounds}, nil
}

func (p *observingTakePool) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	tx, err := p.pool.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &observingTakeTx{Tx: tx, bounds: p.bounds}, nil
}

type observingTakeTx struct {
	pgx.Tx
	bounds chan takeBounds
}

func (tx *observingTakeTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	var got takeBounds
	if err := tx.Tx.QueryRow(ctx, `select
		(select setting::bigint from pg_settings where name = 'idle_in_transaction_session_timeout'),
		(select setting::bigint from pg_settings where name = 'lock_timeout')`).Scan(&got.idle, &got.lock); err != nil {
		return pgconn.CommandTag{}, err
	}
	tx.bounds <- got
	return tx.Tx.Exec(ctx, sql, args...)
}

// A refused take holds the existing holder's row lock until its transaction ends. PostgreSQL must
// bound an idle taker's transaction even if its client freezes, so a live holder's renewals cannot
// be blocked indefinitely. The wrapper reads the effective settings before the take.
func TestARefusedTakeHasServerBoundsBeforeItLocksTheHolder(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx := context.Background()
	var baselineLock int64
	if err := database.Pool.QueryRow(ctx, `select setting::bigint from pg_settings where name = 'lock_timeout'`).Scan(&baselineLock); err != nil {
		t.Fatal(err)
	}
	_, err := database.Pool.Exec(ctx, `insert into duty_holds (name, holder, token, expires_at)
		values ($1, $2, '', now() + interval '1 hour')`, holdName, uuid.New())
	if err != nil {
		t.Fatal(err)
	}
	pool := &observingTakePool{Holds: database.Pool, pool: database.Pool, bounds: make(chan takeBounds, 1)}
	hold, err := duty.TryHold(ctx, pool, holdName, uuid.New(), duty.HoldOptions{TTL: time.Hour, Renew: time.Second, Margin: time.Second})
	if err != nil || hold != nil {
		t.Fatalf("take of a live hold = %v, %v; want a refusal", hold, err)
	}
	bounds := testwait.Receive(t, "the take transaction's server bounds", pool.bounds)
	if bounds.idle <= 0 || bounds.idle >= 1000 || bounds.lock != baselineLock {
		t.Fatalf("take transaction bounds: idle=%d ms, lock=%d ms; want idle shorter than the shortest renewal and the lock setting unchanged at %d ms", bounds.idle, bounds.lock, baselineLock)
	}
}

// A second taker may wait behind a first taker's row lock. A server-side lock timeout must not
// turn that ordinary wait into an error: the caller's context bounds it. The database holds the
// first transaction for longer than the old 200 ms limit after observing the second blocked.
func TestASecondTakerWaitsForTheFirstTakersRowLock(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	ctx, cancel := context.WithCancel(testwait.Context(t))
	holder := uuid.New()
	_, err := database.Pool.Exec(ctx, `insert into duty_holds (name, holder, token, expires_at)
		values ($1, $2, '', now() + interval '1 hour')`, holdName, holder)
	if err != nil {
		t.Fatal(err)
	}
	tx, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var firstPID int32
	if err := tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&firstPID); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `update duty_holds set token = 'locked' where name = $1`, holdName); err != nil {
		t.Fatal(err)
	}
	conn, err := database.Pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	waiterPID := conn.Conn().PgConn().PID()
	type answer struct {
		hold *duty.Hold
		err  error
	}
	done := make(chan answer, 1)
	finished := make(chan struct{})
	t.Cleanup(func() {
		cancel()
		_ = tx.Rollback(context.Background())
		testwait.Receive(t, "the second take to finish", finished)
		conn.Release()
	})
	go func() {
		defer close(finished)
		hold, err := duty.TryHold(ctx, conn, holdName, uuid.New(), duty.HoldOptions{TTL: time.Hour, Renew: time.Second, Margin: time.Second})
		done <- answer{hold, err}
	}()
	var early *answer
	testwait.Until(t, "the second take to wait on the first or return", func() (string, bool) {
		select {
		case result := <-done:
			early = &result
			return "the second take returned", true
		default:
		}
		var waiting bool
		if err := database.Pool.QueryRow(ctx, `select $1::integer = any(pg_blocking_pids($2::integer))`, firstPID, waiterPID).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return "the second take has not reached the row lock", waiting
	})
	if early != nil {
		t.Fatalf("the second take returned before the first released its lock: %v", early.err)
	}
	if _, err := database.Pool.Exec(ctx, `select pg_sleep(0.3)`); err != nil {
		t.Fatal(err)
	}
	select {
	case result := <-done:
		t.Fatalf("the second take returned while the first held its lock: %v", result.err)
	default:
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	result := testwait.Receive(t, "the second take to answer after the first releases its lock", done)
	if result.err != nil || result.hold != nil {
		t.Fatalf("the second take of the live hold = %v, %v; want nil, nil", result.hold, result.err)
	}
}
