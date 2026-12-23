package outbox

import (
	"cmp"
	"context"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	publisherHold = "dispatch-outbox"
	// eventsChannel is the channel migration 0107's trigger notifies once per statement that
	// inserts events, whichever process committed it.
	eventsChannel = "dispatch_events"
	// intentsChannel is the channel delivery_intents' insert trigger notifies once per statement
	// that inserts delivery intents, waking the holder for intents committed with no new event
	// (a Retry, an adoption).
	intentsChannel = "dispatch_delivery_intents"
	// natsLossGrace is how long the holder's NATS connection may stay down before the holder gives
	// the hold up, so that a process whose NATS works can publish instead.
	natsLossGrace = 3 * time.Second
	// probeTimeout bounds the flush that tells a connection that is gone or silent from one whose
	// server still answers: after a batch's sends failed for the connection (scanBatch), after the
	// handover behind a keep failed (handOverKept), before a holder that gave the hold up for NATS
	// lost tries it again (answering), and in the expiry pass (watchExpiryPass;
	// passKeptExpiriesWhileNATSAnswers holds how soon a silence there gives the hold up). It is
	// also the bound of each read the outbox makes through Deps.KeptLanes (boundedKeptLanes), so a
	// read a silence holds gives up probeTimeout after it began.
	probeTimeout = 2 * time.Second
	// holdRetry is how long a standby waits to try the hold again after the database failed to
	// answer the take or the read of the current hold's lapse, or after a probe of its own NATS
	// connection went unanswered (answering).
	holdRetry = time.Second
	// concurrentBatches is how many batches a holder runs side by side (scan). A batch waits for
	// every answer of its sends, and a role forward waits roleForwardAckTimeout for the stream's
	// acknowledgement, which may never come, so one batch at a time would hold every other
	// owner's events back for that whole wait. Four lets a wake and a released owner start work
	// while a batch waits, and keeps the statements of the batches in flight, which run one at a
	// time (lanes), from queueing deeply on the outbox pool's two connections.
	concurrentBatches = 4
)

// publisherHoldOptions are the publisher hold's parameters: it lasts 6 s on the database's clock
// after each renewal, is renewed every 1 s, and reports itself lost 2 s before it lapses, so a
// process that is killed is replaced by a standby within 6 s of its last renewal.
//
// Renew is 1 s, not 2 s, because the window a renewal has is TTL - Margin, 4 s from the last
// confirmed renewal, and each renewal's own wait for an answer is bounded at Renew. At 2 s the
// window holds one usable attempt - the ticks fall at 2 s and 4 s, and the tick at 4 s is the
// deadline itself - so one statement that does not answer within 2 s costs a hold whose row is
// still live. At 1 s it holds three, at 1 s, 2 s and 3 s, and each abandons an unanswered
// statement after 1 s rather than 2 s.
//
// What that buys, measured (dispatch://INFRA-1568, 2026-11-07, with a fake Holds that answers at
// once outside one stall and makes every statement issued inside it wait the stall out, swept
// over stalls of 0.5 s to 4 s in steps of 250 ms and over offsets of the stall from the last
// confirmed renewal of 0 to one Renew in four steps): at Renew 2 s the hold survives a stall of
// 1.75 s from every offset and 3.25 s from the best one; at Renew 1 s, 2.75 s from every offset
// and 3.5 s from the best one. It costs one renewal statement a second per process instead of one
// every two seconds, on the outbox's own two-connection pool, and, during a stall, one connection
// of that pool per renewal abandoned at its timeout: pgx cancels a statement by setting a deadline
// on its connection, which fails the read in flight and closes it (its default
// BuildContextWatcherHandler, which nothing here overrides), so a 3 s stall now costs up to three
// re-dials there instead of one. That is cheap against the take-over the shorter timeout buys
// back.
//
// It is not what makes a stalled holder keep the hold: the job this was measured from stalled for
// about 3.1 s (run 42346322118, attempt 1), which neither setting survives from every offset. A
// holder whose renewal is late must stop at its deadline, and the row it still holds keeps every
// standby out until its release deletes the row, or for Margin after the deadline when that
// release cannot reach the database first. That gap is the product's, and the two-process row
// holds it to the take-over bound rather than to nothing.
var publisherHoldOptions = duty.HoldOptions{TTL: 6 * time.Second, Renew: time.Second, Margin: 2 * time.Second}

type timerClock interface {
	NewTimer(time.Duration) clock.Timer
	WithTimeout(context.Context, time.Duration) (context.Context, context.CancelFunc)
	Now() time.Time
}

// holdEnd is why a holder stopped publishing.
type holdEnd string

const (
	// stopping: ctx ended; the hold is released.
	stopping holdEnd = "stopping"
	natsLost holdEnd = "NATS lost"
	// holdLost: the hold reported itself lost, its deadline had passed when a scan was to start
	// a batch or when a send of one was to be written, or a record found it another's; its
	// release stops its renewal and deletes the row only while it still names this process,
	// since the name may already be another's.
	holdLost holdEnd = "lost"
)

