package delivery

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/google/uuid"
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

func TestATakeOverStepThatStallsIsRetriedAfterItsCallDeadline(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	holdClock := fakeIntakeClock()
	start := holdClock.Now()
	hold, err := duty.TryHold(ctx, deliveryTestLeases(t, pool), "delivery-test-take-deadline", uuid.New(),
		duty.HoldOptions{TTL: time.Minute, Renew: 30 * time.Second, Margin: time.Second, Clock: holdClock})
	if err != nil || hold == nil {
		t.Fatalf("take the hold for the takeover step: %v, %v", hold, err)
	}
	t.Cleanup(func() { _ = hold.Release(context.Background()) })
	durable := &heldDurable{name: "take-deadline", tuning: tuningFor(t), hold: hold, holdClock: holdClock}
	finish, cancel := clock.WithShownTimeout(holdClock, ctx, takeOverFinishWithin)
	defer cancel()

	first, done := make(chan error, 1), make(chan error, 1)
	go func() {
		attempt := 0
		done <- durable.retryHeld(finish, "create NATS consumer", func(call context.Context) error {
			attempt++
			if attempt > 1 {
				return nil
			}
			<-call.Done()
			first <- call.Err()
			return call.Err()
		})
	}()
	deadline := start.Add(takeOverCallTimeout)
	holdClock.AwaitArmedAt(t, "the first create call's deadline", deadline)
	holdClock.Set(deadline)
	if err := testwait.Receive(t, "the first create call to stop", first); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the first create call ended with %v, want deadline exceeded", err)
	}
	retry := deadline.Add(takeOverFirstRetry)
	holdClock.AwaitArmedAt(t, "the create's retry", retry)
	holdClock.Set(retry)
	if err := testwait.Receive(t, "the retried create to finish", done); err != nil {
		t.Fatalf("retry the create under the same hold: %v", err)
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
