package delivery

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// takeOverLossOutage is how long the row below keeps the connection down once its first try is
// lost: four of the first waits between tries (takeOverFirstRetry), so a step that only backed off
// tries again into the outage at least once, and far inside the hold's loss deadline and
// takeOverFinishWithin, so the try after the reconnect still fits.
const takeOverLossOutage = 4 * takeOverFirstRetry

// F2 (INFRA-8447, t-callers): a take-over step whose try the drop of its connection lost
// (bus.ErrRequestLostWithConnection) waits for that connection, holding nothing, and is tried
// again the moment it is back (retryHeld), so it sends nothing while the connection is down. The
// step is the take-over's delete of the durable (finishTakeOver): the delete reaches the server,
// which deletes the durable and answers, and the hold withholds that answer; the cut then drops the
// connection and refuses every reconnect until the row restores it. A try sent while nats.go
// reconnects is refused at once (bus.ErrReconnecting), so a step that only backed off sent the
// delete into the outage every backoff. The outage's span is the row's subject, not a wait for a
// fact: the row holds the connection down for takeOverLossOutage, past the first backoffs, and
// counts the tries made while it was down. Each try reads whether the connection is up as it
// starts.
//
// The control is retryHeld without the wait for the reconnect: it tries the delete again after
// takeOverFirstRetry while the connection is still down, and the row fails at its count of those
// tries.
func TestATakeOverStepLostWithItsConnectionWaitsForReconnectBeforeRetrying(t *testing.T) {
	t.Parallel()
	pool, ctx := deliveryTestPool(t)
	hold, err := duty.TryHold(ctx, deliveryTestLeases(t, pool), "delivery-test-retry-held-loss", uuid.New(),
		duty.HoldOptions{TTL: intakeHoldTTL, Renew: intakeHoldRenew, Margin: intakeHoldMargin})
	if err != nil {
		t.Fatalf("take the hold the row's step runs under: %v", err)
	}
	if hold == nil {
		t.Fatal("the row's hold is held by another process, though the test's database is its own")
	}
	t.Cleanup(func() { _ = hold.Release(context.Background()) })
	replies := testnats.StartReplyHold(t, testnats.URL(t))
	t.Cleanup(replies.Restore)
	client, err := bus.ConnectOwningStream([]string{replies.URL()}, bus.WithReplicas(1), bus.WithReconnectWait(10*time.Millisecond))
	if err != nil {
		t.Fatalf("connect through the reply hold: %v", err)
	}
	t.Cleanup(client.Close)
	const durable = "retry-held-loss"
	if _, err := client.JS().AddConsumer(bus.Stream, &natsgo.ConsumerConfig{Durable: durable, AckPolicy: natsgo.AckExplicitPolicy}); err != nil {
		t.Fatalf("create the durable the step deletes: %v", err)
	}
	d := &heldDurable{nats: client, name: durable, tuning: tuningFor(t), hold: hold, holdClock: clock.Real()}

	// tries records, for each try of the step, whether the connection was up as it started.
	var (
		mu    sync.Mutex
		tries []bool
	)
	conn := client.Connection()
	js := client.JS()
	held := replies.Hold("$JS.API.CONSUMER.DELETE." + bus.Stream + "." + durable)
	finish, cancel := context.WithTimeout(context.Background(), takeOverFinishWithin)
	defer cancel()
	answered := make(chan error, 1)
	go func() {
		answered <- d.retryHeld(finish, "delete NATS consumer to take it over", func(call context.Context) error {
			mu.Lock()
			tries = append(tries, conn.IsConnected())
			mu.Unlock()
			if err := js.DeleteConsumer(bus.Stream, durable, natsgo.Context(call)); err != nil && !errors.Is(err, natsgo.ErrConsumerNotFound) {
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
	time.Sleep(takeOverLossOutage)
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
	if _, err := client.JS().ConsumerInfo(bus.Stream, durable); !errors.Is(err, natsgo.ErrConsumerNotFound) {
		t.Fatalf("the durable's read after the step = %v, want nats.ErrConsumerNotFound: the step deleted it", err)
	}
}
