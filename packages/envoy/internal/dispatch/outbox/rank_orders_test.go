package outbox

import (
	"context"
	"testing"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestOnlyTheHolderPublishesTheOrders(t *testing.T) {
	t.Parallel()
	database, frozen := frozenDatabaseClock(t, storetest.Open(t))
	ctx := testwait.Context(t)
	killed := uuid.New()
	if _, err := database.Pool.Exec(ctx, `
		insert into duty_holds (name, holder, expires_at) values ($1, $2, $3)
	`, publisherHold, killed, frozen.Add(stagedAhead)); err != nil {
		t.Fatalf("write the killed holder's last renewal: %v", err)
	}
	passes, ending, ended := make(chan struct{}, 1), make(chan struct{}), make(chan struct{})
	outbox := New(Deps{
		Store: database, Publisher: &recordingPublisher{}, Broker: events.NewBroker(), Listen: database.Pool.Listener,
		RunRankOrders: func(ctx context.Context, wake <-chan struct{}) {
			for {
				select {
				case <-ctx.Done():
					close(ending)
					<-ended
					return
				case <-wake:
					passes <- struct{}{}
				}
			}
		},
	})
	timers := clocktest.New(time.Time{})
	outbox.clock = timers
	stop := runOn(t, outbox)
	deadline := timers.Now().Add(stagedAhead)
	timers.AwaitArmedAt(t, "the standby's timer to the killed holder's lapse", deadline)
	testwait.Receive(t, "the wake of the standby's own LISTEN", outbox.rankWake)
	if _, err := database.Pool.Exec(ctx, `select pg_notify('dispatch_rank_orders', '')`); err != nil {
		t.Fatalf("notify dispatch_rank_orders: %v", err)
	}
	testwait.Receive(t, "the notice that the standby leaves alone", outbox.rankWake)

	slow, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = slow.Rollback(context.Background()) }()
	if _, err := slow.Exec(ctx, `lock table events in access exclusive mode`); err != nil {
		t.Fatalf("make the new holder's other first steps wait: %v", err)
	}
	if _, err := database.Pool.Exec(ctx, `
		update duty_holds set expires_at = now() where name = $1 and holder = $2
	`, publisherHold, killed); err != nil {
		t.Fatalf("lapse the killed holder's row: %v", err)
	}
	crossDeadline(timers, deadline, func() {})
	testwait.Receive(t, "the new holder's first pass over the orders, with no notice and before its other steps", passes)
	if err := slow.Rollback(ctx); err != nil {
		t.Fatal(err)
	}

	stopped := make(chan struct{})
	go func() { defer close(stopped); stop() }()
	testwait.Receive(t, "the end of the order work's context", ending)
	if holder := holdingProcess(t, database); holder != outbox.instance {
		t.Errorf("the hold names %s while the orders are still worked on, want %s", holder, outbox.instance)
	}
	close(ended)
	testwait.Receive(t, "the outbox to stop", stopped)
}