// Outbox publishes durable Dispatch events to NATS, one process at a time. Every process runs one;
// the one holding the publisher hold (publisherHold) reads and sends events, and the others stand
// by to take the hold over.
type Outbox struct {
	deps Deps
	// clock is Deps.Clock, or the real clock when that is nil. A test of this package can
	// replace it before Run starts.
	clock timerClock
	// holdClock is the publisher hold's clock. Nil uses the real clock.
	// A test can replace it before taking the hold or starting Run.
	holdClock clock.Clock
	// instance names this process in the hold's row and in every log line about the hold and its
	// batches; token is the hold's token, the host and process id.
	instance uuid.UUID
	token    string
	// wake is the holder's one-slot wake channel: every source of a scan (signal) sends to it
	// without blocking, so wakes that come while one is pending fold into it.
	wake chan struct{}
	// intentWake is the one-slot wake channel of the intent pass, which runs beside the scan
	// (signalIntents): a dispatch_delivery_intents notice, every batch that got as far as its
	// record (publishBatch, whose doc holds what such a record frees for the pass), and a new
	// LISTEN connection. An event's insert wakes it not at all: a new event's intents are its
	// own batch's to send, or the pass's once that batch has recorded it (intentPasses,
	// relayDueIntents).
	intentWake chan struct{}
	// standbyWake is the standby's one-slot wake channel (signalStandby): the release of the
	// publisher hold, a new LISTEN connection and the NATS connection changing, and nothing the
	// holder's events cause, so a standby tries the hold only when it may be free.
	standbyWake chan struct{}
	// hold is the publisher hold while this process holds it, and nil otherwise.
	hold atomic.Pointer[duty.Hold]
	// claims counts the batches this outbox read, one per scanBatch: how often it scanned.
	claims atomic.Int64
	// afterRetryArmed is given the wait serve armed its one retry timer for, each time it arms
	// one. Nil in production; a test uses it to read the sequence the outbox went through - which
	// wait it armed, and when - rather than measuring the wall clock the publish landed on. Set
	// it only before Run starts, so nothing races it.
	afterRetryArmed func(wait time.Duration)
	// afterIntentPassArmed is given the wait the intent pass armed its back-off timer for, each
	// time it arms one (intentPasses, intentPassDue.relay); the adoption's timer beside it is no
	// part of it. Nil in production; a test uses it to read what the pass decided to wait for, a
	// pass that arms no wait at all being one that runs again at once, over and over. Set it
	// only before Run starts, so nothing races it.
	afterIntentPassArmed func(wait time.Duration)
	// afterIntentSend and afterIntentSettle are the relay's two kill points
	// (dispatch://INFRA-7343, plan v9 Decision 2), each given the delivery intent the relay is
	// relaying (Deps.Intents): afterIntentSend once the listener has answered its send and before
	// the settle that records the answer runs, and afterIntentSettle once that settle has
	// committed and before the batch's record (recordBatch) runs. Nil in production; a test that
	// starts a copy of its own binary has the copy send itself SIGKILL at one of them. Set them only
	// before Run starts, so nothing races them.
	afterIntentSend   func(intent model.DeliveryIntent)
	afterIntentSettle func(intent model.DeliveryIntent)
	// afterListening is called each time a LISTEN connection comes up, at the end of listen's
	// OnConnected and after the wakes it sends. Nil in production; a test uses it to know the
	// connection is up, so the catch-up wake that connection sends is accounted for rather than
	// arriving later as a scan out of nowhere. Set it only before Run starts, so nothing races
	// it.
	afterListening func()
	// afterServeWait is called in serve each time it is about to wait. Nil in production; a test
	// uses it to know the holder has stopped working for now. What is pending is not handed in:
	// serve would have to read the wake queue before the call, and a test judging rest on that
	// reading would be judging one taken before the wake it is looking for. A test reads the
	// queue itself, under whatever lock it holds its own facts with. Even then a wait is the
	// outbox at rest only while its NATS connection is up: a holder whose publisher is
	// disconnected waits here without having scanned, and says nothing about what is due. Set it
	// only before Run starts, so nothing races it.
	afterServeWait func()
	// afterStandbyWait runs just before the standby waits, after any try of the hold.
	// afterGateWait runs when a scan statement has to wait for another batch's statement.
	// Both are nil in production and can be set only before Run starts.
	afterStandbyWait func()
	afterGateWait    func()
	// probeBeforeHold is set when this process gave the publisher hold up for NATS lost, and
	// cleared once a probe of its connection is answered (answering). Only Run's goroutine reads
	// and writes it.
	probeBeforeHold bool
	// keptStream is the stream's identity as the expiry pass last took it (readKeptExpiries). Only
	// the goroutine that runs the pass reads and writes it.
	keptStream keptStreamRead
	// unsent is the holder's read of its oldest owed event, which OldestUnsentMetric serves:
	// read on a ticker of its own beside serve's loop (oldestUnsent.readEvery), at once and then
	// at most every oldestUnsentReadEvery, so a send waiting for its acknowledgement does not stop
	// the read. A test may replace its clock, which that ticker runs on, before Run starts.
	unsent *oldestUnsent
	// keptDeliveriesPrunedAt is when the expiry pass last pruned kept_delivery_expiries
	// (pruneKeptDeliveryExpiries), zero before its first prune. Only the goroutine that runs the
	// pass reads and writes it.
	keptDeliveriesPrunedAt time.Time
}

