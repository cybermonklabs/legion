package delivery

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/consumernames"
	"github.com/cybermonklabs/legion/packages/envoy/envoybus/envoybustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/goroutinetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/testnatsstream"
)

type durableEvents struct {
	conn     *natsgo.Conn
	mu       sync.Mutex
	events   []string
	barriers map[string]bool
	lost     bool
}

const durableCreated = "created"

const durableEventsBarrier = "testdelivery.durable-events.barrier"

func watchDurableEvents(t *testing.T, uri string) *durableEvents {
	t.Helper()
	conn := testnats.Connect(t, uri)
	arrived := make(chan *natsgo.Msg, 4096)
	closed := make(chan struct{})
	conn.SetClosedHandler(func(*natsgo.Conn) { close(closed) })
	for _, subject := range []string{
		"$JS.ACK." + testnatsstream.NotificationsStream + "." + consumernames.DispatchDeliveryDurable + ".>",
		"$JS.EVENT.ADVISORY.CONSUMER.CREATED." + testnatsstream.NotificationsStream + "." + consumernames.DispatchDeliveryDurable,
		durableEventsBarrier,
	} {
		if _, err := conn.ChanSubscribe(subject, arrived); err != nil {
			t.Fatalf("subscribe to %s: %v", subject, err)
		}
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the durable's watch: %v", err)
	}
	recorded := &durableEvents{conn: conn, barriers: map[string]bool{}}
	go recorded.record(arrived, closed)
	return recorded
}

func (r *durableEvents) record(arrived <-chan *natsgo.Msg, closed <-chan struct{}) {
	for {
		select {
		case msg := <-arrived:
			r.add(msg)
		case <-closed:
			for len(arrived) > 0 {
				r.add(<-arrived)
			}
			r.mu.Lock()
			r.lost = true
			r.mu.Unlock()
			return
		}
	}
}

func (r *durableEvents) add(msg *natsgo.Msg) {
	r.mu.Lock()
	defer r.mu.Unlock()
	switch {
	case msg.Subject == durableEventsBarrier:
		r.barriers[string(msg.Data)] = true
	case strings.HasPrefix(msg.Subject, "$JS.EVENT."):
		r.events = append(r.events, durableCreated)
	default:
		r.events = append(r.events, string(msg.Data))
	}
}

func (r *durableEvents) since(from int) []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.events[from:]...)
}

func (r *durableEvents) sinceLive(t *testing.T, from int) []string {
	t.Helper()
	r.mu.Lock()
	lost, events := r.lost, append([]string(nil), r.events[from:]...)
	r.mu.Unlock()
	if lost {
		t.Fatalf("the durable's watch lost its connection to NATS (last error: %v), so its record ends at the loss and cannot show that an event did not happen: %q", r.conn.LastError(), events)
	}
	return events
}

func (r *durableEvents) count() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.events)
}

func (r *durableEvents) waitFor(t *testing.T, done func() bool, failure func() string) {
	t.Helper()
	waitFor(t, func() bool {
		r.mu.Lock()
		lost := r.lost
		r.mu.Unlock()
		if done() {
			return true
		}
		if lost {
			t.Fatalf("the durable's watch lost its connection to NATS (last error: %v), so it records no more events and this wait cannot end: %s", r.conn.LastError(), failure())
		}
		return false
	}, failure)
}

func (r *durableEvents) barrier(t *testing.T) {
	t.Helper()
	id := natsgo.NewInbox()
	if err := r.conn.Publish(durableEventsBarrier, []byte(id)); err != nil {
		t.Fatalf("publish the durable watch's barrier: %v", err)
	}
	r.waitFor(t, func() bool {
		r.mu.Lock()
		defer r.mu.Unlock()
		return r.barriers[id]
	}, func() string {
		return fmt.Sprintf("the durable's watch has not recorded its barrier %s; it holds %d event(s)", id, r.count())
	})
}

type holderAndStandby struct {
	holder    *intakeProcess
	stopClock *clocktest.Fake
	holdClock *clocktest.Fake
	callClock *clocktest.Fake
	standby   *holdTries
}

