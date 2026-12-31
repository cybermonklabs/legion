package delivery

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testnatsstream"
)

const takeOverLossOutage = 4 * takeOverFirstRetry

func TestATakeOverStepLostWithItsConnectionWaitsForReconnectBeforeRetrying(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	holdClock := fakeIntakeClock()
	leases := deliveryTestLeases(t, pool)
	hold, err := duty.TryHold(ctx, leases, "delivery-test-retry-held-loss", uuid.New(),
		duty.HoldOptions{TTL: intakeHoldTTL, Renew: intakeHoldRenew, Margin: intakeHoldMargin, Clock: holdClock})
	if err != nil {
		t.Fatalf("take the hold the row's step runs under: %v", err)
	}
	if hold == nil {
		t.Fatal("the row's hold is held by another process, though the test's database is its own")
	}
	t.Cleanup(func() { _ = hold.Release(context.Background()) })
	replies := testnats.StartReplyHold(t, testnats.URL(t))
	t.Cleanup(replies.Restore)
	client, err := envoybustest.ConnectOwningStream([]string{replies.URL()}, envoybustest.WithReplicas(1), envoybustest.WithReconnectWait(10*time.Millisecond))
	if err != nil {
		t.Fatalf("connect through the reply hold: %v", err)
	}
	t.Cleanup(client.Close)
	const durable = "retry-held-loss"
	if _, err := client.JS().AddConsumer(testnatsstream.NotificationsStream, &natsgo.ConsumerConfig{Durable: durable, AckPolicy: natsgo.AckExplicitPolicy}); err != nil {
		t.Fatalf("create the durable the step deletes: %v", err)
	}
	d := &heldDurable{nats: client, leases: leases, name: durable, tuning: tuningFor(t), hold: hold, holdClock: holdClock}

	var (
		mu    sync.Mutex
		tries []bool
	)
	conn := client.Connection()
	js := client.JS()
	held := replies.Hold("$JS.API.CONSUMER.DELETE." + testnatsstream.NotificationsStream + "." + durable)
	finish, cancel := context.WithTimeout(context.Background(), takeOverFinishWithin)
	defer cancel()
	answered := make(chan error, 1)
	go func() {
		var err error
		d.withConsumerLease(finish, func(_ context.Context, lease *pgx.Conn) {
			err = d.retryHeld(finish, lease, "delete NATS consumer to take it over", func(call context.Context) error {
				mu.Lock()
				tries = append(tries, conn.IsConnected())
				mu.Unlock()
				if err := js.DeleteConsumer(testnatsstream.NotificationsStream, durable, natsgo.Context(call)); err != nil && !errors.Is(err, natsgo.ErrConsumerNotFound) {
					return err
				}
				return nil
			})
		})
		answered <- err
	}()
	testwait.Receive(t, "the hold to withhold the delete's answer", held.Withheld())
	replies.Cut()
	testwait.Until(t, "nats.go to read the connection down through the cut", func() (bool, bool) {
		connected := conn.IsConnected()
		return connected, !connected
	})
	now := holdClock.Now()
	besidesTheRenewal := func(armed []time.Time) []time.Time {
		return slices.DeleteFunc(slices.Clone(armed), now.Add(intakeHoldRenew).Equal)
	}
	waiting := besidesTheRenewal(holdClock.AwaitArmedWhere(t, "the step to wait beside its hold's deadline after the try the cut lost", func(armed []time.Time) bool {
		return len(besidesTheRenewal(armed)) > 1 && !slices.ContainsFunc(armed, now.Add(takeOverCallTimeout).Equal)
	}))
	if !slices.EqualFunc(waiting, []time.Time{hold.Deadline(), hold.Deadline()}, time.Time.Equal) {
		t.Fatalf("after the lost try the hold's deadline and the step's wait are armed for %v, want both for %s: a wait that ends before it tries the step again while the connection is down", waiting, hold.Deadline())
	}
	holdClock.Advance(takeOverLossOutage)
	replies.Restore()

	if err := testwait.Receive(t, "the step's answer once the connection was back", answered); err != nil {
		t.Fatalf("the take-over step whose first try the drop lost answered %v, want nil once the connection was back", err)
	}
	mu.Lock()
	made := append([]bool(nil), tries...)
	mu.Unlock()
	down := 0
	for _, up := range made[1:] {
		if !up {
			down++
		}
	}
	if down != 0 || len(made) != 2 {
		t.Fatalf("the step was tried %d times, %d of them after the lost one while the connection was down, want 2 tries and none while down: the lost try, and one at once when the connection was back",
			len(made), down)
	}
	if _, err := client.JS().ConsumerInfo(testnatsstream.NotificationsStream, durable); !errors.Is(err, natsgo.ErrConsumerNotFound) {
		t.Fatalf("the durable's read after the step = %v, want nats.ErrConsumerNotFound: the step deleted it", err)
	}
}
