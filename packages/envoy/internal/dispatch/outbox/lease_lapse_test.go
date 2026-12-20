package outbox

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/duty/dutytest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// When the outbox's take of the publisher hold loses its commit answer and its first cleanup lapse
// fails, the row is committed but no hold here renews or frees it (duty.ErrTakeUnsettled). Run's
// stop must retry that lapse, so the committed row is free rather than kept for the hold's whole TTL.
//
// The per-caller control for the outbox arm of the shared duty.UnsettledTake fix, through the inert
// takePool seam (dutytest.LostAnswers). The dial blocks, so no connection event wakes the standby,
// and its clock is a fake nothing advances, so its holdRetry timer never fires: between the failed
// take and the stop nothing retries the lapse but the stop. Without the outbox's Record on the take
// and Settle on stop (its pre-fix form), the run stops without retrying and the committed row stays
// live: this fails.
func TestAnOutboxStoppingAfterAFailedLapseRetriesIt(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	o := New(Deps{
		Store:     database,
		Publisher: &recordingPublisher{},
		Broker:    events.NewBroker(),
		Listen:    func(ctx context.Context) (*pgx.Conn, error) { <-ctx.Done(); return nil, ctx.Err() },
	})
	leases := &dutytest.LostAnswers{Takes: database.Pool, FailFirstLapse: true}
	o.takePool = leases
	o.clock = clocktest.New(time.Time{})
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan struct{})
	go func() { defer close(stopped); o.Run(ctx) }()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the outbox run to stop", stopped)
	})
	// The lapse's failure is recorded atomically, so the stop's return from standby, which runs
	// after tryHold has recorded the unsettled take, sees it pending.
	waitFor(t, "the outbox's first cleanup lapse to fail", leases.Lapse.Failed)
	cancel()
	testwait.Receive(t, "the outbox run to stop", stopped)
	if _, left, err := duty.HoldToken(context.Background(), database.Pool, publisherHold); err != nil || left > 0 {
		t.Fatalf("after the stopped outbox's run returned, %s has %v left (err %v); want it free: its stop did not retry the failed lapse",
			publisherHold, left, err)
	}
}