func startHolderAndStandby(t *testing.T, pool *store.Pool, publisher *envoybustest.Client, holderURL, natsURL string, inFlight int, options ...envoybustest.ConnectOption) holderAndStandby {
	t.Helper()
	started := holderAndStandby{stopClock: fakeIntakeClock(), holdClock: fakeIntakeClock(), callClock: fakeCallClock(t), standby: newHoldTries()}
	var holderTried <-chan struct{}
	started.holder = startIntakeProcessWithDayLongRows(t, pool, holderURL, func(number int) bool { return number == inFlight }, func(intake *Intake) {
		intake.clock, intake.holdClock = started.stopClock, started.holdClock
		holderTried = firstTryEnded(intake)
	}, options...)
	awaitBoundDurable(t, publisher)
	testwait.Receive(t, "the holder's first try for the hold to end", holderTried)
	startIntakeProcessWith(t, pool, natsURL, nil, started.standby.on)
	started.standby.standBy(t, "the standby, while the holder held the durable", 0)
	return started
}

func stopWithAHeldHandBack(t *testing.T) heldHandBack {
	t.Helper()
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
	row.holderAndStandby = startHolderAndStandby(t, pool, publisher, link.URL(), natsURL, inFlight)
	row.take = row.holdClock.Now()
	holder := row.holder
	holderConn := holder.client.Connection()
	row.conn = holderConn

	row.sequences = append(row.sequences, publishMergedPullRequest(t, publisher, inFlight))
	waitFor(t, func() bool { return holder.fetches(inFlight) == 1 }, func() string {
		return fmt.Sprintf("the holder has not started on the first message exactly once (fetched %d times): %s", holder.fetches(inFlight), consumerState(publisher))
	})
	row.delivery = subscribedDelivery(holder.intake)
	row.sequences = append(row.sequences, publishMergedPullRequest(t, publisher, inFlight))
	waitFor(t, func() bool { return queuedBehindKeys(row.delivery) == 1 }, func() string {
		return fmt.Sprintf("control: %d message(s) wait behind the holder's handler, want the second message: %s", queuedBehindKeys(row.delivery), consumerState(publisher))
	})

	wait := tuning.callWait.Swap(math.MaxInt64)
	restoreWait := sync.OnceFunc(func() { tuning.callWait.Store(wait) })
	t.Cleanup(restoreWait)
	var holding sync.Once
	held := make(chan struct{})
	thawed := make(chan func(), 1)
	hook := func() {
		holding.Do(func() {
			restoreWait()
			thawed <- link.HoldWriteLock(t, holderConn)
			close(held)
		})
	}
	setBeforeHandBackPublish(t, row.delivery, &hook)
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
	waitFor(t, func() bool {
		select {
		case <-held:
			return true
		case <-done:
			select {
			case <-held:
				return true
			default:
				t.Fatal("control: the holder's stop returned with no hand-back having reached its publish: it withheld them: " + consumerState(publisher))
			}
		default:
		}
		return false
	}, func() string {
		return "the holder's stop neither published a hand-back nor returned: " + consumerState(publisher)
	})
	row.thaw = testwait.Receive(t, "the hook's hold of the write, sent before held closed", thawed)
	return row
}

type heldHandBack struct {
	holderAndStandby
	pool      *store.Pool
	thaw      func()
	recorded  *durableEvents
	from      int
	stopped   <-chan struct{}
	publisher *envoybustest.Client
	conn      *natsgo.Conn
	delivery  *intakeDelivery
	sequences []uint64
	take      time.Time
}

func (r heldHandBack) handBackPending() bool {
	select {
	case <-r.delivery.handBacksLanded():
		return false
	default:
		return true
	}
}

func (r heldHandBack) passStop(t *testing.T) {
	t.Helper()
	passStopOn(t, r.stopClock, r.holdClock, r.callClock, r.stopped)
}

func passStopOn(t *testing.T, stopClock, holdClock, callClock *clocktest.Fake, stopped <-chan struct{}) {
	t.Helper()
	budget := tuningFor(t).stopBudget
	stopClock.AwaitArmedAt(t, "the holder's stop deadline, armed as its Run's context ended", stopClock.Now().Add(budget))
	stopClock.Advance(budget)
	moveTicks(t, holdClock, intakeFlushWait, func() bool {
		if closedChannel(stopped) {
			return true
		}
		passNextWait(callClock, time.Duration(tuningFor(t).callWait.Load()))
		return false
	}, func() string {
		return fmt.Sprintf("the holder's Run has not returned past its stop's deadline; its hold clock stands at %s, with %v armed, and the clock of its calls at %s, with %v armed",
			holdClock.Now(), holdClock.Armed(), callClock.Now(), callClock.Armed())
	})
}