// New returns an outbox for deps, with an instance id of its own. Run starts it. It makes the
// record of the fallback copies its passes find held behind an earlier event (heldCopies) and
// registers that record's gauges on deps.Metrics when it is set, it runs the timers that
// Deps.Clock names on deps.Clock (the real clock when that is nil), and it bounds each read
// through deps.KeptLanes at probeTimeout (boundedKeptLanes).
func New(deps Deps) *Outbox {
	host, err := os.Hostname()
	if err != nil {
		host = "unknown-host"
	}
	if deps.held == nil {
		deps.held = newHeldCopies(clock.Real())
	}
	deps.held.register(deps.Metrics)
	if deps.relaying == nil {
		deps.relaying = &relayingIntents{}
	}
	o := &Outbox{
		deps:        deps,
		instance:    uuid.New(),
		token:       fmt.Sprintf("%s/%d", host, os.Getpid()),
		wake:        make(chan struct{}, 1),
		intentWake:  make(chan struct{}, 1),
		standbyWake: make(chan struct{}, 1),
		clock:       clock.Real(),
		unsent:      newOldestUnsent(clock.Real()),
	}
	if deps.Clock != nil {
		o.clock = deps.Clock
	}
	if deps.KeptLanes != nil {
		o.deps.KeptLanes = boundedKeptLanes{reader: deps.KeptLanes, clock: &o.clock}
	}
	if deps.Metrics != nil {
		deps.Metrics.NewOptionalGaugeFunc(OldestUnsentMetric,
			"The age in whole seconds of the oldest committed event the outbox still owes a destination, an event in back-off included: served by the process that holds the publisher hold alone, 0 when it owes none, and no sample when its last read failed or is older than 30 s.",
			func() (int64, bool) {
				if !o.Publishing() {
					return 0, false
				}
				return o.unsent.value()
			})
	}
	return o
}

func (o *Outbox) holdTime() clock.Clock {
	if o.holdClock != nil {
		return o.holdClock
	}
	return clock.Real()
}

func (o *Outbox) pastDeadline(hold fence) bool {
	return !o.holdTime().Now().Before(hold.Deadline())
}

// Publishing reports whether this process publishes the outbox now: it holds the publisher hold
// and the hold's loss deadline has not passed. A nil outbox (NATS disabled) never publishes.
func (o *Outbox) Publishing() bool {
	if o == nil {
		return false
	}
	hold := o.hold.Load()
	return hold != nil && !o.pastDeadline(hold)
}

// Run publishes the outbox whenever this process holds the publisher hold, and stands by for it
// otherwise, until ctx ends. It is called once per Outbox. Where this deployment has no NATS
// (Deps.Publisher nil) it holds the same hold and relays the delivery intents alone, publishing
// no event (serveRelayOnly, intentPasses).
//
// A standby with a NATS client tries the hold only while that client is connected - and, once it
// gave the hold up
// for NATS lost, only after a probe of its connection is answered (answering) - and only when
// woken (standbyWake): by the release of the hold (duty.HoldReleasedChannel), by a timer armed to
// the moment the current hold lapses on the database's clock (duty.Expiry, read again after every
// wake), by a new LISTEN connection (a release sent while it had none is not reported), or by its
// own NATS connection changing; a standby probing a connection that does not answer probes it
// again holdRetry later. The events the holder writes and publishes never wake a standby, so a
// standby sends no statement per event. A holder scans on each of its own wakes (wake) until the
// hold is lost, NATS is lost (natsLost) or ctx ends: every insert of events (a LISTEN on
// eventsChannel, whose every new connection signals too, to catch up what it missed), this
// process's own commits (the events broker, which still reaches the outbox while the LISTEN
// connection redials), the NATS connection changing (the prompt resend of the events a lost
// connection released), and the holder's one retry timer, armed to the earliest back-off due
// (nextRetry), which the intent pass beside it is no part of (nextIntentPass). Nothing scans on
// a period: the one read on a period is the expiry notices'
// (keptExpiryReadEvery, passKeptExpiries), which the listeners write to NATS and no insert wakes.
//
// On ctx's end the holder takes no further batch. In each batch in flight it makes no further
// send, settles the sends still in flight as lost (sendChains), records what NATS already
// answered and releases the rest (scanBatch), and then releases the hold (publish), which wakes
// a standby at once. Run returns once that is done and every wake source has stopped; a graceful
// stop of Dispatch waits for that until the serving exit deadline before closing the pool.
func (o *Outbox) Run(ctx context.Context) {
	var wg sync.WaitGroup
	defer wg.Wait()
	// None of these carries the publisher's marker below: a connection one of them holds must
	// never count as one the publisher holds.
	wg.Go(func() { o.listen(ctx) })
	wg.Go(func() { o.wakeOnCommits(ctx) })
	if o.deps.Publisher != nil {
		wg.Go(func() { o.wakeOnConnectionChange(ctx) })
	}
	// The publisher is one of the process's transaction openers, so its context carries the
	// pool's marker: a read it ever makes while one of its transactions is open is refused
	// rather than left to deadlock the pool (poolguard.ErrNestedAcquire).
	publishing := poolguard.WithTransactionTracking(ctx)
	for {
		hold := o.standby(publishing)
		if hold == nil {
			return
		}
		o.probeBeforeHold = o.publish(publishing, hold) == natsLost
	}
}

func (o *Outbox) signal() {
	select {
	case o.wake <- struct{}{}:
	default:
	}
}

func (o *Outbox) signalStandby() {
	select {
	case o.standbyWake <- struct{}{}:
	default:
	}
}

// listen holds the outbox's LISTEN connection until ctx ends: an insert of events by any process
// wakes the holder, an insert of delivery intents its intent pass, and the release of the
// publisher hold the standby. Every new connection wakes all three, since a notification sent
// while it had none is not reported.
func (o *Outbox) listen(ctx context.Context) {
	listener := &pglisten.Listener{
		Owner:    "dispatch",
		Dial:     o.deps.Listen,
		Channels: []string{eventsChannel, intentsChannel, duty.HoldReleasedChannel},
		OnConnected: func() {
			o.signal()
			o.signalIntents()
			o.signalStandby()
			if o.afterListening != nil {
				o.afterListening()
			}
		},
		OnNotify: func(channel, payload string) {
			switch {
			case channel == eventsChannel:
				o.signal()
			case channel == intentsChannel:
				o.signalIntents()
			case payload == publisherHold:
				o.signalStandby()
			}
		},
	}
	listener.Run(ctx)
}

