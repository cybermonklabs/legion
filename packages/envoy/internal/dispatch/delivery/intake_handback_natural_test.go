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

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

// stalledWriteDeadline is the write deadline the two rows below connect their holder with
// (bus.WithWriteDeadline): a day, past any run. Each row's stalled write (HoldStalledWrite) holds
// nats.go's connection lock until something ends it. Under nats.go's default deadline of a minute
// (DefaultFlusherTimeout) the write ended by itself within that minute, so a sever that waited behind
// the lock still came and closed the connection, and the row passed its defect well inside the
// shared wait's give-up. Under a day only the sever ends the write, so a sever that waits behind the
// lock never comes, and the row fails by name at its wait for the sever (loseHoldUntilSevered). It is
// the row's own value, a socket deadline nats.go keeps on the wall clock that no clock of this module
// reaches (INFRA-3149's item 9,
// dispatch://INFRA-3149/comment/cc01d314-cbbc-4990-b232-cb40ac523f86), and no verdict reads its
// length; each row requires only that its holder's connection writes with it.
const stalledWriteDeadline = 24 * time.Hour

// requireStalledWriteDeadline fails the row unless conn, its holder's connection, writes with
// stalledWriteDeadline (its Opts.FlusherTimeout, which bus.WithWriteDeadline sets): with nats.go's
// default the stalled write would end by itself, and the row would pass the defect it is written for.
func requireStalledWriteDeadline(t *testing.T, conn *natsgo.Conn) {
	t.Helper()
	if got := conn.Opts.FlusherTimeout; got != stalledWriteDeadline {
		t.Fatalf("control: the holder's connection writes with a deadline of %s (Opts.FlusherTimeout), want stalledWriteDeadline (%s): its stalled write would end by itself rather than by the sever", got, stalledWriteDeadline)
	}
}

