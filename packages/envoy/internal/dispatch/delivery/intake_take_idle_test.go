package delivery

import (
	"context"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/duty/dutytest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// pausedTakeLeases is a lease pool whose take's transaction stalls until PostgreSQL ends it for
// idling, or fails with an unrelated error (dutytest.PausedTakeTx). It reads the take's backend
// through pool, a store pool of its own, because the reserved lease pool has only the one
// connection the take holds. triggered is set once the take's insert has run.
type pausedTakeLeases struct {
	DurableLeases
	pool      *store.Pool
	failOther bool
	triggered atomic.Bool
}

func (p *pausedTakeLeases) BeginTx(ctx context.Context, opts pgx.TxOptions) (pgx.Tx, error) {
	tx, err := p.DurableLeases.BeginTx(ctx, opts)
	if err != nil {
		return nil, err
	}
	return &dutytest.PausedTakeTx{Tx: tx, Observer: p.pool, FailOther: p.failOther, Reached: func() { p.triggered.Store(true) }}, nil
}

// takeIdleShortDelivery is a short idle-transaction bound for the one delivery row that targets it.
const takeIdleShortDelivery = 100 * time.Millisecond

// A take ended by PostgreSQL's idle-transaction bound is retried after a warning, not logged as a
// delivery error. An unrelated database error stays at ERROR. The idle row targets the bound, so it
// sets a short one of its own and runs alone; the other row does not target it and keeps
// tuningFor's long bound.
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
