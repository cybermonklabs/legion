package delivery

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testwait"
)

// These two rows need this branch's unsettled-take retry (duty.UnsettledTake), so they live apart
// from intake_take_after_stop_test.go: that file's rows must compile against main for their base
// control run, and these reference heldDurable.unsettled, which main does not have.

var errFirstLapse = errors.New("the first cleanup lapse failed")

type failFirstLapse struct {
	*lateTake
	failed atomic.Bool
}

func (f *failFirstLapse) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if strings.HasPrefix(sql, "with lapsed as") && f.failed.CompareAndSwap(false, true) {
		return pgconn.CommandTag{}, errFirstLapse
	}
	return f.lateTake.Exec(ctx, sql, args...)
}

// If an unanswered take's first lapse fails, the next try must retry that lapse before it reads
// the row. Otherwise it finds its own unrenewed hold live and stands by until the TTL passes.
func TestAnIntakeRetriesAnUnansweredTakesFailedLapseBeforeStandingBy(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	client := intakeTestClient(t)
	held := newLateTake(t, deliveryTestLeases(t, pool))
	held.loseAnswer = true
	leases := &failFirstLapse{lateTake: held}
	durable := newHeldDurable(tuningFor(t), client, leases, deliveryConsumerConfig, intakeKeyWithoutWindow, func(*intakeDelivery, intakeMessage) {})
	durable.holdClock = fakeIntakeClock()
	done := make(chan struct{})
	go func() { durable.takeHold(ctx); close(done) }()
	testwait.Receive(t, "the take to reach the database", held.reached)
	held.letGo()
	if err := testwait.Receive(t, "the take's commit to land", held.landed); err != nil {
		t.Fatalf("control: the take did not commit: %v", err)
	}
	testwait.Receive(t, "the unanswered take to return", done)
	if !leases.failed.Load() || !durable.unsettled.Pending() {
		t.Fatal("control: the first cleanup did not fail and leave the take unanswered")
	}
	held.loseAnswer = false
	durable.takeHold(ctx)
	if durable.hold == nil {
		t.Fatal("the next try stood by on its own unanswered take instead of retrying its failed lapse")
	}
	t.Cleanup(func() { _ = durable.hold.Release(context.Background()) })
}

// When the first cleanup of an unanswered take fails and the run stops before another try, its
// stop retries the lapse. The committed row must be free rather than kept for the hold's TTL.
func TestAnIntakeStoppingAfterAFailedLapseRetriesIt(t *testing.T) {
	t.Parallel()
	pool, parent := deliveryTestPool(t)
	seedDeliverySettings(t, parent, pool)
	client := intakeTestClient(t)
	held := newLateTake(t, deliveryTestLeases(t, pool))
	held.loseAnswer = true
	leases := &failFirstLapse{lateTake: held}
	tuning := tuningFor(t)
	attempted := make(chan struct{}, 1)
	hook := func(*heldDurable) { attempted <- struct{}{} }
	tuning.attempted.Store(&hook)
	durable := newHeldDurable(tuning, client, leases, deliveryConsumerConfig, intakeKeyWithoutWindow, func(*intakeDelivery, intakeMessage) {})
	durable.holdClock = fakeIntakeClock()
	ctx, cancel := context.WithCancel(parent)
	stopped := make(chan struct{})
	go func() { defer close(stopped); durable.run(ctx) }()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the intake run to stop", stopped)
	})
	testwait.Receive(t, "the take to reach the database", held.reached)
	held.letGo()
	if err := testwait.Receive(t, "the take's commit to land", held.landed); err != nil {
		t.Fatalf("control: the take did not commit: %v", err)
	}
	testwait.Receive(t, "the failed first take to return", attempted)
	if !leases.failed.Load() || !durable.unsettled.Pending() {
		t.Fatal("control: the first cleanup did not fail and leave the take unanswered")
	}
	cancel()
	testwait.Receive(t, "the intake run to stop", stopped)
	requireHoldFree(t, pool, "the unanswered take after its first lapse failed")
}
