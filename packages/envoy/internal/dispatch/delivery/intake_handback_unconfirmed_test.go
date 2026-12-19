package delivery

import (
	"bytes"
	"context"
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// lossWatchers is how many of durable's loss watchers still run (heldDurable.lossWatchers, raised as
// subscribe starts a watcher and lowered as the watcher returns): that intake's alone, so a row that
// counts them runs beside the others.
func lossWatchers(durable *heldDurable) int {
	return int(durable.lossWatchers.Load())
}

// Taking the durable again under one live hold leaves no loss watcher running per attempt.
//
// The intake subscribes again under the hold it holds after a create that fails, and each subscribe
// starts a loss watcher for its delivery (heldDurable.watchLoss). A watcher that ended only with the
// hold kept one goroutine and one stopped delivery per take-over for as long as the hold lasted.
// Two subtests, each counting the holder's own loss watchers still running (lossWatchers):
//   - every create refused by the grant (bus.ErrPublishDenied, which the take-over does not try
//     again): the holder takes the durable over at each of its tries and stops each delivery with
//     nothing handed back. Its tries run on a fake hold clock the row moves one durableBindInterval
//     at a time (holdTries), each try ending before the next move. After six creates under one hold,
//     which still names the holder, at most one watcher is left running: the latest attempt's, until
//     its stop.
//   - a create that succeeds (the control): the bound delivery's watcher runs, one, which shows the
//     count sees a watcher.
//
// The negative control is the watcher that waits for the hold's end alone: the refused subtest fails
// with one watcher per take-over.
func TestTakingTheDurableAgainUnderOneHoldLeavesNoLossWatcherPerAttempt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		refuse bool
	}{
		{name: "every create refused by the grant", refuse: true},
		{name: "a create that succeeds"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			seedDeliverySettings(t, ctx, pool)
			var creates atomic.Int32
			tuning := tuningFor(t)
			create := tuning.createDurable
			tuning.createDurable = func(js natsgo.JetStreamContext, config *natsgo.ConsumerConfig, opts ...natsgo.JSOpt) (*natsgo.ConsumerInfo, error) {
				creates.Add(1)
				if tc.refuse {
					return nil, fmt.Errorf("the test's grant refuses the create: %w", bus.ErrPublishDenied)
				}
				return create(js, config, opts...)
			}
			// The stream the durable is on; the holder creates no stream of its own.
			publisher := intakeTestClient(t)
			tries := newHoldTries()
			holder := startIntakeProcessWith(t, pool, testnats.URL(t), nil, tries.on)
			watchers := func() int { return lossWatchers(&holder.intake.heldDurable) }
			delivers := tries.first(t, "the holder's try for the durable as it starts")
			if !tc.refuse {
				if !delivers {
					t.Fatal("control: the holder's first try did not leave it delivering")
				}
				awaitBoundDurable(t, publisher)
				waitFor(t, func() bool { return watchers() == 1 }, func() string {
					return fmt.Sprintf("control: %d loss watchers run for the one bound delivery, want 1", watchers())
				})
				return
			}
			if delivers {
				t.Fatal("control: the holder delivers from the durable although the grant refused its create")
			}
			if creates.Load() < 1 {
				t.Fatal("control: the holder's try at its start did not try to create the durable")
			}
			hold := subscribedDelivery(holder.intake).hold
			const attempts = 6
			testwait.Until(t, fmt.Sprintf("the holder to try %d creates, one try at a time", attempts), func() (string, bool) {
				if creates.Load() >= attempts {
					return "", true
				}
				if tries.next(t, "the holder's next try for the durable") {
					t.Fatal("control: the holder delivers from the durable although the grant refused its create")
				}
				return fmt.Sprintf("the holder tried %d creates, want %d", creates.Load(), attempts), false
			})
			if subscribedDelivery(holder.intake).hold != hold || !holdLive(t, pool, holder.intake.holder) {
				t.Fatal("control: the holder's take-overs did not all run under the one hold it took first, still live")
			}
			waitFor(t, func() bool { return watchers() <= 1 }, func() string {
				return fmt.Sprintf("%d loss watchers are still running after %d take-overs under one live hold, want at most 1: each subscribe left one waiting for the hold's end",
					watchers(), creates.Load())
			})
		})
	}
}

// unconfirmedHandBack is a holder's stop whose hand-back went into the holder's socket's own kernel
// send queue on a stalled link, unconfirmed (stopWithAnUnconfirmedHandBack): stopped closes once the
// holder's Run has returned; from is the first durable event of the stop, and sequences the stream
// sequences of the row's two messages. The holder, its two clocks, fakes only the row moves
// (passStop, finalize), and the standby's tries for the hold, on a fake of its own, are the embedded
// holderAndStandby's.
type unconfirmedHandBack struct {
	holderAndStandby
	pool      *store.Pool
	relay     *testnats.StallRelay
	recorded  *durableEvents
	from      int
	publisher *bus.Client
	sequences []uint64
	stopped   <-chan struct{}
	logs      func() []map[string]any
}

