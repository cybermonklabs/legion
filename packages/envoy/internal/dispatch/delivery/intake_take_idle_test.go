package delivery

import (
	"context"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"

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

func (p *pausedTakeLeases) Begin(ctx context.Context) (pgx.Tx, error) {
	tx, err := beginTestLease(ctx, p.DurableLeases)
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
	if tx.owner.failOther && strings.HasPrefix(sql, "set local idle_in_transaction_session_timeout") {
		return tx.Tx.Exec(ctx, "set local idle_in_transaction_session_timeout = '0'")
	}
	tag, err := tx.Tx.Exec(ctx, sql, args...)
	if err == nil && strings.HasPrefix(sql, "insert into duty_holds") {
		tx.owner.triggered.Store(true)
		if tx.owner.failOther {
			_, other := tx.Tx.Exec(ctx, `select 1 / 0`)
			return tag, other
		}
		// CONTROL: let PostgreSQL's idle-transaction timeout end the stalled take.
		if _, pause := tx.owner.pool.Exec(ctx, `select pg_sleep(0.8)`); pause != nil {
			return tag, pause
		}
	}
	return tag, err
}

// A take ended by PostgreSQL's idle-transaction bound is retried after a warning, not logged as a
// delivery error. An unrelated database error stays at ERROR. The idle row makes PostgreSQL end
// the actual transaction; the other row forces a different SQL error as a control.
func TestAnIntakeLogsAnIdleTakeTimeoutAsAWarning(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		failOther   bool
		level, code string
	}{
		{name: "idle transaction", level: "WARN", code: "25P03"},
		{name: "other database error", failOther: true, level: "ERROR", code: "22012"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedDeliverySettings(t, ctx, pool)
			client := intakeTestClient(t)
			tuning := tuningFor(t)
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
