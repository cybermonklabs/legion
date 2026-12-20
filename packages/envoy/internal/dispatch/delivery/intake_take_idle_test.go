package delivery

import (
	"context"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

type pausedTakeLeases struct {
	DurableLeases
	pool      *store.Pool
	failOther bool
	triggered atomic.Bool
}

func (p *pausedTakeLeases) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	tx, err := beginTestLease(ctx, p.DurableLeases, opts)
	if err != nil {
		return nil, err
	}
	return &pausedIntakeTake{Tx: tx, owner: p}, nil
}

type pausedIntakeTake struct {
	pgx.Tx
	owner *pausedTakeLeases
}

func (tx *pausedIntakeTake) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	tag, err := tx.Tx.Exec(ctx, sql, args...)
	if err != nil || !strings.HasPrefix(sql, "insert into duty_holds") {
		return tag, err
	}
	tx.owner.triggered.Store(true)
	if tx.owner.failOther {
		_, other := tx.Tx.Exec(ctx, `select 1 / 0`)
		return tag, other
	}
	// CONTROL: let PostgreSQL's idle-transaction bound end the stalled take. Rather than race a
	// fixed sleep against the bound, read the take's own backend on another connection until the
	// server has ended it, so the test turns on the server acting, not on wall-clock timing.
	var pid int32
	if scanErr := tx.Tx.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); scanErr != nil {
		return tag, scanErr
	}
	for {
		var idle bool
		if waitErr := tx.owner.pool.QueryRow(ctx, `select exists (select 1 from pg_stat_activity where pid = $1 and state = 'idle in transaction')`, pid).Scan(&idle); waitErr != nil {
			return tag, waitErr
		}
		if !idle {
			return tag, err
		}
	}
}

// takeIdleShortDelivery is a short idle-transaction bound for the one delivery row that targets it.
const takeIdleShortDelivery = 100 * time.Millisecond

// A take ended by PostgreSQL's idle-transaction bound is retried after a warning, not logged as a
// delivery error. An unrelated database error stays at ERROR. The idle row targets the bound, so it
// sets a short one of its own and runs alone; the other row does not target it and turns it off.
func TestAnIntakeLogsAnIdleTakeTimeoutAsAWarning(t *testing.T) {
	// Not parallel: its idle row sets a short idle bound (takeIdleShortDelivery) and waits out
	// PostgreSQL's idle-transaction timer on the take's backend, which another test's load beside
	// it could delay.
	for _, row := range []struct {
		name         string
		failOther    bool
		targetsBound bool
		level, code  string
	}{
		{name: "idle transaction", targetsBound: true, level: "WARN", code: "25P03"},
		{name: "other database error", failOther: true, level: "ERROR", code: "22012"},
	} {
		t.Run(row.name, func(t *testing.T) {
			if !row.targetsBound {
				t.Parallel()
			}
			pool, ctx := deliveryTestPool(t)
			seedDeliverySettings(t, ctx, pool)
			client := intakeTestClient(t)
			tuning := tuningFor(t)
			if row.targetsBound {
				tuning.takeIdle = takeIdleShortDelivery
			}
			var logs *logtest.Buffer
			leases := &pausedTakeLeases{DurableLeases: deliveryTestLeases(t, pool), pool: pool, failOther: row.failOther}
			durable := newHeldDurable(tuning, client, leases, deliveryConsumerConfig, intakeKeyWithoutWindow, func(*intakeDelivery, intakeMessage) {})
			durable.holdClock = fakeIntakeClock()
			testwait.Until(t, "the take to reach the forced error", func() (string, bool) {
				logs = &logtest.Buffer{}
				tuning.log = slog.New(slog.NewTextHandler(logs, nil))
				durable.takeHold(ctx)
				if durable.hold != nil {
					t.Fatal("control: the take succeeded before the forced error")
				}
				return logs.String(), leases.triggered.Load()
			})
			got := logs.String()
			if durable.hold != nil || !strings.Contains(got, "level="+row.level) || !strings.Contains(got, "dispatch delivery: take the intake's hold") || !strings.Contains(got, row.code) {
				t.Fatalf("take = %v, log %q; want no hold and %s naming SQLSTATE %s", durable.hold, got, row.level, row.code)
			}
		})
	}
}