// wakeOnCommits wakes the outbox for every event this process commits, until ctx ends. A
// subscription the broker dropped for overflowing is replaced, and wakes the outbox too, since the
// events it dropped are unpublished.
func (o *Outbox) wakeOnCommits(ctx context.Context) {
	events, unsubscribe := o.deps.Broker.Subscribe()
	defer func() { unsubscribe() }()
	for {
		select {
		case <-ctx.Done():
			return
		case _, open := <-events:
			if !open {
				unsubscribe()
				events, unsubscribe = o.deps.Broker.Subscribe()
			}
			o.signal()
		}
	}
}

// wakeOnConnectionChange wakes the holder and the standby at every change of its NATS connection,
// until ctx ends: a standby tries the hold once connected, and a holder resends what a lost
// connection released, or starts counting natsLossGrace.
func (o *Outbox) wakeOnConnectionChange(ctx context.Context) {
	for {
		changed := o.deps.Publisher.ConnectionChanged()
		select {
		case <-ctx.Done():
			return
		case <-changed:
			o.signal()
			o.signalStandby()
		}
	}
}

// standby returns the publisher hold once this process takes it, or nil once ctx ends. While its
// NATS client is connected and answering it tries the hold at once and after every wake, and arms a
// timer to the moment the current hold lapses; while it is connected and not answering, it probes
// again holdRetry later or at the next wake; while it is not connected, it waits for a wake alone,
// which its connection coming back gives.
func (o *Outbox) standby(ctx context.Context) *duty.Hold {
	for {
		if ctx.Err() != nil {
			return nil
		}
		var lapse clock.Timer
		var lapsed <-chan time.Time
		if o.deps.Publisher == nil || o.deps.Publisher.Connected() {
			wait := holdRetry
			if o.deps.Publisher == nil || o.answering() {
				var hold *duty.Hold
				hold, wait = o.tryHold(ctx)
				if hold != nil {
					return hold
				}
				if wait == 0 {
					continue
				}
			}
			lapse = o.clock.NewTimer(wait)
			lapsed = lapse.C()
		}
		if o.afterStandbyWait != nil {
			o.afterStandbyWait()
		}
		select {
		case <-ctx.Done():
		case <-o.standbyWake:
		case <-lapsed:
		}
		if lapse != nil {
			lapse.Stop()
		}
	}
}

// answering reports whether this process's NATS connection answers: always, unless the process
// gave the publisher hold up for NATS lost (probeBeforeHold) and no probe of its connection has
// been answered since, in which case it probes the connection now. A connection that went silent
// still reports itself connected, so without the probe the process would take back at once the
// hold it gave up for that very connection, ahead of a standby whose NATS works.
func (o *Outbox) answering() bool {
	if !o.probeBeforeHold {
		return true
	}
	if err := o.deps.Publisher.WindowUntil(nil).Probe(probeTimeout); err != nil {
		return false
	}
	o.probeBeforeHold = false
	return true
}

func (o *Outbox) tryHold(ctx context.Context) (*duty.Hold, time.Duration) {
	pool := o.deps.Store.Pool
	options := publisherHoldOptions
	options.Token = o.token
	options.Clock = o.holdClock
	hold, err := duty.TryHold(ctx, pool, publisherHold, o.instance, options)
	if err == nil && hold != nil {
		return hold, 0
	}
	var remaining time.Duration
	held := false
	if err == nil {
		if o.deps.StoodBy != nil {
			o.deps.StoodBy()
		}
		remaining, held, err = duty.Expiry(ctx, pool, publisherHold)
	}
	if err != nil {
		if ctx.Err() == nil {
			slog.Error("dispatch outbox: try the publisher hold", "instance", o.instance, "error", err)
		}
		return nil, holdRetry
	}
	if !held {
		return nil, 0
	}
	return nil, max(remaining, 0)
}

