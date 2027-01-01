package delivery

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/testwait"
)

type stalledHolds struct{}

func (stalledHolds) Acquire(ctx context.Context) (*pgxpool.Conn, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func (stalledHolds) AcquireForHold(ctx context.Context) (duty.HoldConn, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

func (stalledHolds) Exec(ctx context.Context, _ string, _ ...any) (pgconn.CommandTag, error) {
	<-ctx.Done()
	return pgconn.CommandTag{}, ctx.Err()
}

func (stalledHolds) QueryRow(ctx context.Context, _ string, _ ...any) pgx.Row {
	<-ctx.Done()
	return stalledRow{err: ctx.Err()}
}

type stalledRow struct{ err error }

func (r stalledRow) Scan(...any) error { return r.err }

func TestATryToTakeTheDurableEndsAtItsBound(t *testing.T) {
	t.Parallel()
	start := fakeIntakeClock().Now()
	deadline := start.Add(time.Hour)
	for _, row := range []struct {
		name    string
		options []IntakeOption
		hold    time.Duration
	}{
		{name: "production's bounds", hold: intakeHoldRenew},
		{name: "a test process's deadline", options: []IntakeOption{WithTakeDeadline(clock.DeadlineAt(deadline, true))}, hold: time.Hour},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			logs := captureIntakeLogs(t)
			tuning := tuningFor(t)
			for _, option := range row.options {
				option(tuning)
			}
			durable := newHeldDurable(tuning, nil, stalledHolds{}, deliveryConsumerConfig, intakeKeyWithoutWindow, func(*intakeDelivery, intakeMessage) {})

			holdClock := fakeIntakeClock()
			durable.holdClock = holdClock
			read := make(chan time.Duration, 1)
			go func() { read <- durable.takeHold(t.Context()) }()
			holdClock.AwaitArmedAt(t, "the bound of the try's read of the hold", start.Add(row.hold))
			holdClock.Set(start.Add(row.hold))
			testwait.Receive(t, "the try for the hold to end at its bound", read)
			if durable.holds() {
				t.Fatal("the try whose read of the hold drew no answer took the hold")
			}
			requireErrorLogged(t, logs, "dispatch delivery: read the intake's hold")
		})
	}
}

func requireErrorLogged(t *testing.T, logs func() []map[string]any, message string) {
	t.Helper()
	for _, record := range logs() {
		if record["level"] == "ERROR" && record["msg"] == message {
			return
		}
	}
	t.Fatalf("no ERROR record %q among %v", message, logs())
}
