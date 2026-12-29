package delivery

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const stalledWriteDeadline = 24 * time.Hour

func requireStalledWriteDeadline(t *testing.T, conn *natsgo.Conn) {
	t.Helper()
	if got := conn.Opts.FlusherTimeout; got != stalledWriteDeadline {
		t.Fatalf("control: the holder's connection writes with a deadline of %s (Opts.FlusherTimeout), want stalledWriteDeadline (%s): its stalled write would end by itself rather than by the sever", got, stalledWriteDeadline)
	}
}

func TestALostHoldSeversTwoPendingHandBacksBehindALiveWrite(t *testing.T) {
	t.Parallel()
	testnats.RequireSocketQueues(t)
	ackWaitPastTheRun(t)
	tuning := tuningFor(t)
	var row heldHandBack
	pool, ctx := deliveryTestPool(t)
	row.pool = pool
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	link := testnats.StartHandshakeHold(t, natsURL)
	t.Cleanup(link.Restore)
	publisher := intakeTestClient(t)
	row.publisher = publisher
	row.recorded = watchDurableEvents(t, natsURL)

	const inFlight = 100
	row.holderAndStandby = startHolderAndStandby(t, pool, publisher, link.URL(), natsURL, inFlight, envoybustest.WithWriteDeadline(stalledWriteDeadline))
	holder := row.holder
	holderConn := holder.client.Connection()
	requireStalledWriteDeadline(t, holderConn)
	row.conn = holderConn

	row.sequences = append(row.sequences, publishMergedPullRequest(t, publisher, inFlight))
	waitFor(t, func() bool { return holder.fetches(inFlight) == 1 }, func() string {
		return "the holder never started on the first message: " + consumerState(publisher)
	})
	row.sequences = append(row.sequences, publishMergedPullRequest(t, publisher, inFlight))
	row.sequences = append(row.sequences, publishMergedPullRequest(t, publisher, inFlight))
	row.delivery = subscribedDelivery(holder.intake)
	waitFor(t, func() bool { return queuedBehindKeys(row.delivery) == 2 }, func() string {
		return fmt.Sprintf("control: %d message(s) wait behind the holder's handler, want the second and third messages: %s", queuedBehindKeys(row.delivery), consumerState(publisher))
	})

	wait := tuning.callWait.Swap(math.MaxInt64)
	restoreWait := sync.OnceFunc(func() { tuning.callWait.Store(wait) })
	t.Cleanup(restoreWait)
	var holding sync.Once
	held := make(chan struct{})
	stopID := make(chan uint64, 1)
	thawed := make(chan func(), 1)
	hook := func() {
		holding.Do(func() {
			stopID <- goroutinetest.ID()
			restoreWait()
			thawed <- link.HoldStalledWrite(t, holderConn)
			close(held)
		})
	}
	row.delivery.beforeHandBackPublish.Store(&hook)
	row.from = row.recorded.count()
	done := make(chan struct{})
	row.stopped = done
	go func() {
		holder.stop()
		close(done)
	}()
	waitFor(t, holder.keyedRunnerStopped, func() string {
		return "the stopping holder has not stopped its keyed runner: " + consumerState(publisher)
	})
	holder.release()
	testwait.Receive(t, "the stop's hand-back to reach its publish (control)", held)
	stopping := testwait.Receive(t, "the stop's goroutine id, sent before held closed", stopID)
	row.thaw = testwait.Receive(t, "the hook's stalled write, sent before held closed", thawed)
	passCallWaitOnceParked(t, row.callClock, stopping, "the first hand-back's publish", handBackPublish...)
	testwait.Until(t, "the second hand-back to pass its connection check while the live write is held", func() (string, bool) {
		row.delivery.mu.Lock()
		pending, allowed := row.delivery.publishing, row.delivery.handBackAllowed
		row.delivery.mu.Unlock()
		if !allowed {
			t.Fatal("the second hand-back was withheld because a write held the lock on a live connection")
		}
		if pending == 2 {
			return "both hand-backs admitted", true
		}
		passNextWait(row.callClock, callWait(t))
		return fmt.Sprintf("%d hand-back publish(es) pending, want 2", pending), false
	})
	passCallWaitOnceParked(t, row.callClock, stopping, "the second hand-back's publish", handBackPublish...)
	row.passStop(t)
	if !row.handBackPending() {
		t.Fatal("control: the stop's hand-back reached NATS while the write was held")
	}
	if !holdLive(t, row.pool, row.holder.intake.holder) {
		t.Fatal("control: the stop released its hold with its hand-back pending")
	}
	row.holder.leases.cut.Store(true)
	loseHoldUntilSevered(t, row.holdClock, row.holder.intake,
		"the lost hold's sever to close the connection that carries the pending hand-back (a sever that waits behind the connected read's lock leaves it open)",
		connectionClosed(row.conn))
	pendingAtSever := row.handBackPending()
	lapseHoldRow(t, row.pool, row.holder.intake.holder)
	row.standby.untilDelivering(t, "the standby to take over the hold the holder lost")
	row.recorded.waitFor(t, func() bool { return slices.Contains(row.recorded.since(row.from), durableCreated) }, func() string {
		return fmt.Sprintf("the standby did not take over the lapsed hold and create the durable: %q; %s", row.recorded.since(row.from), consumerState(row.publisher))
	})
	row.thaw()
	testwait.Receive(t, "the hand-back's publish to return once the link moved", row.delivery.handBacksLanded())
	if err := row.conn.FlushWithContext(testnats.Context(t)); err != nil && !errors.Is(err, natsgo.ErrConnectionClosed) {
		t.Fatalf("flush the holder's connection once its link moved: %v", err)
	}
	row.recorded.barrier(t)
	t.Logf("at the sever: hand-back pending=%v; events after: %q", pendingAtSever, row.recorded.since(row.from))
	requireNoHandBackAfterCreation(t, row.recorded, row.from, row.publisher, row.sequences)
}