// publish runs this process as the holder of hold until it stops (serve), then releases the hold
// and returns why it stopped. The release comes on every end, a lost hold's too: serve also ends
// lost when a record found the hold another's with the loss deadline still ahead, and the release
// is what stops that hold's renewal before the next take starts another. Its delete and notify are
// guarded on this holder, so a hold another process has taken is left alone.
//
// The line that ends the turn is written before the release, and carries two bounds on the moment
// this process stopped publishing, stopped and stopped_by. The order matters to a reader of the
// log, and so does there being two of them.
//
// The order does, because the release is a database round trip: a line written after it dates the
// loss by however long the database took, and a database that is slow is exactly the case this
// line is read in. One job (run 42346322118, attempt 1, 2026-11-07) logged the lost line 1.09 s
// after the process had stopped publishing, with a write of 3.1 s beside it.
//
// The pair does, because the reader - cmd/dispatch's two-process row, and anyone reading a
// production log the way it does - decides from these attributes whether this process was
// publishing at the moment a /healthz read of it was answered, and one bound cannot answer that
// honestly for every moment. stopped is at or before the real stop and stopped_by is at or after
// it, so a read answered before stopped fell while this process still published, one answered
// after stopped_by fell after it had stopped, and one in between is left undecided rather than
// decided wrongly. The start of the turn already has its two bounds: started, read before the
// store of the hold, is at or before the real start, and the took line's own time plus the
// millisecond slog's text handler truncates it to is after it.
//
// Each bound is the earlier of the hold's deadline and one of the two clock reads taken around
// the store of nil below, because neither the deadline nor a clock read alone is right on every
// path. Hold.Lost closes from four places - the deadline's own timer (expire), a renewal
// confirmed at or after the deadline (confirm), a renewal that affected no row (renew), and
// SetToken finding the row another's or holding a write this hold did not make - and each runs
// loseLocked, which pulls a deadline still ahead back to the moment it closed Lost, so there
// Deadline() is the moment Publishing() turned false; scan's check before it starts a batch, and
// a send fenced mid-batch, are that deadline itself. On all of those the deadline is behind both
// clock reads, so both bounds are the deadline and the stop is named exactly. That exactness is
// what the ordinary paths live on: a reader has to keep deciding the reads that fall in the
// stretch between a deadline and the line that reports it, which the job above measured at 1.09 s.
//
// The paths that leave the deadline still ahead are a stop (ctx's end), a NATS loss, and the one
// path that touches the hold not at all, a recordBatch that found the hold another's (scanBatch),
// where the deadline can be up to TTL - Margin ahead. There Publishing() stays true until the
// store of nil below, so that store is the real stop and the two clock reads taken around it are
// what bracket it. Nothing carries a deadline back inside the stretch it names, because a
// deadline that has passed is final (confirm loses rather than extends), so Publishing() is one
// unbroken stretch per turn as holder.
//
// The clock reads sit deliberately on the outside of the stores of o.hold, each on the side that
// leaves a reader's disagreement a real one. returned is read before o.hold.Store(nil), so
// stopped, which is no later than it, is at or before the moment Publishing() turned false;
// cleared is read after that store, so stopped_by, which is no earlier than it unless the
// deadline caps it at the stop itself, is at or after that moment. Reading the clock once only,
// after the store, reports the stretch between the store and the read as time this process had
// already stopped, while a /healthz read issued in there still answers true, and answers it
// honestly: the reader calls a correct answer a disagreement.
// Reading it once only, before the store, hides the opposite stretch the same way. The stretch is
// nanoseconds unless this goroutine is pre-empted between the two statements, which is exactly
// what a loaded runner does.
//
// The line's own time would be a correct upper bound as well, since the line is written after the
// store, and it is not used as one because it is far too loose on the deadline paths, the
// ordinary ones: there the two bounds are the deadline itself, and the line can trail it by the
// 1.09 s that job measured, so every health read in that stretch would go undecided for nothing.
//
// started is read before o.hold.Store(hold) for the same reason from the other end: the
// attribute is then at or before the moment Publishing() turned true, so a health read that
// answered "not publishing" and fell before started agrees with the log, and one after it is a
// real disagreement. It is logged as an RFC3339Nano string, as stopped and stopped_by are,
// because slog's text handler writes a time.Time to the millisecond; the line's own time is
// truncated the same way, and the log call comes after the store, so without the attribute a
// reader cannot date the start to better than a millisecond plus whatever ran in between.
//
// Rows wait on these messages' words (tookHold, releasedHold and lostHold in
// cmd/dispatch/multiprocess_test.go), so a change to them is a change to those rows too.
func (o *Outbox) publish(ctx context.Context, hold *duty.Hold) holdEnd {
	started := o.holdTime().Now()
	o.hold.Store(hold)
	slog.Info("dispatch outbox: took the publisher hold", "instance", o.instance,
		"started", started.Format(time.RFC3339Nano))
	// The intent pass and the renewal of the claims it holds run beside the loop below, under
	// this hold, and are stopped and waited for before it goes back (startIntentWork). passLost
	// is closed by a pass whose fence was refused: the hold is another's, and the loop gives it up.
	passLost, stopIntentWork := o.startIntentWork(ctx, hold)
	var end holdEnd
	if o.deps.Publisher == nil {
		end = o.serveRelayOnly(ctx, hold, passLost)
	} else {
		end = o.serve(ctx, hold, passLost)
	}
	stopIntentWork()
	returned := o.holdTime().Now()
	o.hold.Store(nil)
	cleared := o.holdTime().Now()
	deadline := hold.Deadline()
	stopped, stoppedBy := deadline, deadline
	if returned.Before(stopped) {
		stopped = returned
	}
	if cleared.Before(stoppedBy) {
		stoppedBy = cleared
	}
	if end == holdLost {
		slog.Info("dispatch outbox: lost the publisher hold", "instance", o.instance,
			"stopped", stopped.Format(time.RFC3339Nano),
			"stopped_by", stoppedBy.Format(time.RFC3339Nano))
	} else {
		slog.Info("dispatch outbox: released the publisher hold", "instance", o.instance,
			"reason", string(end), "stopped", stopped.Format(time.RFC3339Nano),
			"stopped_by", stoppedBy.Format(time.RFC3339Nano))
	}
	release, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	if err := hold.Release(release); err != nil {
		// The renewal has stopped, and the row lapses on its own, TTL after the last renewal.
		slog.Error("dispatch outbox: release the publisher hold", "instance", o.instance, "error", err)
	}
	return end
}