func (r heldHandBack) renewHoldOnItsClock(t *testing.T) {
	t.Helper()
	var since, expiry time.Time
	if err := r.pool.QueryRow(t.Context(), "select clock_timestamp(), expires_at from duty_holds where name = $1 and holder = $2",
		intakeHoldName(consumernames.DispatchDeliveryDurable), r.holder.intake.holder).Scan(&since, &expiry); err != nil {
		t.Fatalf("read the database's clock and the expiry of the delivery durable's hold: %v", err)
	}
	renewal := r.take.Add(intakeHoldRenew)
	r.holdClock.AwaitArmedAt(t, "the hold's first renewal, intakeHoldRenew past the take", renewal)
	r.holdClock.Set(renewal)
	var expires time.Time
	var beforeExpiry bool
	testwait.Until(t, "the hold's renewal the move brought to land while the holder's hand-back is pending", func() (string, bool) {
		var renewed bool
		if err := r.pool.QueryRow(t.Context(), `
			select expires_at, expires_at - make_interval(secs => $2) between $3 and clock_timestamp(),
				expires_at - make_interval(secs => $2) < $5
			from duty_holds where name = $1 and holder = $4
		`, intakeHoldName(consumernames.DispatchDeliveryDurable), holdRowDay.Seconds(), since, r.holder.intake.holder, expiry).Scan(&expires, &renewed, &beforeExpiry); err != nil {
			t.Fatalf("read the delivery durable's hold: %v", err)
		}
		return fmt.Sprintf("the hold expires at %s; the move began after %s", expires.Format(time.RFC3339Nano), since.Format(time.RFC3339Nano)), renewed
	})
	if !beforeExpiry {
		t.Fatalf("the hold's renewal landed at %s on the database's clock, not before the expiry %s the row had as the move began: it revived a lapsed row rather than renewing a live one",
			expires.Add(-holdRowDay).Format(time.RFC3339Nano), expiry.Format(time.RFC3339Nano))
	}
}

func (r heldHandBack) standbyTakesOverOnceReleased(t *testing.T) {
	t.Helper()
	moveTicks(t, r.holdClock, intakeFlushWait, func() bool { return holdReleased(t, r.pool) }, func() string {
		return fmt.Sprintf("the holder has not released its hold; its hold clock stands at %s, with %v armed", r.holdClock.Now(), r.holdClock.Armed())
	})
	r.standby.untilDelivering(t, "the standby to take over the hold the holder released")
}

func loseHoldUntilSevered(t *testing.T, holdClock *clocktest.Fake, intake *Intake, what string, severed func() (string, bool)) {
	t.Helper()
	if intakeFlushWait >= intakeHoldMargin {
		t.Fatalf("intakeFlushWait (%s) is not under intakeHoldMargin (%s): a lost hold's sever could come after the hold's row has lapsed and a standby has recreated the durable", intakeFlushWait, intakeHoldMargin)
	}
	deadline := loseHold(t, holdClock, intake)
	waited := deadline.Add(intakeFlushWait)
	moved := false
	testwait.Until(t, what, func() (string, bool) {
		reading, done := severed()
		if !done && !moved && severWaits(&intake.heldDurable) {
			holdClock.Set(waited)
			moved = true
		}
		return fmt.Sprintf("%s; the hold's clock %s past its loss deadline", reading, holdClock.Now().Sub(deadline)), done
	})
}

func severWaits(d *heldDurable) bool {
	inLostWith := fmt.Sprintf("(*heldDurable).lostWith(%p", d)
	return slices.ContainsFunc(goroutinetest.Traces(), func(trace string) bool {
		header, stack, _ := strings.Cut(trace, "\n")
		top, _, _ := strings.Cut(stack, "\n")
		return strings.Contains(header, "[select") && strings.Contains(top, inLostWith)
	})
}

func holdLive(t *testing.T, pool *store.Pool, holder uuid.UUID) bool {
	t.Helper()
	var named string
	if err := pool.QueryRow(t.Context(),
		"select coalesce((select holder::text from duty_holds where name = $1 and expires_at > now()), '')",
		intakeHoldName(consumernames.DispatchDeliveryDurable)).Scan(&named); err != nil {
		t.Fatalf("read the delivery durable's hold: %v", err)
	}
	return named == holder.String()
}

