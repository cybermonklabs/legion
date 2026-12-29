package delivery

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/duty"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

// If this test fails because it is brittle, delete it.
func TestADurableLostOutsideATakeOverIsCreatedAgainAfterTheLastAckFloorRead(t *testing.T) {
	t.Parallel()
	loseDurableOutsideATakeOver(t, false)
}

func TestADurableLostOnceItsHandlingWasFencedIsCreatedAgainAfterTheLastAckFloorRead(t *testing.T) {
	t.Parallel()
	loseDurableOutsideATakeOver(t, true)
}

func loseDurableOutsideATakeOver(t *testing.T, fenced bool) {
	t.Helper()
	logs := captureIntakeLogs(t)
	pool, ctx := deliveryTestPool(t)
	key := seedHeadIssue(t, ctx, pool, 61)
	natsClient := intakeTestClient(t)
	leases := dayLongHoldRows{deliveryTestLeases(t, pool)}
	checks := make(chan struct{}, 1)
	checked := func() {
		select {
		case checks <- struct{}{}:
		default:
		}
	}
	tuningFor(t).checked.Store(&checked)
	holdClock := fakeIntakeClock()
	start := holdClock.Now()
	intake := newIntake(tuningFor(t), natsClient, pool, leases, newFakeGitHub(t).newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor())
	intake.holdClock = holdClock
	startIntake(t, intake)
	bound := awaitPushBound(t, natsClient, "", "the intake never bound its durable")
	check := func(n int, what string) {
		t.Helper()
		holdClock.AwaitArmedAt(t, fmt.Sprintf("the intake's check %d of its durable", n), start.Add(time.Duration(n)*intakeHoldRenew))
		holdClock.Set(start.Add(time.Duration(n) * intakeHoldRenew))
		testwait.Receive(t, what, checks)
	}

	const firstBefore, secondBefore, firstAfter, secondAfter = 6101, 6102, 6103, 6104
	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", firstBefore, openedForKey(firstBefore, key, "6101610161016101610161016101610161016101"))
	lastAcked := publishPullRequestEnvelope(t, natsClient, "acme", "widgets", secondBefore, openedForKey(secondBefore, key, "6102610261026102610261026102610261026102"))
	awaitAcknowledged(t, natsClient)
	check(1, "the intake's check that reads the ack floor at the second pull request")

	taken, release := make(chan struct{}), make(chan struct{})
	ran := make(chan bool, 1)
	go func() {
		ran <- duty.Exclusive(ctx, nil, leases, consumerLease(consumernames.DispatchDeliveryDurable), time.Time{}, 0, func(context.Context) {
			close(taken)
			<-release
		})
	}()
	releaseLease := sync.OnceFunc(func() { close(release) })
	t.Cleanup(releaseLease)
	testwait.Receive(t, fmt.Sprintf("the test to take the %s lease", consumerLease(consumernames.DispatchDeliveryDurable)), taken)

	if fenced {
		if _, err := duty.AdvanceGeneration(ctx, pool, intakeHoldName(consumernames.DispatchDeliveryDurable)); err != nil {
			t.Fatal(err)
		}
		intake.mu.Lock()
		handling := intake.delivering.handling
		intake.mu.Unlock()
		if _, err := duty.ExecFenced(handling, pool, `select 1`); !errors.Is(err, duty.ErrFenced) || !intake.fenced() {
			t.Fatalf("control: a write of the handling after its generation moved answered %v, want its refusal to end the handling", err)
		}
	}
	if err := natsClient.JS().DeleteConsumer(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable); err != nil {
		t.Fatalf("delete the delivery durable: %v", err)
	}
	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", firstAfter, openedForKey(firstAfter, key, "6103610361036103610361036103610361036103"))
	publishPullRequestEnvelope(t, natsClient, "acme", "widgets", secondAfter, openedForKey(secondAfter, key, "6104610461046104610461046104610461046104"))

	lost := func() bool {
		for _, record := range logs() {
			if record["level"] == "ERROR" && record["msg"] == durableLost && record["name"] == consumernames.DispatchDeliveryDurable {
				return true
			}
		}
		return false
	}
	check(2, "the intake's check that finds its durable gone")
	if !lost() {
		t.Fatalf("the intake's check of its deleted durable did not say at ERROR that it was lost: %v", logs())
	}
	holdName := intakeHoldName(consumernames.DispatchDeliveryDurable)
	var token string
	waitFor(t, func() bool {
		read, _, err := duty.HoldToken(ctx, leases, holdName)
		token = read
		return err == nil && parseIntakeHoldToken(read).start == lastAcked+1
	}, func() string {
		return fmt.Sprintf("the hold's token after the loss is %q, want it to record the start %d, the sequence after the last ack floor the intake read", token, lastAcked+1)
	})

	releaseLease()
	if held := testwait.Receive(t, "the test's duty.Exclusive to return once the lease was released", ran); !held {
		t.Fatalf("the test never held the %s lease, so the durable could be created again before the publishes", consumerLease(consumernames.DispatchDeliveryDurable))
	}
	moveTicks(t, holdClock, durableBindInterval, func() bool {
		info, err := natsClient.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		return err == nil && info.PushBound && info.Config.DeliverSubject != bound.Config.DeliverSubject
	}, func() string {
		return fmt.Sprintf("the intake never created its lost durable again; its hold clock stands %s past its start: %s",
			holdClock.Now().Sub(start), consumerState(natsClient))
	})
	created := awaitPushBound(t, natsClient, bound.Config.DeliverSubject, "the intake never created its lost durable again")
	for _, number := range []int{firstAfter, secondAfter} {
		waitFor(t, func() bool { return headRows(t, ctx, pool, number) == 1 }, func() string {
			return fmt.Sprintf("%s#%d, published after the durable was lost, has %d head rows after the durable was created again at %d, want 1\n%s",
				deliveryRepo, number, headRows(t, ctx, pool, number), created.Config.OptStartSeq, intakeStateReport(t, natsClient))
		})
	}
	if created.Config.OptStartSeq != lastAcked+1 {
		t.Fatalf("the lost durable was created again at %d, want %d, the sequence after the last ack floor the intake read", created.Config.OptStartSeq, lastAcked+1)
	}
}