// stopWithAnUnconfirmedHandBack starts a holder whose NATS client, with options, goes through a
// relay that can stall it (testnats.StallRelay), and a standby on a link of its own. The holder's
// handler holds one pull request with a second message of it waiting behind. The row stops the holder
// and, from inside the stop's hand-back of the waiting message (beforeHandBackPublish), stalls the
// relay and has the holder's connection write a 64 KiB filler, until the relay's reader has stopped:
// the relay's window is then full, so the hand-back's -NAK is written into the holder's socket's own
// kernel send queue, where nothing in user space reads it, and no flush can confirm it. It returns
// once the hand-back's publish has returned, with the stop under way.
//
// The holder's stop deadline and its flushes' bounds and waits are on its two fakes, which stand
// where the holder started until the row moves them (passStop, finalize), and the standby tries for
// the hold only where the row moves its own (holdTries). The holder's hold clock renews nothing
// meanwhile, so once the take has ended the row keeps the hold's row live on the database's clock as
// the renewals would (keepHoldRowLive), past anything it waits for. Both intakes' ack wait is past
// the run (ackWaitPastTheRun): the hand-back is what must bring the message to the standby, so the
// server's own redelivery at the ack wait never comes inside the run.
func stopWithAnUnconfirmedHandBack(t *testing.T, options ...bus.ConnectOption) unconfirmedHandBack {
	t.Helper()
	var row unconfirmedHandBack
	row.logs = captureIntakeLogs(t)
	ackWaitPastTheRun(t)
	tuning := tuningFor(t)
	pool, ctx := deliveryTestPool(t)
	row.pool = pool
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	row.relay = testnats.StartStallRelay(t, natsURL)
	row.publisher = intakeTestClient(t)
	row.recorded = watchDurableEvents(t, natsURL)

	const inFlight = 100
	row.holderAndStandby = startHolderAndStandby(t, pool, row.publisher, row.relay.URL(), natsURL, inFlight, options...)
	holder := row.holder
	holderConn := holder.client.Connection()
	row.sequences = append(row.sequences, publishMergedPullRequest(t, row.publisher, inFlight))
	waitFor(t, func() bool { return holder.fetches(inFlight) == 1 }, func() string {
		return "the holder never started on the first message: " + consumerState(row.publisher)
	})
	row.sequences = append(row.sequences, publishMergedPullRequest(t, row.publisher, inFlight))
	waitFor(t, func() bool { return queuedBehindKeys(subscribedDelivery(holder.intake)) == 1 }, func() string {
		return fmt.Sprintf("control: %d message(s) wait behind the holder's handler, want the second message: %s", queuedBehindKeys(subscribedDelivery(holder.intake)), consumerState(row.publisher))
	})

	// The stop's hand-backs go out only once its drain has answered; the stop's calls wait for NATS
	// with no bound of the row's, and the hook puts the wait back as the hand-back's publish begins
	// (stopWithAHeldHandBack).
	wait := tuning.callWait.Swap(math.MaxInt64)
	restoreWait := sync.OnceFunc(func() { tuning.callWait.Store(wait) })
	t.Cleanup(restoreWait)
	var stalling sync.Once
	filled := make(chan error, 1)
	letGo := make(chan struct{})
	release := sync.OnceFunc(func() { close(letGo) })
	t.Cleanup(release)
	hook := func() {
		stalling.Do(func() {
			restoreWait()
			row.relay.Stall()
			filled <- writeFiller(holderConn)
			<-letGo
		})
	}
	delivery := subscribedDelivery(holder.intake)
	delivery.beforeHandBackPublish.Store(&hook)
	row.from = row.recorded.count()
	stopped := make(chan struct{})
	row.stopped = stopped
	go func() {
		holder.stop()
		close(stopped)
	}()
	waitFor(t, holder.keyedRunnerStopped, func() string {
		return "the stopping holder has not stopped its keyed runner: " + consumerState(row.publisher)
	})
	holder.release()
	if err := testwait.Receive(t, "the stop's hand-back to reach its publish and the filler to be written (control)", filled); err != nil {
		t.Fatalf("control: the holder's connection did not write the filler into its socket: %v", err)
	}
	row.relay.AwaitParked(t)
	release()
	// The hook runs before the hand-back is admitted and counted, and until then handBacksLanded
	// answers an already closed channel: the row first waits for the hand-back to be published
	// (handedBack), and only then for that publish to return.
	waitFor(t, delivery.handedBack, func() string {
		return "control: the stop's hand-back was never published once the hook let it go: " + consumerState(row.publisher)
	})
	testwait.Receive(t, "the hand-back's publish to return on the stalled link (control)", delivery.handBacksLanded())
	return row
}

// passStop moves the holder's stop through what it waits for on its clocks until its Run returns
// (passStopOn).
func (row unconfirmedHandBack) passStop(t *testing.T) {
	t.Helper()
	passStopOn(t, row.stopClock, row.holdClock, row.callClock, row.stopped)
}

// finalize moves the holder's holdClock to each tick its hand-back's finalizer waits for, one
// intakeFlushWait apart (finalizeHandBacks), and to each its loss watcher's flushes wait for, until
// done reports true, through the shared wait, whose give-up prints what.
func (row unconfirmedHandBack) finalize(t *testing.T, done func() bool, what func() string) {
	t.Helper()
	moveTicks(t, row.holdClock, intakeFlushWait, done, what)
}

// closedChannel reports whether ch has closed.
func closedChannel(ch <-chan struct{}) bool {
	select {
	case <-ch:
		return true
	default:
		return false
	}
}

// holdReleased reports whether the delivery durable's hold has no row at all: its holder released
// it, which deletes the row (duty.Hold.Release), where a lapse keeps it with its token.
func holdReleased(t *testing.T, pool *store.Pool) bool {
	t.Helper()
	var gone bool
	if err := pool.QueryRow(t.Context(), "select not exists (select 1 from duty_holds where name = $1)",
		intakeHoldName(bus.DispatchDeliveryDurable)).Scan(&gone); err != nil {
		t.Fatalf("read the delivery durable's hold: %v", err)
	}
	return gone
}

// writeFiller publishes a 64 KiB filler on conn and waits until nats.go has written it into the
// socket, so a stalled relay's window fills with it.
func writeFiller(conn *natsgo.Conn) error {
	if err := conn.Publish("testdelivery.stall.filler", make([]byte, 64<<10)); err != nil {
		return err
	}
	return writtenIntoTheSocket(conn)
}

// writtenIntoTheSocket waits until nats.go has written everything conn had buffered into its
// socket. It runs in the stop's hand-back hook, where no t is at hand, so it waits through the
// shared wait's form for a helper (testwait.InHelper), under the bound every shared wait has.
func writtenIntoTheSocket(conn *natsgo.Conn) error {
	var readErr error
	waited := testwait.InHelper("writtenIntoTheSocket", "nats.go to write what it had buffered into its socket", func() bool {
		buffered, err := conn.Buffered()
		if err != nil {
			readErr = err
			return true
		}
		return buffered == 0
	})
	if readErr != nil {
		return readErr
	}
	return waited
}

// requireHandBackStillOnTheHolder fails the test when the relay read the hand-back's -NAK or holds
// it in its socket's receive queue: the bytes would have left the holder's socket, which no reset can
// withdraw, and the row would not measure the holder.
func requireHandBackStillOnTheHolder(t *testing.T, relay *testnats.StallRelay) {
	t.Helper()
	if bytes.Contains(relay.ReadByRelay(t), []byte("-NAK")) {
		t.Fatal("control: the hand-back's -NAK reached the relay before its window filled, so it left the holder's socket")
	}
}