// A lost hold ends the connection of a pending hand-back even while a read of that connection waits
// for nats.go's lock. The holder's stop holds two messages of a pull request behind the one in its
// handler. The first hand-back's publish waits behind a held write, which holds nats.go's lock, and
// the second's connected read (mayHandBack's natsConnected) waits for that lock and is left
// running: it takes the bus client's lock only to read the connection (bus.Client.Connection) and
// waits holding none of the client's. The holder's renewals are then refused: the connection that
// carries the pending hand-back must be closed before the standby can take the durable over, and no
// -NAK may reach the server after the standby's creation of it. A sever that waited for nats.go's
// lock would wait behind the held write. The holder writes with a deadline of a day
// (stalledWriteDeadline), so only the sever ends the held write: a sever that waits behind it never
// comes, and the row fails at its wait for the connection to close. A sever behind a caller that
// holds the client's lock while it waits for nats.go's (bus.Client.ResendRefusedCore) is
// internal/bus's row, TestASeverDoesNotWaitForACallerHoldingTheClientsLock in sever_lock_test.go.
//
// The stop's deadline is on the holder's stop clock (heldDurable.clock), a fake the row moves once
// the write is held (passStop), after it has waited for the first hand-back's publish and the
// second's connected read to park on nats.go's lock and passed each one's call wait
// (passCallWaitOnceParked): a mayHandBack that reads the client's flag (bus.Client.Connected), which
// waits on no lock, fails there by name. The hold runs on a fake of its own
// (heldDurable.holdClock), which renews nothing, so the row keeps the hold's row live as the
// renewals would (keepHoldRowLive): the row moves the hold clock to the loss deadline and past the
// wait the loss watcher arms for a flush's answer there, until the connection is closed
// (loseHoldUntilSevered), and only then lapses the hold's row on the database's clock
// (lapseHoldRow), so the standby, which tries for the hold only where the row moves its own fake
// (holdTries), takes the durable over. Once the standby has created it, the row lets the link move,
// waits until the hand-back's publish has returned, flushes the holder's connection unless it has
// closed, and takes a barrier of its watch before it reads the events.
func TestALostHoldSeversAPendingHandBackBehindAConnectedRead(t *testing.T) {
	t.Parallel()
	testnats.RequireSocketQueues(t)
	// The hand-backs are what must bring the messages to the standby, so the server's own redelivery
	// at the ack wait never comes inside the run (ackWaitPastTheRun).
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
	row.holderAndStandby = startHolderAndStandby(t, pool, publisher, link.URL(), natsURL, inFlight, bus.WithWriteDeadline(stalledWriteDeadline))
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
	// The two later messages have to be in the holder's hands, queued behind the first, before the
	// stop begins: the second's hand-back is the connected read left running. The durable's count of
	// messages outstanding does not say that (stopWithAHeldHandBack).
	row.delivery = subscribedDelivery(holder.intake)
	waitFor(t, func() bool { return queuedBehindKeys(row.delivery) == 2 }, func() string {
		return fmt.Sprintf("control: %d message(s) wait behind the holder's handler, want the second and third messages: %s", queuedBehindKeys(row.delivery), consumerState(publisher))
	})

	// The stop's hand-backs go out only once its drain has answered (mayHandBack), so the stop's
	// calls wait for NATS with no bound of the row's, and the hook puts the wait back as the first
	// hand-back's publish begins (stopWithAHeldHandBack).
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
	passCallWaitOnceParked(t, row.callClock, stopping, "the second hand-back's connected read", mayHandBackRead...)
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

// A lost hold ends the connection of an unconfirmed hand-back even while the finalizer's flush waits
// for nats.go's lock. The holder's stop hands back the message behind its handler onto a frozen
// link: the publish lands in the socket, the stop's flush gets no answer, and the stop returns with
// the hold renewing (finalizeHandBacks). Then a stalled write holds nats.go's lock, so the
// finalizer's next flush waits for that lock with no bound of its own, and the holder's renewals are
// refused. The holder's connection must be closed before the standby can take the durable over. A
// finalizer that read the lost hold only between its flushes, and severed from there, waited inside
// that flush, and left the connection open. The row checks the connection and not the order of
// events: what the frozen relay had already read of the socket before the sever is beyond the
// client, and reaches the server once the relay thaws. The holder writes with a deadline of a day
// (stalledWriteDeadline), so only the sever ends the stalled write: a sever that waits behind the
// finalizer's flush never comes, and the row fails at its wait for the connection to close.
//
// The stop's deadline is on the holder's stop clock (heldDurable.clock), and its flush's bound and
// the finalizer's ticks on its hold clock (heldDurable.holdClock), fakes the row moves once the
// hand-back has landed (passStop). The row then moves the hold clock to the loss deadline, which
// passes the finalizer's next tick, and past the wait the loss watcher arms for a flush's answer
// there, until the connection is closed (loseHoldUntilSevered), and only then lapses the hold's row
// on the database's clock (lapseHoldRow), which it keeps live until then as the renewals the hold
// clock never reaches would (keepHoldRowLive), and has the standby, which tries for the hold only
// where the row moves its own fake (holdTries), take the durable over. Each flush the stop and the
// finalizer make on the frozen link waits out nats.go's own span (intakeFlushWait, a wall-clock
// timeout inside bus.Client.ConfirmMarked that no clock of this module reaches).
func TestALostHoldSeversAnUnconfirmedHandBackWhileTheFinalizersFlushWaits(t *testing.T) {
	t.Parallel()
	testnats.RequireSocketQueues(t)
	logs := captureIntakeLogs(t)
	// The hand-back is what must bring the message to the standby, so the server's own redelivery
	// at the ack wait never comes inside the run (ackWaitPastTheRun).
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
	started := startHolderAndStandby(t, pool, publisher, link.URL(), natsURL, inFlight, bus.WithWriteDeadline(stalledWriteDeadline))
	holder, stopClock, holdClock, standby := started.holder, started.stopClock, started.holdClock, started.standby
	holderConn := holder.client.Connection()
	requireStalledWriteDeadline(t, holderConn)
	publishMergedPullRequest(t, publisher, inFlight)
	waitFor(t, func() bool { return holder.fetches(inFlight) == 1 }, func() string {
		return "the holder never started on the first message: " + consumerState(publisher)
	})
	publishMergedPullRequest(t, publisher, inFlight)
	// The second message has to be in the holder's hands, queued behind the first, before the stop
	// begins, or the stop has nothing to hand back onto the frozen link; the durable's count of
	// messages outstanding does not say that (stopWithAHeldHandBack).
	delivery := subscribedDelivery(holder.intake)
	waitFor(t, func() bool { return queuedBehindKeys(delivery) == 1 }, func() string {
		return fmt.Sprintf("control: %d message(s) wait behind the holder's handler, want the second message: %s", queuedBehindKeys(delivery), consumerState(publisher))
	})

	// The stop's hand-backs go out only once its drain has answered; the stop's calls wait for NATS
	// with no bound of the row's, and the hook puts the wait back as the hand-back's publish begins
	// (stopWithAHeldHandBack).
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
	// frozen closes in the hook, before the hand-back is admitted and counted, and until then
	// handBacksLanded answers an already closed channel: the row first waits for the hand-back to be
	// published (handedBack), and only then for that publish to return.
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

// connectionClosed is a reading of whether conn is closed that never blocks the wait that asks it.
// conn.IsClosed takes nats.go's connection lock, which a write to a stalled socket holds until
// something fails that write, so each read runs on a goroutine of its own, one at a time, and the
// reading takes a read's answer only once it has come: a read that has not answered is what it
// says then.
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