// serve scans while this process holds hold: once at once, then on each wake, while the NATS
// client is connected. A scan runs its batches side by side and returns only once every one of
// them has, so serve answers a lost hold, a disconnection or ctx's end between scans and never
// while a batch is still sending. Each scan is followed by the fallback pass over the copies the
// outbox held back for a mention it waits no longer on (publishFallbackCopies), which runs under
// the same hold and after the scan rather than beside it, so that a copy the scan has just held
// back is read by the pass that follows and not by the one it is held back in. The pass is
// fenced by that hold as the scan's batches are, on this process's instance, which it is given:
// it claims nothing once the hold's deadline has passed, and records what it came to only while
// the hold is still this process's (publishFallbackCopies). A pass whose claim filled its batch
// leaves the holder due again, as a full batch does, and one whose claim
// failed is a failed scan's back-off, so rows it never reached are not left waiting on an
// unrelated event's insert and a claim that keeps failing does not spin. It returns why it
// stopped: ctx ended, the hold was lost or its deadline had passed when a scan was to start a
// batch or write a send of one, or NATS was lost - down for natsLossGrace without a break and
// still down when the grace ends, a batch's sends failed for the connection and a probe of that
// connection failed too, a fallback pass's keep answered that its handover's probe of the pass's
// connection failed (publishFallbackCopies), or the expiry pass's probe of its connection failed.
//
// After the fallback pass comes the expiry pass (passKeptExpiries), under the same hold and fenced
// the same way: it reads the listeners' notices of the copies the outbox kept for roles whose hour
// ended, and keeps each such event again or records it undelivered. Those notices arrive over NATS
// and wake nothing, so the expiry pass also runs by itself every keptExpiryReadEvery while nothing
// else wakes the holder, with no scan of events before it; a row its pass backed off is taken by
// the first pass after its wait. A full read or a full claim leaves the holder due again. Both
// runs of the pass are bound to the NATS connection: none starts while the client reads
// disconnected, one in flight ends at the client's next connection event, so natsLossGrace counts
// a cut inside the pass from the cut, and a pass that runs probeTimeout or longer, or reports a
// failure, probes the connection and ends as NATS lost when the probe fails
// (passKeptExpiriesWhileNATSAnswers, in lease_expiry_pass.go, whose doc holds why).
//
// The delivery intents' relay is no pass of this loop: it runs beside it under the same hold
// (intentPasses, started by publish), so a send a listener holds for its window delays no event
// publish and no scan delays a Retry's relay. A pass whose fence was refused closes passLost,
// and this loop gives the hold up.
func (o *Outbox) serve(ctx context.Context, hold *duty.Hold, passLost <-chan struct{}) holdEnd {
	var disconnected, retryTimer clock.Timer
	defer func() {
		if disconnected != nil {
			disconnected.Stop()
		}
		if retryTimer != nil {
			retryTimer.Stop()
		}
	}()
	var disconnectedFor, retryDue <-chan time.Time
	expiries := time.NewTicker(keptExpiryReadEvery)
	defer expiries.Stop()
	// The oldest owed event is read on a goroutine of its own, at once and then at most every
	// oldestUnsentReadEvery (oldestUnsent.readEvery), and not on this loop: a scan returns only
	// once every batch it started has, so a send waiting for its acknowledgement would hold the
	// read back for as long as it waits. The reader runs beside the batches' statements, not
	// between them, so it reads on a hold mark of its own (poolguard.ForConcurrentWorker), and through
	// Deps.UnsentReads rather than the outbox's pool. Deferred calls run last first: the reader is
	// stopped and waited for before serve(false), so no read of this hold ends after it, nor after
	// the next hold's serve(true).
	o.unsent.serve(true)
	defer o.unsent.serve(false)
	var reader sync.WaitGroup
	defer reader.Wait()
	reads, endReads := context.WithCancel(poolguard.ForConcurrentWorker(ctx))
	defer endReads()
	reader.Go(func() { o.unsent.readEvery(reads, cmp.Or(o.deps.UnsentReads, o.deps.Store.Pool)) })
	due, expiriesDue := true, false
	for {
		if !o.deps.Publisher.Connected() {
			if disconnected == nil {
				disconnected = o.clock.NewTimer(natsLossGrace)
				disconnectedFor = disconnected.C()
			}
		} else {
			if disconnected != nil {
				disconnected.Stop()
				disconnected, disconnectedFor = nil, nil
			}
			if due {
				due = false
				end := o.scan(ctx, hold)
				switch {
				case ctx.Err() != nil:
					return stopping
				case end.fenced:
					return holdLost
				case end.natsLost:
					return natsLost
				}
				fullPass, failedPass, passLostNATS := o.publishFallbackCopies(ctx, hold)
				if ctx.Err() != nil {
					return stopping
				}
				if passLostNATS {
					return natsLost
				}
				fullExpiries, failedExpiries, silent := o.passKeptExpiriesWhileNATSAnswers(ctx, hold)
				if ctx.Err() != nil {
					return stopping
				}
				if silent {
					return natsLost
				}
				failedPass = failedPass || failedExpiries
				due, expiriesDue = fullPass || fullExpiries, false
				if retryTimer != nil {
					retryTimer.Stop()
					retryTimer, retryDue = nil, nil
				}
				if wait, ok := o.nextRetry(ctx, end.failed || failedPass); ok {
					retryTimer = o.clock.NewTimer(wait)
					retryDue = retryTimer.C()
					if o.afterRetryArmed != nil {
						o.afterRetryArmed(wait)
					}
				}
				// The client's state is read again before waiting: a scan takes the wakes that
				// reach it while it runs (scan), the change of this connection among them, so the
				// loop would otherwise wait on a grace it never armed.
				continue
			}
			if expiriesDue {
				expiriesDue = false
				full, _, silent := o.passKeptExpiriesWhileNATSAnswers(ctx, hold)
				if ctx.Err() != nil {
					return stopping
				}
				if silent {
					return natsLost
				}
				// A pass that failed is tried again at the next tick.
				due = full
				continue
			}
		}
		if o.afterServeWait != nil {
			o.afterServeWait()
		}
		select {
		case <-ctx.Done():
			return stopping
		case <-hold.Lost():
			return holdLost
		case <-passLost:
			return holdLost
		case <-disconnectedFor:
			// A reconnect's event can wait in nats.go's callback queue behind a slow callback
			// queued before it, so ConnectionChanged has not closed although the client is
			// connected again: the client's own status decides, and a connected one serves on and
			// scans, as the reconnect's wake would have it do.
			if !o.deps.Publisher.Connected() {
				return natsLost
			}
			disconnected, disconnectedFor = nil, nil
			due = true
		case <-o.wake:
			due = true
		case <-retryDue:
			retryTimer, retryDue = nil, nil
			due = true
		case <-expiries.C:
			expiriesDue = true
		}
	}
}

