package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/internal/bus"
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
	hold, err := duty.TryHold(ctx, deliveryTestLeases(t, pool), "delivery-test-retry-held-loss", uuid.New(),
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
	d := &heldDurable{nats: client, name: durable, tuning: tuningFor(t), hold: hold, holdClock: holdClock}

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
		answered <- d.retryHeld(finish, "delete NATS consumer to take it over", func(call context.Context) error {
			mu.Lock()
			tries = append(tries, conn.IsConnected())
			mu.Unlock()
			if err := js.DeleteConsumer(testnatsstream.NotificationsStream, durable, natsgo.Context(call)); err != nil && !errors.Is(err, natsgo.ErrConsumerNotFound) {
				return err
			}
			return nil
		})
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

func TestATakeOverStepWhoseRefusalAnotherSendCouldHaveDrawnIsTriedAgainWhereADenialIsGivenUpAtOnce(t *testing.T) {
	t.Parallel()
	const step = "update NATS consumer to take it over"
	subject := "$JS.API.CONSUMER.CREATE." + testnatsstream.NotificationsStream + "." + consumernames.DispatchDeliveryDurable
	update := fmt.Sprintf("bus: update consumer %s of %s", consumernames.DispatchDeliveryDurable, testnatsstream.NotificationsStream)
	denied := fmt.Errorf("%s: bus: %w to %q: nats: permissions violation: Permissions Violation for Publish to %q", update, bus.ErrPublishDenied, subject, subject)
	uncertain := fmt.Errorf("%s: %w", update, fmt.Errorf("%w: %w", fmt.Errorf("bus: %w to %q: %w: nats: permissions violation: Permissions Violation for Publish to %q",
		bus.ErrPublishUncertain, subject, bus.ErrPublishUnconfirmed, subject), context.DeadlineExceeded))
	for _, row := range []struct {
		name    string
		refusal error
		tries   int
		retried bool
	}{
		{"a denial", denied, 1, false},
		{"a refusal another send could have drawn", uncertain, 2, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			logs := captureIntakeLogs(t)
			pool, ctx := deliveryTestPool(t)
			holdClock := fakeIntakeClock()
			hold, err := duty.TryHold(ctx, deliveryTestLeases(t, pool), "delivery-test-retry-held-refusal", uuid.New(),
				duty.HoldOptions{TTL: intakeHoldTTL, Renew: intakeHoldRenew, Margin: intakeHoldMargin, Clock: holdClock})
			if err != nil {
				t.Fatalf("take the hold the row's step runs under: %v", err)
			}
			if hold == nil {
				t.Fatal("the row's hold is held by another process, though the test's database is its own")
			}
			t.Cleanup(func() { _ = hold.Release(context.Background()) })
			d := &heldDurable{name: consumernames.DispatchDeliveryDurable, tuning: tuningFor(t), hold: hold, holdClock: holdClock}

			tries := 0
			finish := testwait.Context(t)
			start := holdClock.Now()
			answered := make(chan error, 1)
			go func() {
				answered <- d.retryHeld(finish, step, func(context.Context) error {
					tries++
					if tries == 1 {
						return row.refusal
					}
					return nil
				})
			}()
			if row.retried {
				holdClock.AwaitArmedAt(t, "the step's wait before it tries again", start.Add(takeOverFirstRetry))
				holdClock.Advance(takeOverFirstRetry)
			}
			err = testwait.Receive(t, "the step's end", answered)
			if row.retried && err != nil || !row.retried && !errors.Is(err, row.refusal) || tries != row.tries {
				t.Fatalf("the step ended with %v after %d tries, want %d tries and an end that is tried again: %t", err, tries, row.tries, row.retried)
			}
			records := logs()
			retries := durableLines(records, takeOverStepRetried)
			gaveUp := durableLines(records, "dispatch delivery: "+step)
			if row.retried && (len(retries) != 1 || len(gaveUp) != 0 || !strings.Contains(fmt.Sprint(retries[0]["error"]), bus.ErrPublishUncertain.Error())) {
				t.Fatalf("the uncertain refusal logged %d retries and %d ERRORs, want one retry naming the uncertain refusal and no ERROR: %v", len(retries), len(gaveUp), records)
			}
			if !row.retried && (len(retries) != 0 || len(gaveUp) != 1 || gaveUp[0]["level"] != "ERROR") {
				t.Fatalf("the denial logged %d retries and %d ERRORs, want no retry and one ERROR: %v", len(retries), len(gaveUp), records)
			}
		})
	}
}