// moveAndRequireNoLateHandBack has the standby try for the released hold until it takes the durable
// over (holdTries.untilDelivering) and waits for it to create the durable, lets the stalled link
// move, waits until the server has handled everything the stalled socket still sent, and fails the
// test when a -NAK reached the server after the creation, or when the standby's consumer delivered
// one of the row's messages more than once (requireNoHandBackAfterCreation).
func moveAndRequireNoLateHandBack(t *testing.T, row unconfirmedHandBack) {
	t.Helper()
	row.standby.untilDelivering(t, "the standby to take over the released hold")
	row.recorded.waitFor(t, func() bool { return slices.Contains(row.recorded.since(row.from), durableCreated) }, func() string {
		return fmt.Sprintf("the standby did not take over the released hold and create the durable: %q; %s", row.recorded.since(row.from), consumerState(row.publisher))
	})
	row.relay.Move()
	row.relay.AwaitEnded(t)
	row.recorded.barrier(t)
	t.Logf("events after the stop: %q", row.recorded.since(row.from))
	requireNoHandBackAfterCreation(t, row.recorded, row.from, row.publisher, row.sequences)
}

// A hand-back left unconfirmed in the holder's socket at shutdown never reaches the durable a
// standby recreates.
//
// The holder's stop hands back the message behind its handler onto a stalled link, and the -NAK's
// bytes go into the holder's socket's own kernel send queue (stopWithAnUnconfirmedHandBack): no relay
// or proxy has read them. The stop's flush gets no answer, so the stop returns with the hold renewing
// (finalizeHandBacks). StartIntakes' stop then closes the client, and the finalizer, reading the
// closed connection as settled, releases the hold. A normal close leaves the -NAK in the kernel,
// which sends it once the link moves: after the standby has recreated the durable. A socket that
// carries an unconfirmed hand-back is reset as it closes (bus.Client.MarkUnconfirmed), which discards
// it. The row requires that StartIntakes' stop returned with the hold released, and once the standby
// has created the durable and the link has moved, that the server has handled everything the stalled
// socket still sent with no -NAK after the creation. The negative control is the close before the
// mark: the -NAK arrives after the creation.
//
// The stop's deadline and the flushes' bounds and ticks pass where the row moves the holder's fakes
// (passStop, finalize). The holder's hold is not renewed meanwhile, since the row moves its hold
// clock less than intakeHoldRenew, and its row stays live on the database's clock because the row
// keeps it so as the renewals would (keepHoldRowLive), until the holder releases it.
func TestAHandBackUnconfirmedInTheSocketAtShutdownNeverReachesTheStandbysDurable(t *testing.T) {
	t.Parallel()
	row := stopWithAnUnconfirmedHandBack(t)
	row.passStop(t)
	if !loggedMessage(row.logs(), intakeHoldFinalizing) || !holdLive(t, row.pool, row.holder.intake.holder) {
		t.Fatalf("control: the stop released its hold although no flush could confirm its hand-back; logged %q", loggedMessages(row.logs()))
	}
	requireHandBackStillOnTheHolder(t, row.relay)
	var runs sync.WaitGroup
	closed := make(chan struct{})
	go func() {
		stopIntakes(&runs, &row.holder.intake.heldDurable)
		close(closed)
	}()
	row.finalize(t, func() bool { return closedChannel(closed) }, func() string {
		return fmt.Sprintf("StartIntakes' stop has not returned: the finalizer did not release the hold once the client closed; logged %q", loggedMessages(row.logs()))
	})
	if !holdReleased(t, row.pool) {
		t.Fatal("control: StartIntakes' stop returned with the hold not released")
	}
	moveAndRequireNoLateHandBack(t, row)
}

// A hand-back left in a socket nats.go gives up as stale never reaches the durable a standby
// recreates.
//
// The holder's client declares a connection whose pings go unanswered stale within seconds
// (bus.WithSilentCutDetection, as envoy-dispatch's clients do). Its stop hands back the message behind
// its handler onto a stalled link, with the -NAK's bytes in the socket's own kernel send queue
// (stopWithAnUnconfirmedHandBack). nats.go then declares that connection stale, closes its socket with
// no failed write, and reconnects through the relay on a new socket, where the finalizer's flush
// answers and the hold is released. A normal close of the old socket leaves the -NAK in its kernel,
// which sends it once the link moves, after the standby has recreated the durable; a flush on the new
// socket says nothing of it. A socket that carries an unconfirmed hand-back is reset as it closes
// (bus.Client.MarkUnconfirmed). The row requires a second connection through the relay and the hold
// released, and, once the standby has created the durable and the old link has moved, no -NAK after
// the creation. The negative control is the close before the mark: the -NAK arrives after the
// creation.
//
// The stop's deadline and the finalizer's ticks pass where the row moves the holder's fakes
// (passStop, finalize). What the row waits out is internal/bus's silent-cut detection: nats.go's
// pings, a second apart with two outstanding, which no option of the bus sets.
func TestAHandBackOnAConnectionGivenUpAsStaleNeverReachesTheStandbysDurable(t *testing.T) {
	t.Parallel()
	row := stopWithAnUnconfirmedHandBack(t, bus.WithSilentCutDetection())
	row.passStop(t)
	requireHandBackStillOnTheHolder(t, row.relay)
	row.finalize(t, func() bool { return row.relay.Accepted() >= 2 && holdReleased(t, row.pool) }, func() string {
		return fmt.Sprintf("control: the holder has not reconnected on a new socket and released its hold: %d connection(s) through the relay, hold released=%t; logged %q",
			row.relay.Accepted(), holdReleased(t, row.pool), loggedMessages(row.logs()))
	})
	moveAndRequireNoLateHandBack(t, row)
}