type scanEnd struct {
	fenced, natsLost, failed bool
}

// scan reads and publishes batches under hold until there is nothing more to send. The batches
// run side by side, concurrentBatches of them at most: scan starts one at once, another whenever
// the batch that returned published anything or was full, and another at every wake that reaches
// it while batches run - an owner a batch gave back (lanes), an insert of events, a reconnect.
// Each batch leaves the owners the others hold alone (readBatch), so a batch waiting for a role
// forward's acknowledgement holds back its own owners' later events and nothing else, while another
// owner's batch is read, sent and recorded beside it.
//
// It starts no batch once hold's deadline has passed, and none after one was fenced, lost NATS,
// failed or came back blocked; a batch that found nothing more to read ends nothing, since the
// batches still running give owners back. A fenced batch, one that lost NATS and one whose
// statement failed also end the batches still running (their context), so a hold that must go to
// another process is not held by a send waiting out a connection that will not come back; each
// settles the sends it had in flight as lost, records what NATS answered and releases the rest,
// as a stopping process's batch does. It returns why it stopped, once every batch it started
// has returned, each fenced by the hold's deadline itself. A wake it took and did not use is
// given back (signal), so the scan serve starts next sees it. Every batch that sent anything is
// logged as a sent batch (sentBatchAttrs).
func (o *Outbox) scan(ctx context.Context, hold fence) scanEnd {
	deps := o.deps
	deps.lanes = newLanes(o.signal)
	deps.lanes.afterGateWait = o.afterGateWait
	deps.afterIntentSend = o.afterIntentSend
	deps.afterIntentSettle = o.afterIntentSettle
	deps.wakeIntents = o.signalIntents
	// The batches' own context: a hard stop ends the ones still running at once, while ctx, which
	// is the process's, still tells a stop from an end of this scan's own making.
	batches, endBatches := context.WithCancel(ctx)
	defer endBatches()
	done := make(chan ranBatch, concurrentBatches)
	var end scanEnd
	inflight, due, stop, missed := 0, true, false, false
	for {
		if due && !stop && inflight < concurrentBatches {
			due = false
			switch {
			case ctx.Err() != nil:
				stop = true
			case o.pastDeadline(hold):
				end.fenced, stop = true, true
			default:
				inflight++
				o.claims.Add(1)
				go func() {
					ran := ranBatch{}
					ran.batch, ran.err = scanBatch(batches, deps, hold, o.instance)
					done <- ran
				}()
			}
		}
		if inflight == 0 {
			if missed && !stop {
				// A batch read past the owners the others held, and they have given those lanes
				// back since: read once more rather than wait for a wake that may already have
				// been spent on that batch. The read that follows leaves no owner out, since
				// none is in flight, so it sets no missed read of its own; only a batch a wake
				// starts beside it can.
				missed, due = false, true
				continue
			}
			if due {
				o.signal()
			}
			return end
		}
		select {
		case <-o.wake:
			due = true
		case ran := <-done:
			inflight--
			batch := ran.batch
			if batch.sent > 0 {
				slog.Info(sentBatchMessage, sentBatchAttrs(o.instance, batch)...)
			}
			switch {
			case ran.err != nil:
				// A batch this scan ended, or the process's stop ended, reports that end and not
				// a failure of its own.
				if batches.Err() == nil {
					slog.Error("dispatch outbox: scan", "instance", o.instance, "error", ran.err)
					end.failed = true
				}
				stop = true
				endBatches()
			case batch.fenced:
				end.fenced, stop = true, true
				endBatches()
			case batch.natsLost:
				end.natsLost, stop = true, true
				endBatches()
			case batch.blocked:
				stop = true
			case batch.published == 0 && batch.sendable < batchSize:
				// Nothing more to read now, which the batches still running may change: the scan
				// starts none of its own accord and returns once the last one has, unless a wake
				// or an owner one of them releases falls due first. A batch that read past the
				// owners the others held may have left their events unread, so it is read again
				// once every batch has given its owners back.
				missed = missed || batch.excluded
			default:
				due = true
			}
		}
	}
}

// sentBatchMessage is the line of each batch a scan sent anything of.
const sentBatchMessage = "dispatch outbox: sent batch"

// sentBatchAttrs are the sent batch line's fields of batch, sent by instance: the process's
// instance, the span of event ids it sent, how many events it sent at least one envelope of (sent)
// and how many it marked published (published), when its first send started, and the slowest of
// its bus deliveries from the commit (commitToAck.logAttrs). The slowest rides this line, which is
// written once a batch already, so timing the commits adds no line to production's log.
func sentBatchAttrs(instance uuid.UUID, batch batchResult) []any {
	return append([]any{"instance", instance, "sent", batch.sent, "published", batch.published,
		"first_id", batch.firstID, "last_id", batch.lastID, "started", batch.started}, batch.commitToAck.logAttrs()...)
}

