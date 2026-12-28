package outbox

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/pglisten"
	"github.com/sjawhar/envoy/poolguard"
)

const (
	publisherHold     = "dispatch-outbox"
	eventsChannel     = "dispatch_events"
	intentsChannel    = "dispatch_delivery_intents"
	natsLossGrace     = 3 * time.Second
	probeTimeout      = 2 * time.Second
	holdRetry         = time.Second
	concurrentBatches = 4
)

var publisherHoldOptions = duty.HoldOptions{TTL: 6 * time.Second, Renew: time.Second, Margin: 2 * time.Second}

type timerClock interface {
	NewTimer(time.Duration) clock.Timer
	WithTimeout(context.Context, time.Duration) (context.Context, context.CancelFunc)
	Now() time.Time
}

type holdEnd string

const (
	stopping holdEnd = "stopping"
	natsLost holdEnd = "NATS lost"
	holdLost holdEnd = "lost"
)

// Outbox publishes durable Dispatch events to NATS, one process at a time. Each process whose roles
// include worker runs one; the one holding the publisher hold (publisherHold) reads and sends
// events, and the others stand by to take the hold over.
type Outbox struct {
	deps                   Deps
	clock                  timerClock
	holdClock              clock.Clock
	instance               uuid.UUID
	token                  string
	wake                   chan struct{}
	intentWake             chan struct{}
	standbyWake            chan struct{}
	hold                   atomic.Pointer[duty.Hold]
	claims                 atomic.Int64
	afterRetryArmed        func(wait time.Duration)
	afterIntentPassArmed   func(wait time.Duration)
	afterIntentSend        func(intent model.DeliveryIntent)
	afterIntentSettle      func(intent model.DeliveryIntent)
	afterListening         func()
	afterServeWait         func()
	afterStandbyWait       func()
	afterGateWait          func()
	probeBeforeHold        bool
	keptStream             keptStreamRead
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
	}
	if deps.Clock != nil {
		o.clock = deps.Clock
	}
	if deps.KeptLanes != nil {
		o.deps.KeptLanes = boundedKeptLanes{reader: deps.KeptLanes, clock: &o.clock}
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
// a period. Two other reads run on one: the expiry notices' (keptExpiryReadEvery,
// passKeptExpiries), which the listeners write to NATS and no insert wakes, and the intent pass's
// of the attempts an older build left (adoptEvery).
//
// On ctx's end the holder takes no further batch. In each batch in flight it makes no further
// send, settles the sends still in flight as lost (sendChains), records what NATS already
// answered and releases the rest (scanBatch), and then releases the hold (publish), which wakes
// a standby at once. Run returns once that is done and every wake source has stopped; a graceful
// stop of Dispatch waits for that until the serving exit deadline before closing the pool.
func (o *Outbox) Run(ctx context.Context) {
	var wg sync.WaitGroup
	defer wg.Wait()
	wg.Go(func() { o.listen(ctx) })
	wg.Go(func() { o.wakeOnCommits(ctx) })
	if o.deps.Publisher != nil {
		wg.Go(func() { o.wakeOnConnectionChange(ctx) })
	}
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

func (o *Outbox) publish(ctx context.Context, hold *duty.Hold) holdEnd {
	started := o.holdTime().Now()
	o.hold.Store(hold)
	slog.Info("dispatch outbox: took the publisher hold", "instance", o.instance,
		"started", started.Format(time.RFC3339Nano))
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
		slog.Error("dispatch outbox: release the publisher hold", "instance", o.instance, "error", err)
	}
	return end
}

func (o *Outbox) serve(ctx context.Context, hold *duty.Hold, passLost <-chan struct{}) holdEnd {
	controllerClaims, stopControllerWatch := o.startControllerWakes(ctx)
	defer stopControllerWatch()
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
				case end.natsLost:
					return natsLost
				case end.fenced:
					return holdLost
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
			if !o.deps.Publisher.Connected() {
				return natsLost
			}
			disconnected, disconnectedFor = nil, nil
			due = true
		case <-o.wake:
			due = true
		case <-controllerClaims.ready:
			o.makeControllerFeedsDue(ctx, controllerClaims.take())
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

func (o *Outbox) scan(ctx context.Context, hold fence) scanEnd {
	deps := o.deps
	deps.lanes = newLanes(o.signal)
	deps.lanes.afterGateWait = o.afterGateWait
	deps.afterIntentSend = o.afterIntentSend
	deps.afterIntentSettle = o.afterIntentSettle
	deps.wakeIntents = o.signalIntents
	batches, endBatches := context.WithCancel(ctx)
	defer endBatches()
	done := make(chan ranBatch, concurrentBatches)
	var end scanEnd
	var unansweredProbe <-chan error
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
				missed, due = false, true
				continue
			}
			if end.failed && !end.natsLost && !end.fenced && !o.pastDeadline(hold) {
				end.natsLost = probeFails(ctx, unansweredProbe)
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
			if batch.unansweredProbe != nil {
				unansweredProbe = batch.unansweredProbe
			}
			if batch.sent > 0 {
				slog.Info("dispatch outbox: sent batch", "instance", o.instance,
					"sent", batch.sent, "published", batch.published, "first_id", batch.firstID, "last_id", batch.lastID, "started", batch.started)
			}
			if ran.err != nil && batches.Err() == nil {
				slog.Error("dispatch outbox: scan", "instance", o.instance, "error", ran.err)
				end.failed = true
			}
			switch {
			case batch.natsLost:
				end.natsLost, stop = true, true
				endBatches()
			case ran.err != nil:
				stop = true
				endBatches()
			case batch.fenced:
				end.fenced, stop = true, true
				endBatches()
			case batch.blocked:
				stop = true
			case batch.published == 0 && batch.sendable < batchSize:
				missed = missed || batch.excluded
			default:
				due = true
			}
		}
	}
}

type ranBatch struct {
	batch batchResult
	err   error
}

type lanes struct {
	mu            sync.Mutex
	inFlight      map[string]struct{}
	statements    sync.Mutex
	afterGateWait func()
	wake          func()
}

func newLanes(wake func()) *lanes {
	return &lanes{inFlight: map[string]struct{}{}, wake: wake}
}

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

func (l *lanes) release(owner string) {
	if l == nil {
		return
	}
	l.mu.Lock()
	delete(l.inFlight, owner)
	l.mu.Unlock()
}

func (l *lanes) releaseEarly(owner string) {
	if l == nil {
		return
	}
	l.release(owner)
	l.wake()
}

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