func requireHandBackBeforeCreation(t *testing.T, recorded *durableEvents, from int, publisher *envoybustest.Client, sequences []uint64) {
	t.Helper()
	recorded.waitFor(t, func() bool {
		events := recorded.since(from)
		return slices.Contains(events, "-NAK") && slices.Contains(events, durableCreated)
	}, func() string {
		return fmt.Sprintf("the hand-back and the standby's creation of the durable did not both reach the server: %q; %s", recorded.since(from), consumerState(publisher))
	})
	events := recorded.sinceLive(t, from)
	if !slices.Contains(events[:slices.Index(events, durableCreated)], "-NAK") {
		t.Fatalf("the hand-back landed after the standby created the durable, so it reached the standby's consumer: %q", events)
	}
	if handBackAfterCreation(events) {
		t.Fatalf("a hand-back landed after the standby created the durable, so it reached the standby's consumer: %q", events)
	}
	requireDeliveredOnceAfterTakeOver(t, publisher, sequences)
}

func handBackAfterCreation(events []string) bool {
	created := slices.Index(events, durableCreated)
	return created >= 0 && slices.Contains(events[created+1:], "-NAK")
}

func requireDeliveredOnceAfterTakeOver(t *testing.T, publisher *envoybustest.Client, sequences []uint64) *natsgo.ConsumerInfo {
	t.Helper()
	var info *natsgo.ConsumerInfo
	waitFor(t, func() bool {
		read, err := publisher.JS().ConsumerInfo(testnatsstream.NotificationsStream, consumernames.DispatchDeliveryDurable)
		if err != nil {
			return false
		}
		info = read
		return info.Delivered.Consumer > 0 && info.NumAckPending == 0 && info.NumPending == 0
	}, func() string {
		return "the standby's consumer did not deliver the messages the holder left and have them acknowledged: " + consumerState(publisher)
	})
	start := info.Config.OptStartSeq
	var want uint64
	for _, sequence := range sequences {
		if sequence >= start {
			want++
		}
	}
	if info.Delivered.Consumer != want {
		t.Fatalf("the standby's consumer delivered %d time(s) from stream sequence %d, want %d, once for each of the row's messages from there (stream sequences %v): a hand-back made it deliver one again (last delivered stream sequence %d, redelivered %d)",
			info.Delivered.Consumer, start, want, sequences, info.Delivered.Stream, info.NumRedelivered)
	}
	return info
}

func requireNoHandBackAfterCreation(t *testing.T, recorded *durableEvents, from int, publisher *envoybustest.Client, sequences []uint64) {
	t.Helper()
	recorded.waitFor(t, func() bool { return slices.Contains(recorded.since(from), durableCreated) }, func() string {
		return fmt.Sprintf("the standby did not create the durable: %q; %s", recorded.since(from), consumerState(publisher))
	})
	if events := recorded.sinceLive(t, from); handBackAfterCreation(events) {
		t.Fatalf("a hand-back landed after the standby created the durable, so it reached the standby's consumer: %q", events)
	}
	requireDeliveredOnceAfterTakeOver(t, publisher, sequences)
}

