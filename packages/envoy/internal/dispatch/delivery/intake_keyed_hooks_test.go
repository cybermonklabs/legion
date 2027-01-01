//go:build testhooks

package delivery

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestAStopAfterTheConnectionWasReplacedDrainsTheRestoredSubscription(t *testing.T) {
	t.Parallel()
	logs, logger := captureTestLogs(t)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	fake := newFakeGitHub(t)
	held := holdPullRequestOne(fake)
	github := fake.newHoldingClient()
	natsClient := intakeTestClient(t, envoybustest.WithLogger(logger))
	hooked := make(chan struct{}, 8)
	natsClient.AddReconnectHook(func(context.Context, *natsgo.Conn) error {
		hooked <- struct{}{}
		return nil
	})
	ackWaitPastTheRun(t)
	intake := newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), github, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	intake.clock = fakeIntakeClock()
	stop := runIntake(t, intake)
	t.Cleanup(held.release)
	awaitBoundDurable(t, natsClient)

	observer := testnats.Connect(t, testnats.URL(t))
	t.Cleanup(observer.Close)
	deliverSubject := deliveryConsumerInfo(t, natsClient).Config.DeliverSubject
	keepInterest, err := observer.SubscribeSync(deliverSubject)
	if err != nil {
		t.Fatalf("subscribe to keep interest on %q across the connection replacement: %v", deliverSubject, err)
	}
	if err := observer.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the subscription keeping interest across the connection replacement: %v", err)
	}

	natsClient.Conn.Close()
	testwait.Receive(t, "the client's reconnect hooks to run", hooked)
	if err := natsClient.Connection().FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the client's restored subscription: %v", err)
	}
	if err := keepInterest.Unsubscribe(); err != nil {
		t.Fatalf("unsubscribe after the client's restored subscription reached the server: %v", err)
	}
	if err := observer.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the unsubscribe after the connection replacement: %v", err)
	}
	waitFor(t, func() bool { return natsClient.SubOKForTest() && deliveryConsumerInfo(t, natsClient).PushBound }, func() string {
		return "the client never bound the intake's subscription again on its new connection"
	})
	intake.mu.Lock()
	delivery := intake.delivering
	intake.mu.Unlock()
	if delivery.sub.IsValid() {
		t.Fatal("the handle subscribe returned is still valid on the replaced connection; the test proves nothing")
	}

	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 1, mergedPullRequest(1))
	held.awaitEntered(t)
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		stop()
	}()
	waitFor(t, delivery.stopping.Load, func() string { return "the intake never began stopping" })
	waitFor(t, func() bool { return !deliveryConsumerInfo(t, natsClient).PushBound }, func() string {
		return "the stopping intake's subscription stayed bound to the durable while its handler ran: the stop did not drain " +
			"the subscription the client restored on its new connection"
	})
	before := deliveryConsumerInfo(t, natsClient).Delivered.Consumer
	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", 2, mergedPullRequest(2))
	var info *natsgo.ConsumerInfo
	waitFor(t, func() bool {
		info = deliveryConsumerInfo(t, natsClient)
		return info.NumPending > 0 || info.Delivered.Consumer != before
	}, func() string {
		return fmt.Sprintf("the durable never counted pull request 2, published during the stop, pending or delivered: %+v", info)
	})
	if info.PushBound || info.Delivered.Consumer != before {
		t.Fatalf("with pull request 2 pending the durable reads push_bound=%t and %d message(s) delivered since the stop drained it, want unbound and none: the stopping intake was still subscribed",
			info.PushBound, info.Delivered.Consumer-before)
	}
	if events := held.of("1"); !slices.Equal(events, []string{"start 1"}) {
		t.Fatalf("pull request 1's events as pull request 2 was published during the stop = %q, want its held fetch alone: the stop drained with no handler running", events)
	}

	held.release()
	testwait.Receive(t, "the stopping intake to return once its handler ended", stopped)
	if delivered := deliveryConsumerInfo(t, natsClient).Delivered.Consumer; delivered != before {
		t.Fatalf("the durable delivered %d message(s) to the stopping intake after its stop began, want none", delivered-before)
	}
	for _, record := range logs() {
		if message, _ := record["msg"].(string); strings.Contains(message, "drain") {
			t.Errorf("the stop logged %q (%v)", message, record["error"])
		}
	}
	waitFor(t, func() bool { return !holdLive(t, pool, intake.holder) }, func() string {
		return "the stopped intake still holds the durable's hold"
	})

	tries := newHoldTries()
	replacement := newIntake(tuningFor(t), intakeTestClient(t, envoybustest.WithLogger(logger)), pool, dayLongHoldRows{deliveryTestLeases(t, pool)}, github, events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	tries.on(replacement)
	t.Cleanup(func() {
		finalized := make(chan struct{})
		go func() {
			defer close(finalized)
			replacement.waitFinalizers()
		}()
		moveTicks(t, tries.clock, intakeFlushWait, func() bool { return closedChannel(finalized) }, func() string {
			return fmt.Sprintf("the replacement's finalizer has not returned; its hold clock stands at %s, with %v armed", tries.clock.Now(), tries.clock.Armed())
		})
	})
	runIntake(t, replacement)
	if !tries.first(t, "the replacement's first try") {
		tries.untilDelivering(t, "the replacement to take the durable over")
	}
	awaitAcknowledged(t, natsClient)
	if events, want := held.of("2"), []string{"start 2", "end 2"}; !slices.Equal(events, want) {
		t.Fatalf("pull request 2's events = %q, want %q: the next process handles the message published during the stop", events, want)
	}
}