func TestALostHoldSeversAnUnconfirmedHandBackWhileTheFinalizersFlushWaits(t *testing.T) {
	t.Parallel()
	testnats.RequireSocketQueues(t)
	logs := captureIntakeLogs(t)
	ackWaitPastTheRun(t)
	tuning := tuningFor(t)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	link := testnats.StartHandshakeHold(t, natsURL)
	t.Cleanup(link.Restore)
	publisher := intakeTestClient(t)
	recorded := watchDurableEvents(t, natsURL)

	const inFlight = 100
	started := startHolderAndStandby(t, pool, publisher, link.URL(), natsURL, inFlight, envoybustest.WithWriteDeadline(stalledWriteDeadline))
	holder, stopClock, holdClock, standby := started.holder, started.stopClock, started.holdClock, started.standby
	holderConn := holder.client.Connection()
	requireStalledWriteDeadline(t, holderConn)
	publishMergedPullRequest(t, publisher, inFlight)
	waitFor(t, func() bool { return holder.fetches(inFlight) == 1 }, func() string {
		return "the holder never started on the first message: " + consumerState(publisher)
	})
	publishMergedPullRequest(t, publisher, inFlight)
	delivery := subscribedDelivery(holder.intake)
	waitFor(t, func() bool { return queuedBehindKeys(delivery) == 1 }, func() string {
		return fmt.Sprintf("control: %d message(s) wait behind the holder's handler, want the second message: %s", queuedBehindKeys(delivery), consumerState(publisher))
	})

	wait := tuning.callWait.Swap(math.MaxInt64)
	restoreWait := sync.OnceFunc(func() { tuning.callWait.Store(wait) })
	t.Cleanup(restoreWait)
	var freezing sync.Once
	frozen := make(chan struct{})
	hook := func() {
		freezing.Do(func() {
			restoreWait()
			link.Freeze()
			close(frozen)
		})
	}
	delivery.beforeHandBackPublish.Store(&hook)
	from := recorded.count()
	stopped := make(chan struct{})
	go func() {
		holder.stop()
		close(stopped)
	}()
	waitFor(t, holder.keyedRunnerStopped, func() string {
		return "the stopping holder has not stopped its keyed runner: " + consumerState(publisher)
	})
	holder.release()
	testwait.Receive(t, "the stop's hand-back to reach its publish (control)", frozen)
	waitFor(t, delivery.handedBack, func() string {
		return "control: the stop's hand-back was never published after its hook: " + consumerState(publisher)
	})
	testwait.Receive(t, "the hand-back's publish to land in the frozen link's socket (control)", delivery.handBacksLanded())
	passStopOn(t, stopClock, holdClock, started.callClock, stopped)
	if !loggedMessage(logs(), intakeHoldFinalizing) || !holdLive(t, pool, holder.intake.holder) {
		t.Fatalf("control: the stop released its hold although no flush could confirm its hand-back; logged %q", loggedMessages(logs()))
	}
	thaw := link.HoldStalledWrite(t, holderConn)
	holder.leases.cut.Store(true)
	loseHoldUntilSevered(t, holdClock, holder.intake,
		"the lost hold's sever to close the connection that carries the unconfirmed hand-back while the finalizer's flush waits for nats.go's lock (a finalizer that reads the loss only between its flushes leaves it open)",
		connectionClosed(holderConn))
	lapseHoldRow(t, pool, holder.intake.holder)
	standby.untilDelivering(t, "the standby to take over the hold the holder lost")
	recorded.waitFor(t, func() bool { return slices.Contains(recorded.since(from), durableCreated) }, func() string {
		return fmt.Sprintf("the standby did not take over the lapsed hold and create the durable: %q; %s", recorded.since(from), consumerState(publisher))
	})
	thaw()
}

func connectionClosed(conn *natsgo.Conn) func() (string, bool) {
	var asked chan bool
	return func() (string, bool) {
		if asked == nil {
			asked = make(chan bool, 1)
			go func(answer chan<- bool) { answer <- conn.IsClosed() }(asked)
		}
		select {
		case closed := <-asked:
			asked = nil
			if closed {
				return "the holder's connection is closed", true
			}
			return "the holder's connection is open (IsClosed answered false)", false
		default:
			return "the holder's connection has not answered IsClosed: nats.go's connection lock is held", false
		}
	}
}