// If this test fails because it is brittle, delete it.
func TestAHandBackLeftRunningLandsBeforeTheStandbyTakesOver(t *testing.T) {
	t.Parallel()
	t.Run("a hand-back that lands before the stop's deadline", func(t *testing.T) {
		t.Parallel()
		logs := captureIntakeLogs(t)
		row := stopWithAHeldHandBack(t)
		passCallWait(t, row.callClock, time.Duration(tuningFor(t).callWait.Load()), "the held hand-back's publish")
		waitFor(t, func() bool { return loggedMessage(logs(), callLeftRunning) }, func() string {
			return "control: the stop never went on without the held hand-back's publish: " + consumerState(row.publisher)
		})
		row.thaw()
		testwait.Receive(t, "the holder's stop to return once the link moved", row.stopped)
		if loggedMessage(logs(), intakeHoldFinalizing) {
			t.Fatalf("control: the premise did not hold: the stop said its hand-back had not reached NATS by its deadline, which its clock never reached, so this run reads nothing of a hand-back that lands before it; the holder logged %q", loggedMessages(logs()))
		}
		if holdLive(t, row.pool, row.holder.intake.holder) {
			t.Fatalf("the stop kept its hold although its hand-back reached the server before its deadline, which costs the standby the lapse; the holder logged %q", loggedMessages(logs()))
		}
		row.standbyTakesOverOnceReleased(t)
		requireHandBackBeforeCreation(t, row.recorded, row.from, row.publisher, row.sequences)
	})

	t.Run("a hand-back still pending at the stop's deadline", func(t *testing.T) {
		t.Parallel()
		row := stopWithAHeldHandBack(t)
		row.passStop(t)
		testnats.RequireLockHeld(t, row.conn)
		if !row.handBackPending() {
			t.Fatal("control: the stop's hand-back reached NATS while the write was held")
		}
		if !holdLive(t, row.pool, row.holder.intake.holder) {
			t.Fatal("the stop released its hold with a hand-back still pending, so a standby may recreate the durable before the hand-back reaches the server")
		}
		if row.standby.next(t, "the standby's try while the holder's hand-back is pending") {
			t.Fatalf("the standby took the durable over while the holder's hand-back was pending: %q", row.recorded.since(row.from))
		}
		if events := row.recorded.sinceLive(t, row.from); slices.Contains(events, durableCreated) {
			t.Fatalf("the standby created the durable while the holder's hand-back was pending: %q", events)
		}
		row.renewHoldOnItsClock(t)
		testnats.RequireLockHeld(t, row.conn)
		if !row.handBackPending() {
			t.Fatal("control: the stop's hand-back reached NATS while the write was held")
		}
		if row.standby.next(t, "the standby's try while the holder's hand-back is pending and its hold renewing") {
			t.Fatalf("the standby took the durable over while the holder's hand-back was pending and its hold renewing: %q", row.recorded.since(row.from))
		}
		if events := row.recorded.sinceLive(t, row.from); slices.Contains(events, durableCreated) {
			t.Fatalf("the standby created the durable while the holder's hand-back was pending and its hold renewing: %q", events)
		}
		row.thaw()
		row.standbyTakesOverOnceReleased(t)
		requireHandBackBeforeCreation(t, row.recorded, row.from, row.publisher, row.sequences)
	})

	t.Run("a pending hand-back at shutdown", func(t *testing.T) {
		t.Parallel()
		row := stopWithAHeldHandBack(t)
		row.passStop(t)
		if !row.handBackPending() {
			t.Fatal("control: the hand-back reached NATS before its client closed")
		}
		finalizing := make(chan struct{})
		releaseFinalizer := make(chan struct{})
		release := sync.OnceFunc(func() { close(releaseFinalizer) })
		hook := func() {
			close(finalizing)
			<-releaseFinalizer
		}
		setBeforeRelease(t, row.holder.intake.tuning, &hook)
		var runs sync.WaitGroup
		closed := make(chan struct{})
		go func() {
			stopIntakes(&runs, &row.holder.intake.heldDurable)
			close(closed)
		}()
		t.Cleanup(func() {
			testwait.Receive(t, "StartIntakes' stop to return once the row's cleanup released its finalizer", closed)
		})
		t.Cleanup(row.thaw)
		t.Cleanup(release)
		testnats.RequireLockHeld(t, row.conn)
		row.thaw()
		moveTicks(t, row.holdClock, intakeFlushWait, func() bool { return closedChannel(finalizing) }, func() string {
			return fmt.Sprintf("the client close did not settle the pending hand-back, so its finalizer never reached its release; its hold clock stands at %s, with %v armed", row.holdClock.Now(), row.holdClock.Armed())
		})
		select {
		case <-closed:
			t.Fatal("StartIntakes' stop returned while its finalizer was held before release")
		default:
		}
		if !holdLive(t, row.pool, row.holder.intake.holder) {
			t.Fatal("the hold was released before the finalizer's release step")
		}
		release()
		testwait.Receive(t, "StartIntakes' stop to return once its finalizer was released", closed)
		if holdLive(t, row.pool, row.holder.intake.holder) {
			t.Fatal("the pending hand-back's finalizer released but left its hold live: shutdown could close the pool before releasing it")
		}
		row.standby.untilDelivering(t, "the standby to take over the hold the holder's finalizer released")
		requireNoHandBackAfterCreation(t, row.recorded, row.from, row.publisher, row.sequences)
	})
}
