package delivery

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/testwait"
)

// stalledHolds is a lease pool whose every statement waits for its context to end and then fails
// with the context's error, as a database that stops answering leaves a caller.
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

// stalledRow is the row stalledHolds answers once the read's context has ended.
type stalledRow struct{ err error }

func (r stalledRow) Scan(...any) error { return r.err }

// Each try an intake makes to take its durable ends at production's bound on the hold's clock: the
// read of the hold intakeHoldRenew after the try starts (takeHold), and the step a take-over runs
// before it changes the durable takeOverCallTimeout after it starts (runBeforeTakeOver). A test
// process's deadline (WithTakeTryDeadline) ends both at that moment instead. Each part of a row
// stalls the try on a database that does not answer, waits for the try to arm its bound on a fake
// hold clock that stands at its start, moves the clock to that bound, and requires the try to end
// there with its ERROR line: the hold not taken, and the take-over not going on.
func TestATryToTakeTheDurableEndsAtItsBound(t *testing.T) {
	t.Parallel()
	start := fakeIntakeClock().Now()
	deadline := start.Add(time.Hour)
	for _, row := range []struct {
		name    string
		options []IntakeOption
		// hold and step are when the hold's read and the step before a take-over end, from start.
		hold, step time.Duration
	}{
		{name: "production's bounds", hold: intakeHoldRenew, step: takeOverCallTimeout},
		{name: "a test process's deadline", options: []IntakeOption{WithTakeTryDeadline(clock.DeadlineAt(deadline, true))}, hold: time.Hour, step: time.Hour},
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

			holdClock = fakeIntakeClock()
			durable.holdClock = holdClock
			durable.beforeTakeOver = func(ctx context.Context) error {
				<-ctx.Done()
				return ctx.Err()
			}
			goesOn := make(chan bool, 1)
			go func() { goesOn <- durable.runBeforeTakeOver(t.Context()) }()
			holdClock.AwaitArmedAt(t, "the bound of the step before the take-over", start.Add(row.step))
			holdClock.Set(start.Add(row.step))
			if testwait.Receive(t, "the step before the take-over to end at its bound", goesOn) {
				t.Fatal("the take-over went on after its step drew no answer")
			}
			requireErrorLogged(t, logs, "dispatch delivery: the step before the take-over failed; the next attempt takes the durable over")
		})
	}
}

// requireErrorLogged fails t unless logs hold a record at ERROR whose message is message.
func requireErrorLogged(t *testing.T, logs func() []map[string]any, message string) {
	t.Helper()
	for _, record := range logs() {
		if record["level"] == "ERROR" && record["msg"] == message {
			return
		}
	}
	t.Fatalf("no ERROR record %q among %v", message, logs())
}