// A hand-back an earlier delivery under the same hold left unconfirmed keeps the hold at the stop,
// and reaches the server before the standby recreates the durable.
//
// The intake takes the durable again under the hold it holds after a create or a token write that
// fails, and after a check that finds the durable elsewhere, so a process can stop while a delivery
// before the latest still has a hand-back in the socket's kernel send queue that no flush has
// confirmed. The row's holder takes the hold and the durable by hand, through a relay it can freeze
// (testnats.StallRelay.Freeze), and its first delivery is handed one message, which its handler
// leaves unanswered. The row freezes the link, fills the relay's window, and has that delivery hand
// the message back, so the -NAK goes into the socket's own kernel send queue, where the relay has not
// read it. It stops that delivery, subscribes a second one under the same hold, which hands nothing
// back, and stops the holder under a context that has already ended. The row requires the hold still
// live once that stop has returned, then lets the link move, and requires that the -NAK reached the
// server before the standby created the durable and that the standby's consumer delivered the
// message once (requireHandBackBeforeCreation). A stop that reads only the latest delivery released
// the hold at once, leaving the -NAK to go out whenever the link moved, after a standby could have
// recreated the durable; that is the negative control, which fails the hold's check.
//
// The holder's hold, its stop's flush bound and its finalizer's and loss watcher's flush ticks run
// on its hold clock (heldDurable.holdClock), a fake the row moves one intakeFlushWait at a time
// (moveTicks) to what they arm, which renews nothing: the row keeps the hold's row live on the
// database's clock as the renewals would (keepHoldRowLive), until the holder releases it. The
// standby tries for the hold only where the row moves its own (holdTries), once the holder has
// released the hold.
func TestAHandBackAnEarlierDeliveryLeftUnconfirmedKeepsTheHoldAtTheStop(t *testing.T) {
	t.Parallel()
	logs := captureIntakeLogs(t)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	relay := testnats.StartStallRelay(t, natsURL)
	publisher := intakeTestClient(t)
	recorded := watchDurableEvents(t, natsURL)
	client, err := bus.Connect([]string{relay.URL()}, bus.WithName(intakeConnectionName))
	if err != nil {
		t.Fatalf("connect the holder through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	handed := make(chan *natsgo.Msg, 1)
	durable := newHeldDurable(tuningFor(t), client, deliveryTestLeases(t, pool), deliveryConsumerConfig, intakeKeyWithoutWindow,
		func(_ *intakeDelivery, message intakeMessage) {
			select {
			case handed <- message.msg:
			default:
			}
		})
	holdClock := fakeIntakeClock()
	durable.holdClock = holdClock
	if durable.takeHold(ctx); !durable.holds() {
		t.Fatal("control: the holder did not take the delivery durable's hold")
	}
	keepHoldRowLive(t, pool, durable.holder)
	first := durable.config(durable.tuning)
	if _, err := durable.subscribe(first.DeliverSubject); err != nil {
		t.Fatalf("subscribe the holder's first delivery at %s: %v", first.DeliverSubject, err)
	}
	if _, err := publisher.JS().AddConsumer(bus.Stream, &first); err != nil {
		t.Fatalf("create the delivery durable: %v", err)
	}
	token := intakeHoldToken{subject: first.DeliverSubject}
	if err := durable.hold.SetToken(ctx, token.String()); err != nil {
		t.Fatalf("record the holder's deliver subject: %v", err)
	}
	durable.recorded, durable.subject = token, first.DeliverSubject
	earlier := delivering(&durable)
	// Run in reverse: the link moves and the holder stops before its finalizer is waited for, which
	// then confirms its hand-back and releases the hold, its flushes a tick apart on the hold clock.
	t.Cleanup(func() {
		finalized := make(chan struct{})
		go func() {
			defer close(finalized)
			durable.waitFinalizers()
		}()
		moveTicks(t, holdClock, intakeFlushWait, func() bool { return closedChannel(finalized) }, func() string {
			return fmt.Sprintf("the holder's hand-back finalizer did not return once the link moved; logged %q", loggedMessages(logs()))
		})
	})
	t.Cleanup(func() {
		relay.Move()
		durable.stop(cancelled())
	})

	standby := newHoldTries()
	startIntakeProcessWith(t, pool, natsURL, nil, standby.on)
	standby.standBy(t, "the standby, while the holder held the durable", 0)
	from := recorded.count()
	sequences := []uint64{publishMergedPullRequest(t, publisher, 100)}
	msg := testwait.Receive(t, "the holder's first delivery to be handed the message (control)", handed)

	relay.Freeze()
	holderConn := client.Connection()
	if err := writeFiller(holderConn); err != nil {
		t.Fatalf("control: the holder's connection did not write the filler into its socket: %v", err)
	}
	relay.AwaitParked(t)
	earlier.handBack(msg)
	testwait.Receive(t, "the first delivery's hand-back to return on the frozen link (control)", earlier.handBacksLanded())
	if !earlier.handedBack() {
		t.Fatalf("control: the first delivery withheld its hand-back; logged %q", loggedMessages(logs()))
	}
	if err := writtenIntoTheSocket(holderConn); err != nil {
		t.Fatalf("control: nats.go did not write the hand-back into the socket: %v", err)
	}
	requireHandBackStillOnTheHolder(t, relay)

	durable.StopDelivering(cancelled())
	second := durable.config(durable.tuning)
	if _, err := durable.subscribe(second.DeliverSubject); err != nil {
		t.Fatalf("subscribe the holder's second delivery at %s: %v", second.DeliverSubject, err)
	}
	if latest := delivering(&durable); latest == earlier || latest.hold != earlier.hold || latest.handedBack() {
		t.Fatal("control: the holder's second delivery is not a new one under the same hold that handed nothing back")
	}
	stopped := make(chan struct{})
	go func() {
		durable.stop(cancelled())
		close(stopped)
	}()
	// The stop's flush of the frozen link gets no answer, so it ends at its bound on the hold clock
	// (flushHandBacks), which the row moves past.
	moveTicks(t, holdClock, intakeFlushWait, func() bool { return closedChannel(stopped) }, func() string {
		return fmt.Sprintf("the holder's stop did not return once its flush's bound passed; its hold clock stands at %s, with %v armed", holdClock.Now(), holdClock.Armed())
	})
	if !holdLive(t, pool, durable.holder) {
		t.Fatalf("the stop released its hold while the earlier delivery's hand-back was unconfirmed in the socket's send queue, so a standby can recreate the durable before the link moves and sends it; events %q", recorded.since(from))
	}
	relay.Move()
	// The finalizer releases the hold once a flush confirms the hand-back reached the server, its
	// flushes a tick apart on the hold clock (finalizeHandBacks); the standby then takes the
	// durable over at a try the row brings.
	moveTicks(t, holdClock, intakeFlushWait, func() bool { return !holdLive(t, pool, durable.holder) }, func() string {
		return fmt.Sprintf("the holder kept its hold once the link moved: its finalizer never confirmed the hand-back; logged %q", loggedMessages(logs()))
	})
	standby.untilDelivering(t, "the standby to take over the released hold")
	requireHandBackBeforeCreation(t, recorded, from, publisher, sequences)
}

// delivering is the latest delivery durable subscribed (heldDurable.delivering), read under its lock.
func delivering(durable *heldDurable) *intakeDelivery {
	durable.mu.Lock()
	defer durable.mu.Unlock()
	return durable.delivering
}

// A hand-back an earlier delivery has admitted keeps the hold at the stop before its publish begins.
//
// The stop's release waits for the latest delivery's own hand-backs, and for an earlier delivery
// under the same hold it reads only the connection's marks (bus.Client.ConfirmMarked). A
// subscription callback the earlier delivery's unsubscribe went on without can be
// admitted for a hand-back just before that delivery's seal (admitHandBack). When the connection was
// marked only after the admission, outside the delivery's lock, a callback descheduled between the
// two let a later stop read no mark and release the hold, and its -NAK was written after the release.
//
// The row's holder takes the hold and the durable by hand, with a callback that holds the one message
// in its keying. The first delivery's stop begins and waits for its drain, which the held callback
// keeps from ending. The callback is then let go: its message's key has stopped, so it hands the
// message back, and the row holds that hand-back once it is admitted (afterHandBackAdmitted), before
// its publish. The row ends the stop's context, so the first delivery unsubscribes and seals with the
// hand-back counted, subscribes a second delivery under the same hold, which hands nothing back, and
// stops the holder under a context that has already ended. It requires the hold still live once that
// stop has returned. It then lets the hand-back go on, and requires that the -NAK reached the server
// before the standby created the durable and that the standby's consumer delivered the message once
// (requireHandBackBeforeCreation). The negative control is the mark made after the admission, with
// this hook between the two: the stop releases the hold, and the row fails at the hold's check.
//
// The stop's drain and its connected read wait for NATS with no bound (callWait, which the tests'
// tuning holds at no bound: tuningFor), so a loaded machine cannot have the stop withhold the
// hand-back. The holder's finalizer flushes once each intakeFlushWait tick of its hold clock, a fake
// the row moves (finalizeHandBacks), which renews nothing, so the row keeps the hold's row live on
// the database's clock as the renewals would (keepHoldRowLive), until the holder releases it; and the
// standby tries for the released hold only where the row moves its own (holdTries).
func TestAnEarlierDeliverysHandBackAdmittedBeforeItsPublishKeepsTheHoldAtTheStop(t *testing.T) {
	t.Parallel()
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
	durable := newHeldDurable(tuning, client, deliveryTestLeases(t, pool), deliveryConsumerConfig,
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
	keepHoldRowLive(t, pool, durable.holder)
	first := durable.config(durable.tuning)
	if _, err := durable.subscribe(first.DeliverSubject); err != nil {
		t.Fatalf("subscribe the holder's first delivery at %s: %v", first.DeliverSubject, err)
	}
	if _, err := client.JS().AddConsumer(bus.Stream, &first); err != nil {
		t.Fatalf("create the delivery durable: %v", err)
	}
	token := intakeHoldToken{subject: first.DeliverSubject}
	if err := durable.hold.SetToken(ctx, token.String()); err != nil {
		t.Fatalf("record the holder's deliver subject: %v", err)
	}
	durable.recorded, durable.subject = token, first.DeliverSubject
	earlier := delivering(&durable)
	// Registered before the hand-back's release, so that release runs first: a finalizer waits for
	// the hand-back to land, and then flushes at its hold clock's ticks, which the cleanup moves.
	t.Cleanup(func() {
		finalized := make(chan struct{})
		go func() {
			durable.waitFinalizers()
			close(finalized)
		}()
		moveTicks(t, holdClock, intakeFlushWait, func() bool { return closedChannel(finalized) }, func() string {
			return "the holder's finalizer has not released its hold at the row's end"
		})
	})
	t.Cleanup(func() { durable.stop(cancelled()) })

	tries := newHoldTries()
	standby := startIntakeProcessWith(t, pool, natsURL, func(int) bool { return true }, tries.on)
	tries.standBy(t, "the standby, while the holder held the durable", 0)
	from := recorded.count()
	sequences := []uint64{publishMergedPullRequest(t, client, number)}
	testwait.Receive(t, "the first delivery's callback to begin keying the message (control)", keying)

	admitted := make(chan struct{})
	var reached sync.Once
	letPublishGo := make(chan struct{})
	releasePublish := sync.OnceFunc(func() { close(letPublishGo) })
	t.Cleanup(releasePublish)
	hook := func() {
		reached.Do(func() { close(admitted) })
		<-letPublishGo
	}
	earlier.afterHandBackAdmitted.Store(&hook)

	// The stop's hand-back goes out only once its drain has answered, and only while its connected
	// read answers: each of the stop's calls waits for NATS with no bound, the tests' tuning's
	// callWait (tuningFor).
	stopping, endStop := context.WithCancel(context.Background())
	defer endStop()
	firstStopped := make(chan struct{})
	go func() {
		durable.StopDelivering(stopping)
		close(firstStopped)
	}()
	waitFor(t, func() bool { return stopReleased(earlier) }, func() string {
		return "control: the first delivery's stop has not reached its wait for the drain to end"
	})
	releaseKeying()
	waitFor(t, func() bool { return closedChannel(admitted) }, func() string {
		return fmt.Sprintf("control: the callback's hand-back has not been admitted: the rule withheld it; logged %q", loggedMessages(logs()))
	})
	endStop()
	testwait.Receive(t, "the first delivery's stop to return once its context ended", firstStopped)
	if closedChannel(earlier.handBacksLanded()) {
		t.Fatal("control: the first delivery's stop returned with no hand-back counted")
	}

	second := durable.config(durable.tuning)
	if _, err := durable.subscribe(second.DeliverSubject); err != nil {
		t.Fatalf("subscribe the holder's second delivery at %s: %v", second.DeliverSubject, err)
	}
	if latest := delivering(&durable); latest == earlier || latest.hold != earlier.hold || latest.handedBack() {
		t.Fatal("control: the holder's second delivery is not a new one under the same hold that handed nothing back")
	}
	stopped := make(chan struct{})
	go func() {
		durable.stop(cancelled())
		close(stopped)
	}()
	moveTicks(t, holdClock, intakeFlushWait, func() bool { return closedChannel(stopped) }, func() string {
		return fmt.Sprintf("the holder's stop has not returned; its hold clock stands at %s, with %v armed", holdClock.Now(), holdClock.Armed())
	})
	if !holdLive(t, pool, durable.holder) {
		t.Fatalf("the stop released its hold while the earlier delivery's admitted hand-back had not been published, so its -NAK goes out after a standby can recreate the durable; events %q", recorded.since(from))
	}
	releasePublish()
	moveTicks(t, holdClock, intakeFlushWait, func() bool { return holdReleased(t, pool) }, func() string {
		return fmt.Sprintf("the holder's finalizer has not released its hold once the hand-back went on; logged %q", loggedMessages(logs()))
	})
	tries.untilDelivering(t, "the standby to take over the hold the holder released")
	waitFor(t, func() bool { return standby.fetches(number) >= 1 }, func() string {
		return fmt.Sprintf("the standby has not started the message the holder left: %s; events %q", consumerState(client), recorded.since(from))
	})
	standby.release()
	requireHandBackBeforeCreation(t, recorded, from, client, sequences)
}

// A release at the stop is no loss to an earlier delivery whose loss watcher is still confirming its
// hand-back.
//
// A stop that handed nothing back releases the hold only once a flush answers or its connection
// has closed (heldDurable.handBacksReached), and the release closes the hold's Lost as a loss
// does. An earlier delivery under the same hold, sealed with a hand-back, keeps its loss watcher
// until bus.Client.ConfirmMarked answers true or Lost closes (heldDurable.watchLoss). A release
// marked settled only for the latest delivery leaves that watcher reading the release as a loss,
// which can sever the connection (lostWith).
//
// The row's holder takes the hold and the durable by hand, through a relay it can freeze
// (testnats.StallRelay.Freeze). Its first delivery hands its one message back, with a delay that
// keeps the server from delivering it again during the row (handBackOwn). The row holds that
// hand-back once it is admitted (afterHandBackAdmitted) and stops the first delivery, which seals
// with the hand-back counted. It then takes the first delivery's lock and lets the publish go:
// nats.go takes the -NAK, and the publish records it as written on the connection's mark, then waits
// for that lock to stop counting it (publishHandBack). So a flush on the moving link confirms the
// mark, and the connection carries nothing unconfirmed, while the first delivery's watcher, which
// reads whether the hand-back has landed under that lock, has sent no flush. The row freezes the
// link and fills the relay's window, so no flush answers, subscribes a second delivery under the
// same hold, which hands nothing back, and stops the holder under a context that has already ended.
// It requires the hold still live once that stop has returned, since no flush could confirm that
// what the stop sent reached the server, and the first delivery's watcher still running. It lets
// the link move, and requires that a flush of the stop's finalizer answered
// (intakeTuning.beforeRelease) and that the hold was then released. It freezes the link again and
// lets the first delivery's lock go, so the hand-back lands and the watcher's flush meets the frozen
// link, and once both deliveries' watchers have ended, it requires that none severed the connection.
//
// The negative controls: a stop that releases at once, with no flush, when the connection carries
// nothing unconfirmed releases the hold on the frozen link, and the row fails at the hold's check
// after the stop; a release marked settled only for the latest delivery leaves the first delivery's
// watcher reading the release as a loss, and with nothing confirming its hand-back within
// intakeFlushWait it severs, so the row fails naming the severed connection.
func TestAReleaseAtTheStopSeversNothingForAnEarlierDeliveryStillConfirmingItsHandBack(t *testing.T) {
	t.Parallel()
	logs := captureIntakeLogs(t)
	pool, ctx := deliveryTestPool(t)
	seedDeliverySettings(t, ctx, pool)
	natsURL := testnats.URL(t)
	relay := testnats.StartStallRelay(t, natsURL)
	publisher := intakeTestClient(t)
	client, err := bus.Connect([]string{relay.URL()}, bus.WithName(intakeConnectionName))
	if err != nil {
		t.Fatalf("connect the holder through the relay: %v", err)
	}
	t.Cleanup(client.Close)
	handed := make(chan *natsgo.Msg, 1)
	durable := newHeldDurable(tuningFor(t), client, deliveryTestLeases(t, pool), deliveryConsumerConfig, intakeKeyWithoutWindow,
		func(_ *intakeDelivery, message intakeMessage) {
			select {
			case handed <- message.msg:
			default:
			}
		})
	watchers := func() int { return lossWatchers(&durable) }
	if durable.takeHold(ctx); !durable.holds() {
		t.Fatal("control: the holder did not take the delivery durable's hold")
	}
	first := durable.config(durable.tuning)
	if _, err := durable.subscribe(first.DeliverSubject); err != nil {
		t.Fatalf("subscribe the holder's first delivery at %s: %v", first.DeliverSubject, err)
	}
	if _, err := publisher.JS().AddConsumer(bus.Stream, &first); err != nil {
		t.Fatalf("create the delivery durable: %v", err)
	}
	token := intakeHoldToken{subject: first.DeliverSubject}
	if err := durable.hold.SetToken(ctx, token.String()); err != nil {
		t.Fatalf("record the holder's deliver subject: %v", err)
	}
	durable.recorded, durable.subject = token, first.DeliverSubject
	earlier := delivering(&durable)
	// Run in reverse: the link moves and the holder stops before its finalizer is waited for.
	t.Cleanup(durable.waitFinalizers)
	t.Cleanup(func() {
		relay.Move()
		durable.stop(cancelled())
	})

	publishMergedPullRequest(t, publisher, 100)
	msg := testwait.Receive(t, "the holder's first delivery to be handed the message (control)", handed)
	admitted := make(chan struct{})
	var reached sync.Once
	letPublishGo := make(chan struct{})
	releasePublish := sync.OnceFunc(func() { close(letPublishGo) })
	t.Cleanup(releasePublish)
	hook := func() {
		reached.Do(func() { close(admitted) })
		<-letPublishGo
	}
	earlier.afterHandBackAdmitted.Store(&hook)
	go earlier.handBackOwn(msg, time.Hour)
	testwait.Receive(t, "the first delivery's hand-back to be admitted (control)", admitted)
	durable.StopDelivering(cancelled())

	// Held until the link has frozen again after the release. The hand-back's publish records its
	// write on the connection's mark before it takes this lock to stop counting the hand-back
	// (publishHandBack), so a flush can confirm the mark while the first delivery's watcher, which
	// reads whether the hand-back has landed under this lock, sends no flush (confirmHandBacks).
	earlier.mu.Lock()
	unlockEarlier := sync.OnceFunc(earlier.mu.Unlock)
	t.Cleanup(unlockEarlier)
	releasePublish()
	waitFor(t, func() bool { return durable.handBacksSettled(client) }, func() string {
		return "control: no flush on the moving link confirmed the first delivery's hand-back once nats.go took it"
	})
	if !earlier.sealed || earlier.publishing != 1 || client.CarriesUnconfirmed() {
		t.Fatalf("control: the first delivery is not sealed with its hand-back still counted as landing (sealed %v, publishing %d), or the connection carries a mark no flush confirmed (%v)",
			earlier.sealed, earlier.publishing, client.CarriesUnconfirmed())
	}

	relay.Freeze()
	holderConn := client.Connection()
	if err := writeFiller(holderConn); err != nil {
		t.Fatalf("control: the holder's connection did not write the filler into its socket: %v", err)
	}
	relay.AwaitParked(t)
	second := durable.config(durable.tuning)
	if _, err := durable.subscribe(second.DeliverSubject); err != nil {
		t.Fatalf("subscribe the holder's second delivery at %s: %v", second.DeliverSubject, err)
	}
	if latest := delivering(&durable); latest == earlier || latest.hold != earlier.hold || latest.handedBack() {
		t.Fatal("control: the holder's second delivery is not a new one under the same hold that handed nothing back")
	}
	waitFor(t, func() bool { return watchers() == 2 }, func() string {
		return fmt.Sprintf("control: %d loss watchers run, want 2: the first delivery's, waiting for its hand-back to land, and the second's", watchers())
	})
	testwait.Returns(t, "the holder's stop to return", func() { durable.stop(cancelled()) })
	if !holdLive(t, pool, durable.holder) {
		t.Fatalf("the stop released its hold on a frozen link, where no flush could confirm that its acknowledgements reached the server; logged %q", loggedMessages(logs()))
	}
	waitFor(t, func() bool { return watchers() == 1 }, func() string {
		return fmt.Sprintf("control: %d loss watchers run once the stop returned, want 1: the first delivery's, still waiting for its hand-back to land", watchers())
	})

	answered := make(chan struct{})
	answer := sync.OnceFunc(func() { close(answered) })
	durable.tuning.beforeRelease.Store(&answer)
	relay.Move()
	testwait.Receive(t, "a flush of the stop's finalizer to answer once the link moves", answered)
	waitFor(t, func() bool { return !holdLive(t, pool, durable.holder) }, func() string {
		return fmt.Sprintf("the stop's finalizer did not release the hold once its flush answered; logged %q", loggedMessages(logs()))
	})

	relay.Freeze()
	if err := writeFiller(holderConn); err != nil {
		t.Fatalf("control: the holder's connection did not write the second filler into its socket: %v", err)
	}
	relay.AwaitParked(t)
	unlockEarlier()
	waitFor(t, func() bool { return watchers() == 0 }, func() string {
		return fmt.Sprintf("%d loss watchers still run after the first delivery's hand-back landed", watchers())
	})
	if loggedMessage(logs(), intakeHandBacksSevered) || holderConn.IsClosed() {
		t.Fatalf("the stop released its hold with every hand-back confirmed, and the earlier delivery's loss watcher read the release as a loss and severed the connection (status %v); logged %q",
			holderConn.Status(), loggedMessages(logs()))
	}
}

// A lost hold severs the fresh generation's own connection that carries its unconfirmed hand-back,
// and the hand-back never reaches the durable the next holder delivers from.
//
// In the fresh mode each generation delivers on a connection of its own (subscribeOn), and while its
// take-over is under way the intake's (heldDurable.nats) is another one, nil before the first
// take-over. A take-over cut off between its candidate's create and the record's publish leaves that
// candidate to the next holder, which adopts it and delivers from it under that same name
// (consumernames.Names, heldDurable.adopt): the consumer a late hand-back of the cut-off holder names.
// The row's holder takes the hold by hand and runs its first take-over, with every connection of its
// generations through a relay it can freeze (testnats.StallRelay.Freeze), and holds the take-over
// once the candidate's create has answered (stepCreated). The candidate's delivery is handed one
// message, which its handler leaves unanswered. The row freezes the link, fills the relay's window,
// and has that delivery hand the message back, so the -NAK goes into the socket's own kernel send
// queue. It then refuses the holder's every database statement, so its hold is lost, and requires
// that the loss severs the candidate's connection; it lets the take-over go, which stops there, and
// requires that the next holder delivers from the candidate it adopted. Then it lets the link move,
// waits until the server has handled everything the relay forwarded, and requires that the server
// was sent no -NAK on the candidate (ackWatch), a watch whose control is a -NAK the admin sends. The
// negative control is the loss watcher that confirms and severs on heldDurable.nats, as before the
// fresh mode: it reads that nil client, and the test binary panics.
func TestALostHoldSeversTheFreshGenerationsOwnConnectionSoItsHandBackNeverReachesTheNextHolder(t *testing.T) {
	t.Parallel()
	logs := captureIntakeLogs(t)
	kind := durableKinds[0]
	hub, pool := freshRig(t, 0)
	acks := watchAcks(t, hub)
	relay := testnats.StartStallRelay(t, hub.url)
	reader, err := hub.connect(intakeConnectionName)
	if err != nil {
		t.Fatalf("connect the holder's intake: %v", err)
	}
	t.Cleanup(reader.Close)
	handed := make(chan *natsgo.Msg, 1)
	leases := &cuttableLeases{pool: deliveryTestLeases(t, pool)}
	key := func(*natsgo.Msg) (string, *contracts.Envelope, bool) { return "all", nil, true }
	durable := newHeldDurable(tuningFor(t), reader, leases, kind.config, key, func(_ *intakeDelivery, message intakeMessage) {
		select {
		case handed <- message.msg:
		default:
		}
	})
	records := &cuttableStore{inner: dispatchRecords(t, pool)}
	if err := durable.nameFreshly(records, func(name string) (*bus.Client, error) {
		return hub.connectTo([]string{relay.URL()}, name)
	}, nil); err != nil {
		t.Fatalf("name %s freshly: %v", kind.logical, err)
	}
	type createdCandidate struct {
		name     string
		client   *bus.Client
		delivery *intakeDelivery
	}
	created := make(chan createdCandidate, 1)
	var reached sync.Once
	letGo := make(chan struct{})
	release := sync.OnceFunc(func() { close(letGo) })
	durable.freshHook = func(point, name string) error {
		if point != stepCreated {
			return nil
		}
		reached.Do(func() {
			candidate := durable.fresh.candidates[name]
			created <- createdCandidate{name: name, client: candidate.client, delivery: candidate.delivery}
		})
		<-letGo
		return errKilled
	}
	if durable.takeHold(t.Context()); !durable.holds() {
		t.Fatal("control: the holder did not take the durable's hold")
	}
	tookOver := make(chan struct{})
	go func() {
		defer close(tookOver)
		durable.takeOverFresh(context.Background())
	}()
	// Run in reverse: the take-over is let go and has returned, and the link moves, before the
	// holder stops and its finalizer is waited for.
	t.Cleanup(durable.waitFinalizers)
	t.Cleanup(func() {
		release()
		<-tookOver
		relay.Move()
		durable.stop(cancelled())
	})
	next := startDurableProcess(t, hub, pool, kind, freshNames)

	var candidate createdCandidate
	select {
	case candidate = <-created:
	case <-time.After(60 * time.Second):
		t.Fatalf("control: the holder's take-over never created its candidate; logged %q", loggedMessages(logs()))
	}
	if durable.nats != nil || candidate.delivery == nil || candidate.delivery.nats != candidate.client {
		t.Fatal("control: the candidate does not deliver on a connection of its own while the intake holds none")
	}
	sequences := hub.publish(t, kind, 1)
	var msg *natsgo.Msg
	select {
	case msg = <-handed:
	case <-time.After(30 * time.Second):
		t.Fatalf("control: the candidate's delivery was not handed the message at %d", sequences[0])
	}

	relay.Freeze()
	holderConn := candidate.client.Connection()
	if err := writeFiller(holderConn); err != nil {
		t.Fatalf("control: the candidate's connection did not write the filler into its socket: %v", err)
	}
	relay.AwaitParked(t)
	candidate.delivery.handBack(msg)
	select {
	case <-candidate.delivery.handBacksLanded():
	case <-time.After(30 * time.Second):
		t.Fatal("control: the candidate's hand-back did not return within 30 s on the frozen link")
	}
	if !candidate.delivery.handedBack() {
		t.Fatalf("control: the candidate's delivery withheld its hand-back; logged %q", loggedMessages(logs()))
	}
	if err := writtenIntoTheSocket(holderConn); err != nil {
		t.Fatalf("control: nats.go did not write the hand-back into the socket: %v", err)
	}
	requireHandBackStillOnTheHolder(t, relay)

	leases.cut.Store(true)
	records.cut.Store(true)
	waitFor(t, func() bool { return loggedMessage(logs(), intakeHandBacksSevered) && holderConn.IsClosed() }, func() string {
		return fmt.Sprintf("the holder's hold was lost with the candidate's hand-back unconfirmed, and the candidate's connection is not severed (status %v); logged %q",
			holderConn.Status(), loggedMessages(logs()))
	})
	release()
	select {
	case <-tookOver:
	case <-time.After(30 * time.Second):
		t.Fatal("the holder's take-over did not return within 30 s of its stop at the create")
	}
	if current := awaitDelivering(t, hub, pool, kind.logical); current != candidate.name {
		t.Fatalf("control: the next holder delivers from %s, not from the candidate %s it adopts, which the -NAK names", current, candidate.name)
	}
	relay.Move()
	relay.AwaitEnded(t)
	if naks := acks.handBacksTo(t, candidate.name); naks != 0 {
		t.Fatalf("%d -NAK(s) of the candidate's reached the server after its hold was lost, on the consumer the next holder delivers from (handed the message %d time(s)); logged %q",
			naks, next.times(sequences[0]), loggedMessages(logs()))
	}
	// Control: the watch reads a -NAK the admin sends now, so its empty answer above is no blind spot.
	if err := acks.conn.Publish(ackSubject(ackWatchControl)+".1.1.1.1.0", []byte("-NAK")); err != nil {
		t.Fatalf("control: publish a -NAK for the watch: %v", err)
	}
	if naks := acks.handBacksTo(t, ackWatchControl); naks != 1 {
		t.Fatalf("control: the watch read %d of the -NAK the admin sent, want 1", naks)
	}
}

// ackWatch records, on the admin's connection to a fresh hub, every answer the server is sent to a
// consumer of the stream ($JS.ACK...), in the order the server sent them, on one channel that also
// takes the watch's own barrier messages (handBacksTo).
type ackWatch struct {
	conn    *natsgo.Conn
	arrived chan *natsgo.Msg
}

// ackWatchBarrier is the subject of the watch's barrier messages, and ackWatchControl the consumer
// its control -NAK names, which the stream has none of.
const (
	ackWatchBarrier = "testdelivery.ack-watch.barrier"
	ackWatchControl = "ack-watch-control"
)

// ackSubject is the prefix of the answers to consumer.
func ackSubject(consumer string) string { return "$JS.ACK." + bus.Stream + "." + consumer }

// watchAcks starts the watch on hub until the test ends.
func watchAcks(t *testing.T, hub *freshHub) *ackWatch {
	t.Helper()
	conn, _ := hub.admin(t)
	watch := &ackWatch{conn: conn, arrived: make(chan *natsgo.Msg, 4096)}
	for _, subject := range []string{"$JS.ACK." + bus.Stream + ".>", ackWatchBarrier} {
		if _, err := conn.ChanSubscribe(subject, watch.arrived); err != nil {
			t.Fatalf("subscribe to %s: %v", subject, err)
		}
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the answers' watch: %v", err)
	}
	return watch
}

// handBacksTo counts the -NAKs to consumer the watch read since the last call, up to a barrier of
// its own: the server sends the watch each answer as it handles the publish, and handles the
// barrier after, so the count holds every -NAK it had handled when the call began.
func (w *ackWatch) handBacksTo(t *testing.T, consumer string) int {
	t.Helper()
	id := natsgo.NewInbox()
	if err := w.conn.Publish(ackWatchBarrier, []byte(id)); err != nil {
		t.Fatalf("publish the answers' watch's barrier: %v", err)
	}
	naks := 0
	for {
		select {
		case msg := <-w.arrived:
			switch {
			case msg.Subject == ackWatchBarrier && string(msg.Data) == id:
				return naks
			case strings.HasPrefix(msg.Subject, ackSubject(consumer)+".") && bytes.HasPrefix(msg.Data, []byte("-NAK")):
				naks++
			}
		case <-time.After(30 * time.Second):
			t.Fatal("the answers' watch did not read its barrier within 30 s")
		}
	}
}