type ranBatch struct {
	batch batchResult
	err   error
}

// lanes is what the batches of one scan share: the owners whose events they hold in flight, the
// one statement at a time they run on the outbox's pool, and the wake a released owner gives the
// scan. Each owner is a lane of its own - a batch takes an owner by reading its events and gives
// it back once that owner's sends are settled and recorded (publishBatch), and no other batch
// reads that owner meanwhile - so an owner's events keep their order across the batches running
// side by side, and an owner waiting on an acknowledgement holds back only itself.
type lanes struct {
	// mu guards inFlight. A batch's read is made under it, so that the read and the taking of the
	// owners it read are one act and two batches can never take one owner.
	mu       sync.Mutex
	inFlight map[string]struct{}
	// statements is the outbox pool's one statement at a time. The pool has two connections, one
	// of them the publisher hold's renewal, so a renewal would queue behind two batches running a
	// statement each. It is held around a statement, the drain of its rows included, around the
	// sequence of statements one lookup read makes (loadLookups), and around the transaction a
	// settle of an abandoned mention makes (mentionComment.settleAbandoned), which waits on the
	// comment owner's lock - every use of the pool a batch makes, since the batches of one scan
	// share one mark of its one-connection-per-caller rule (poolguard.ErrNestedAcquire) - and never
	// across a send.
	statements    sync.Mutex
	afterGateWait func()
	// wake is the scan's wake (Outbox.signal), given when an owner is released, so its next events
	// and the owners a full batch left behind are read at once.
	wake func()
}

func newLanes(wake func()) *lanes {
	return &lanes{inFlight: map[string]struct{}{}, wake: wake}
}

// reserve runs read with the owners in flight, which read leaves alone, and takes the owners of
// the rows it read, both under one lock. excluded reports that owners were left out of the read,
// so the scan knows the batch may have read past their events and reads again once they are
// given back (Outbox.scan). A batch run with no lanes - one by itself, as scanBatch's other
// callers run it - leaves no owner out and takes none.
func (l *lanes) reserve(read func(inFlight []string) ([]pendingEvent, bool, error)) (pending []pendingEvent, stopped, excluded bool, err error) {
	if l == nil {
		pending, stopped, err = read([]string{})
		return pending, stopped, false, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	inFlight := make([]string, 0, len(l.inFlight))
	for owner := range l.inFlight {
		inFlight = append(inFlight, owner)
	}
	pending, stopped, err = read(inFlight)
	for _, item := range pending {
		if item.owner != "" {
			l.inFlight[item.owner] = struct{}{}
		}
	}
	return pending, stopped, len(inFlight) > 0, err
}

// release gives owner's lane back, telling the scan nothing: a batch that gives its lanes back as
// it ends is read by the scan as the batch it returns, and a wake there would have the scan read
// again at once what a batch that stopped for NATS just released.
func (l *lanes) release(owner string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	delete(l.inFlight, owner)
	l.mu.Unlock()
}

// releaseEarly gives owner's lane back before its batch has ended and wakes the scan, so the
// owner's next events and the owners its batch left behind are read while that batch is still
// sending.
func (l *lanes) releaseEarly(owner string) {
	if l == nil {
		return
	}
	l.release(owner)
	l.wake()
}

// lock takes the pool's one statement at a time, and unlock gives it back. Nothing takes mu while
// holding it: a batch's read takes mu first and this second, and every other statement takes this
// alone, so the two orders never cross.
func (l *lanes) lock() {
	if l == nil {
		return
	}
	if l.afterGateWait != nil {
		if l.statements.TryLock() {
			return
		}
		l.afterGateWait()
	}
	l.statements.Lock()
}

func (l *lanes) unlock() {
	if l != nil {
		l.statements.Unlock()
	}
}

func (l *lanes) statement(fn func() error) error {
	l.lock()
	defer l.unlock()
	return fn()
}

// nextRetry is how long until the earliest back-off of an unpublished event, or of a fallback
// copy the outbox held back for a mention (publishFallbackCopies), falls due, read from the
// database's clock, and false when neither waits on one. Both are read, because the one timer
// arms the one wake the holder's scan and its fallback pass run on. A scan that failed, or a read
// of it that does, is retried retry.BaseDelay later. A pending delivery intent's back-off is no
// part of it: the intent pass beside this loop arms a timer of its own for it (nextIntentPass).
func (o *Outbox) nextRetry(ctx context.Context, failed bool) (time.Duration, bool) {
	if failed {
		return retry.BaseDelay, true
	}
	var micros *int64
	if err := o.deps.Store.Pool.QueryRow(ctx, `
		select (extract(epoch from least(
			(select min(next_attempt_at) from events
			 where published_at is null
			   and next_attempt_at is not null
			   and (payload ->> 'pending') is distinct from 'true'),
			(select min(next_attempt_at) from comment_fallback_copies
			 where settled_at is null and next_attempt_at is not null)
		) - now()) * 1000000)::bigint
	`).Scan(&micros); err != nil {
		if ctx.Err() == nil {
			slog.Error("dispatch outbox: read the next retry", "instance", o.instance, "error", err)
		}
		return retry.BaseDelay, true
	}
	if micros == nil {
		return 0, false
	}
	return max(time.Duration(*micros)*time.Microsecond, 0), true
}
