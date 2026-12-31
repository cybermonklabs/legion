//go:build testhooks

package delivery

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

func TestACallbacksHandBackAsTheStopEndsLandsBeforeTheStandbyTakesOver(t *testing.T) {
	t.Parallel()
	t.Run("a callback's hand-back that lands before the stop's context ends", func(t *testing.T) {
		callbackHandBackAsTheStopEnds(t, false)
	})
	t.Run("a callback's hand-back held as the stop's context ends", func(t *testing.T) {
		callbackHandBackAsTheStopEnds(t, true)
	})
}

func callbackHandBackAsTheStopEnds(t *testing.T, heldPastTheStop bool) {
	logs := captureIntakeLogs(t)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	client := intakeTestClient(t)
	recorded := watchDurableEvents(t, natsURL)

	const number = 100
	keying := make(chan struct{})
	var entered sync.Once
	letKeyingGo := make(chan struct{})
	releaseKeying := sync.OnceFunc(func() { close(letKeyingGo) })
	t.Cleanup(releaseKeying)
	tuning := tuningFor(t)
	wanted := deliveryConsumerConfig(tuning)
	durable := newHeldDurable(tuning, client, dayLongHoldRows{deliveryTestLeases(t, pool)}, func(*intakeTuning) natsgo.ConsumerConfig { return wanted },
		func(msg *natsgo.Msg) (string, *contracts.Envelope, bool) {
			entered.Do(func() { close(keying) })
			<-letKeyingGo
			return intakeKeyWithoutWindow(msg)
		}, func(*intakeDelivery, intakeMessage) {})
	holdClock := fakeIntakeClock()
	durable.holdClock = holdClock
	if durable.takeHold(ctx); !durable.holds() {
		t.Fatal("control: the holder did not take the delivery durable's hold")
	}
	if _, err := durable.subscribe(wanted.DeliverSubject); err != nil {
		t.Fatalf("subscribe the holder at %s: %v", wanted.DeliverSubject, err)
	}
	if _, err := client.JS().AddConsumer(testnatsstream.NotificationsStream, &wanted); err != nil {
		t.Fatalf("create the delivery durable: %v", err)
	}
	token := intakeHoldToken{subject: wanted.DeliverSubject}
	if err := durable.hold.SetToken(ctx, token.String()); err != nil {
		t.Fatalf("record the holder's deliver subject: %v", err)
	}
	durable.recorded, durable.subject = token, wanted.DeliverSubject
	delivery := durable.delivering
	t.Cleanup(func() {
		finalized := make(chan struct{})
		go func() {
			defer close(finalized)
			durable.waitFinalizers()
		}()
		moveTicks(t, holdClock, intakeFlushWait, func() bool { return closedChannel(finalized) }, func() string {
			return fmt.Sprintf("the holder's finalizer has not returned; its hold clock stands at %s, with %v armed", holdClock.Now(), holdClock.Armed())
		})
	})
	t.Cleanup(func() { durable.stop(cancelled()) })

	tries := newHoldTries()
	standby := startIntakeProcessWith(t, pool, natsURL, func(int) bool { return true }, tries.on)
	tries.standBy(t, "the standby, while the holder held the durable", 0)
	from := recorded.count()
	sequences := []uint64{publishMergedPullRequest(t, client, number)}
	testwait.Receive(t, "the holder's callback to begin keying the message (control)", keying)

	atPublish := make(chan struct{})
	var reached sync.Once
	letPublishGo := make(chan struct{})
	releasePublish := sync.OnceFunc(func() { close(letPublishGo) })
	t.Cleanup(releasePublish)
	hook := func() {
		reached.Do(func() { close(atPublish) })
		<-letPublishGo
	}
	delivery.beforeHandBackPublish.Store(&hook)
	admitted := make(chan struct{})
	var admitting sync.Once
	afterAdmitted := func() { admitting.Do(func() { close(admitted) }) }
	delivery.afterHandBackAdmitted.Store(&afterAdmitted)

	stopping, endStop := context.WithCancel(context.Background())
	defer endStop()
	stopped := make(chan struct{})
	go func() {
		durable.stop(stopping)
		close(stopped)
	}()
	waitFor(t, func() bool { return stopReleased(delivery) }, func() string {
		return "control: the holder's stop never reached its wait for the drain to end"
	})
	releaseKeying()
	testwait.Receive(t, "the callback's hand-back to reach its publish (control: the rule withheld it if it never does)", atPublish)
	if !heldPastTheStop {
		releasePublish()
		testwait.Receive(t, "the callback's hand-back to be admitted once released (control: a sealed delivery withholds it)", admitted)
		testwait.Receive(t, "the callback's hand-back to land once released (control)", delivery.handBacksLanded())
	}
	endStop()
	testwait.Receive(t, "the holder's stop to return once its context ended", stopped)

	if heldPastTheStop && !holdLive(t, pool, durable.holder) {
		tries.untilDelivering(t, "the standby to take over the hold the holder released")
		waitFor(t, func() bool { return standby.fetches(number) == 1 }, func() string {
			return "control: the standby did not start the message the holder left: " + consumerState(client)
		})
		releasePublish()
		recorded.waitFor(t, func() bool {
			return handBackAfterCreation(recorded.since(from)) || loggedMessage(logs(), handBackSealed)
		}, func() string {
			return fmt.Sprintf("the callback's hand-back neither reached the server nor was withheld once released: %q; logged %q", recorded.since(from), loggedMessages(logs()))
		})
		if handBackAfterCreation(recorded.since(from)) {
			delivered := uint64(0)
			waitFor(t, func() bool {
				if info, err := client.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable); err == nil {
					delivered = info.Delivered.Consumer
				}
				return delivered >= 2
			}, func() string {
				return fmt.Sprintf("the stop released its hold before the callback's hand-back was decided, and the hand-back went on: the -NAK reached the server after the standby created the durable, and the standby's consumer has delivered the one message %d time(s); events %q",
					delivered, recorded.since(from))
			})
			t.Fatalf("the stop released its hold before the callback's hand-back was decided, and the hand-back went on: the -NAK reached the server after the standby created the durable, and the standby's consumer delivered the one message %d time(s); events %q",
				delivered, recorded.since(from))
		}
		standby.release()
		requireNoHandBackAfterCreation(t, recorded, from, client, sequences)
		return
	}
	releasePublish()
	moveTicks(t, holdClock, intakeFlushWait, func() bool { return holdReleased(t, pool) }, func() string {
		return fmt.Sprintf("the holder has not released its hold once its hand-back was let go; its hold clock stands at %s, with %v armed", holdClock.Now(), holdClock.Armed())
	})
	tries.untilDelivering(t, "the standby to take over the hold the holder released once the hand-back landed")
	waitFor(t, func() bool { return standby.fetches(number) >= 1 }, func() string {
		return fmt.Sprintf("the standby did not start the message the holder left: %s; events %q", consumerState(client), recorded.since(from))
	})
	standby.release()
	requireHandBackBeforeCreation(t, recorded, from, client, sequences)
}

