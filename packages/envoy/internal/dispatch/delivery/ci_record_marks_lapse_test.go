package delivery

import (
	"context"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/testwait"
)

// When the CI record watch's take of its hold loses its commit answer and its first cleanup lapse
// fails, the row is committed but no hold here renews or frees it (duty.ErrTakeUnsettled). The run's
// stop must retry that lapse, so the committed row is free rather than kept for the hold's whole TTL.
//
// This is the per-caller control for the CI record watch arm of the shared duty.UnsettledTake fix.
// On the pre-fix caller (watchOnlyRecords at 950e7299^, which neither records nor settles an
// unsettled take), the run stops without retrying and the committed row stays live: this fails.
func TestACIRecordWatchStoppingAfterAFailedLapseRetriesIt(t *testing.T) {
	t.Parallel()
	pool, parent := deliveryTestPool(t)
	held := newLateTake(t, deliveryTestLeases(t, pool))
	held.loseAnswer = true
	leases := &failFirstLapse{lateTake: held}
	watch := &watchOnlyRecords{
		watch:    &recordWatch{pool: pool, markAll: true, tuning: tuningFor(t)},
		leases:   leases,
		holder:   uuid.New(),
		throttle: &bindThrottle{},
	}
	ctx, cancel := context.WithCancel(parent)
	stopped := make(chan struct{})
	go func() { defer close(stopped); watch.run(ctx) }()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the CI record watch's run to stop", stopped)
	})
	testwait.Receive(t, "the CI record watch's take to reach the database", held.reached)
	held.letGo()
	if err := testwait.Receive(t, "the take's commit to land", held.landed); err != nil {
		t.Fatalf("control: the take did not commit: %v", err)
	}
	// The take's answer is lost and its first lapse fails, so the take leaves a committed hold row
	// that no hold here renews or frees. failed is atomic, so the stop's select, which runs after
	// takeHold has recorded the unsettled take, sees it pending.
	waitFor(t, func() bool { return leases.failed.Load() }, func() string {
		return "the CI record watch's first cleanup lapse to fail"
	})
	cancel()
	testwait.Receive(t, "the CI record watch's run to stop", stopped)
	if _, left, err := duty.HoldToken(context.Background(), pool, ciRecordWatchHoldName); err != nil || left > 0 {
		t.Fatalf("after the stopped CI record watch's run returned, %s has %v left (err %v); want it free: its stop did not retry the failed lapse",
			ciRecordWatchHoldName, left, err)
	}
}