func TestAStopUnderAnEndedContextHoldsTheMessageWaitingBehindItsKey(t *testing.T) {
	t.Parallel()
	var started atomic.Int32
	row := startStopRow(t, intakeKeyWithoutWindow, func(delivery *intakeDelivery, message intakeMessage) {
		started.Add(1)
		<-delivery.handling.Done()
		delivery.handBack(message.msg)
	}, true)
	naks := watchHandBacks(t, row.uri)
	delivery := row.delivery()
	row.publishPullRequestSeven(t)
	waitFor(t, func() bool { return started.Load() == 1 && queuedBehindKeys(delivery) == 1 }, func() string {
		return fmt.Sprintf("control: %d handler(s) started and %d message(s) wait behind their key, want the first in its handler and the second behind it", started.Load(), queuedBehindKeys(delivery))
	})

	idle := make(chan struct{})
	ended := make(chan struct{})
	t.Cleanup(func() { close(ended) })
	var waiting sync.Once
	armed := func() {
		waiting.Do(func() {
			var rowEnded bool
			if err := testwait.InHelper("intakeTuning.stopArmed", "the given-up handler's key to have no handler goroutine left", func() bool {
				select {
				case <-ended:
					rowEnded = true
					return true
				default:
				}
				return keysIdle(delivery)
			}); err != nil || rowEnded {
				return
			}
			close(idle)
		})
	}
	delivery.tuning.stopArmed.Store(&armed)
	stopped := row.stopUnder(cancelled())
	testwait.Receive(t, "the given-up handler's key to have no handler goroutine left once the give-up was armed (control)", idle)
	requireAnswered(t, "StopDelivering", testnats.Answers(t, "StopDelivering", stopped))
	delivery.tuning.stopArmed.Store(nil)
	if n := started.Load(); n != 1 {
		t.Fatalf("%d handlers started: the message waiting behind its key started its handler under the stop's ended context, rather than being held by the stop", n)
	}
	testwait.Receive(t, "every hand-back publish to have reached NATS once the stop returned", delivery.handBacksLanded())
	if err := row.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the intake's client: %v", err)
	}
	if n := naks(); n != 1 {
		t.Fatalf("the server was sent %d hand-back(s), want 1: the second message's, which the stop held and handed back once its drain answered", n)
	}
}
