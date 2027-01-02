package delivery

import (
	"cmp"
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
)

const durableBindInterval = 2 * time.Second

const standbyLogEvery = 30 * time.Second

const (
	intakeHoldTTL    = 15 * time.Second
	intakeHoldRenew  = 5 * time.Second
	intakeHoldMargin = 2 * time.Second
)

func intakeHoldName(durable string) string { return "delivery-intake-" + durable }

const intakeFallbackRetry = 15 * time.Minute

func PushIntakeHold() string { return intakeHoldName(bus.DispatchDeliveryDurable) }

func untilLost(ctx context.Context, hold *duty.Hold) (context.Context, context.CancelFunc) {
	held, cancel := context.WithCancel(ctx)
	go func() {
		select {
		case <-hold.Lost():
			cancel()
		case <-held.Done():
		}
	}()
	return held, cancel
}

type intakeHoldToken struct {
	subject string
	start   uint64
	scope   string
}

const intakeHoldTokenStart = " start="
const intakeHoldTokenScope = " scope="

func (t intakeHoldToken) String() string {
	token := t.subject
	if t.start != 0 {
		token += intakeHoldTokenStart + strconv.FormatUint(t.start, 10)
	}
	if t.scope != "" {
		token += intakeHoldTokenScope + t.scope
	}
	return token
}

func parseIntakeHoldToken(token string) intakeHoldToken {
	position, scope, _ := strings.Cut(token, intakeHoldTokenScope)
	subject, start, found := strings.Cut(position, intakeHoldTokenStart)
	if !found {
		return intakeHoldToken{subject: position, scope: scope}
	}
	sequence, err := strconv.ParseUint(start, 10, 64)
	if err != nil || sequence == 0 {
		return intakeHoldToken{subject: position, scope: scope}
	}
	return intakeHoldToken{subject: subject, start: sequence, scope: scope}
}

type DurableLeases interface {
	duty.Leases
	duty.Holds
}

func consumerLease(durable string) string { return "delivery-consumer-" + durable }

type bindThrottle struct {
	mu            sync.Mutex
	standby       time.Time
	standbyReason string
}

func (t *bindThrottle) reportStandby(logger *slog.Logger, name, message string) {
	t.mu.Lock()
	if t.standbyReason == message && time.Since(t.standby) < standbyLogEvery {
		t.mu.Unlock()
		return
	}
	t.standby, t.standbyReason = time.Now(), message
	t.mu.Unlock()
	logger.Info(message, "name", name)
}

type heldDurable struct {
	durableHooks

	nats              *bus.Client
	leases            DurableLeases
	holder            uuid.UUID
	throttle          *bindThrottle
	config            func(*intakeTuning) natsgo.ConsumerConfig
	name              string
	tuning            *intakeTuning
	fencedHold        bool
	key               func(*natsgo.Msg) (string, *contracts.Envelope, bool)
	handle            func(delivery *intakeDelivery, message intakeMessage)
	fallback          func(config natsgo.ConsumerConfig) natsgo.ConsumerConfig
	createdPast       func(ctx context.Context, recorded uint64) error
	missed            func(missed, after, at uint64)
	startWhenMissing  func(context.Context, bus.NotificationStreamState) (uint64, error)
	refreshPeer       func(context.Context)
	workUnderHold     func(context.Context)
	authorityOnShared bool

	holdWork      context.Context
	stopHoldWork  context.CancelFunc
	hadGeneration bool

	hold         *duty.Hold
	settled      *atomic.Bool
	recorded     intakeHoldToken
	oldEnd       oldEnd
	subject      string
	resumeAt     uint64
	refusedAt    time.Time
	onFallback   bool
	subscribing  func()
	bound        func()
	firstAttempt chan<- struct{}
	bindEvery    time.Duration
	clock        intakeClock
	holdClock    clock.Clock

	startAtFirstRetained bool
	reportedGrantDenial  bool

	mu           sync.Mutex
	delivering   *intakeDelivery
	finalizers   sync.WaitGroup
	lossWatchers atomic.Int32
}

func newHeldDurable(tuning *intakeTuning, natsClient *bus.Client, leases DurableLeases, config func(*intakeTuning) natsgo.ConsumerConfig,
	key func(*natsgo.Msg) (string, *contracts.Envelope, bool), handle func(*intakeDelivery, intakeMessage),
) heldDurable {
	return heldDurable{
		nats: natsClient, leases: leases, holder: uuid.New(), throttle: &bindThrottle{},
		config: config, name: config(tuning).Durable, tuning: tuning, key: key, handle: handle,
		clock: tuning.clock, holdClock: clock.Real(),
	}
}

type intakeClock interface {
	pageClock
	Now() time.Time
	NewTimer(d time.Duration) clock.Timer
	AfterFunc(d time.Duration, f func()) clock.Timer
	WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc)
}

const intakeHoldLost = "dispatch delivery: the intake's hold is lost; it stops delivering"

const takeOverStepRetried = "dispatch delivery: take-over step failed; trying it again"

var takeOverBackoff = retry.Backoff{Base: takeOverFirstRetry, Cap: takeOverLastRetry}

func (d *heldDurable) run(ctx context.Context) {
	stopping, arm, release := clock.Outlast(d.clock, ctx, d.tuning.stopBudget)
	defer release()
	defer func() {
		arm()
		d.stop(stopping)
	}()
	_, renew, poll := d.tuning.holdSchedule()
	binds := clock.NewTicker(d.holdClock, cmp.Or(d.bindEvery, poll), false)
	defer binds.Stop()
	checks := clock.NewTicker(d.holdClock, renew, false)
	defer checks.Stop()
	lapse := d.holdClock.NewTimer(time.Hour)
	lapse.Stop()
	defer lapse.Stop()
	attempt := func() bool {
		if d.subject != "" {
			return false
		}
		d.runBeforeAttempt()
		switch left := d.attempt(ctx); {
		case left > 0:
			lapse.Reset(left)
		case d.hold != nil:
			lapse.Stop()
		}
		return true
	}
	if attempt() {
		d.tuning.runAfterAttempt(d)
	}
	d.finishFirstAttempt()
	for {
		var lost <-chan struct{}
		if d.hold != nil {
			lost = d.hold.Lost()
		}
		select {
		case <-ctx.Done():
			return
		case <-binds.C():
			binds.Took()
			tried := attempt()
			binds.Next()
			if tried {
				d.tuning.runAfterAttempt(d)
			}
		case <-lapse.C():
			if attempt() {
				d.tuning.runAfterAttempt(d)
			}
		case <-checks.C():
			checks.Took()
			d.check(ctx)
			checks.Next()
			d.tuning.runAfterCheck()
		case <-lost:
			d.letGoOfLostHold()
		}
	}
}

// letGoOfLostHold stops the delivering of a durable whose hold is lost, and forgets its hold, its
// subscription and its floor sample, so the next attempt takes the hold again.
func (d *heldDurable) letGoOfLostHold() {
	d.tuning.log.Warn(intakeHoldLost, "name", d.name)
	d.endWorkUnderHold()
	d.stopDeliveringWithin(intakeHoldMargin)
	d.hold, d.settled, d.subject = nil, nil, ""
	d.forgetAckFloor()
}

func (d *heldDurable) stopDeliveringWithin(budget time.Duration) {
	ctx, cancel := d.holdClock.WithTimeout(context.Background(), budget)
	defer cancel()
	d.StopDelivering(ctx)
}

func (d *heldDurable) finishFirstAttempt() {
	if d.firstAttempt != nil {
		close(d.firstAttempt)
		d.firstAttempt = nil
	}
}

func (d *heldDurable) attempt(ctx context.Context) (left time.Duration) {
	if d.hold == nil {
		if left = d.takeHold(ctx); d.hold == nil {
			return left
		}
	}
	info, err := d.lookupDurable(ctx)
	if err == nil {
		d.finishFirstAttempt()
	}
	if !d.prepareHoldWork(ctx) || d.reportIntakeGrantDenial(err) {
		return 0
	}
	if err == nil {
		if d.boundElsewhere(info) {
			return 0
		}
	}
	duty.Exclusive(ctx, d.tuning.log, d.leases, consumerLease(d.name), time.Time{}, 0, d.takeOver)
	return 0
}

func (d *heldDurable) prepareHoldWork(ctx context.Context) bool {
	if d.workUnderHold == nil || d.holdWork != nil && d.holdWork.Err() == nil {
		return true
	}
	d.endWorkUnderHold()
	bounded, cancel := d.withinHold(ctx, intakeHoldRenew)
	defer cancel()
	fence, err := duty.AdvanceGeneration(bounded, d.leases, intakeHoldName(d.name))
	if err != nil {
		d.tuning.log.Error("dispatch delivery: fence the work under the hold", "name", d.name, "error", err)
		return false
	}
	held, cancelHeld := untilLost(ctx, d.hold)
	working, cancelWork := duty.WithFence(held, fence)
	d.holdWork, d.hadGeneration = working, !fence.FirstGeneration()
	d.stopHoldWork = func() {
		cancelWork()
		cancelHeld()
	}
	d.workUnderHold(working)
	return true
}

func (d *heldDurable) endWorkUnderHold() {
	if d.stopHoldWork != nil {
		d.stopHoldWork()
		d.holdWork, d.stopHoldWork = nil, nil
	}
}

func (d *heldDurable) lookupDurable(ctx context.Context) (*natsgo.ConsumerInfo, error) {
	bounded, cancel := d.withinHold(ctx, intakeHoldRenew)
	defer cancel()
	lookup, _ := clock.WithShownDeadline(bounded)
	return onConnection(lookup, d.nats, d.consumerInfo)
}

func (d *heldDurable) withinHold(parent context.Context, within time.Duration) (context.Context, context.CancelFunc) {
	deadline := d.holdClock.Now().Add(within)
	if d.hold != nil {
		if lost := d.hold.Deadline(); lost.Before(deadline) {
			deadline = lost
		}
	}
	return d.holdClock.WithDeadline(parent, deadline)
}

func (d *heldDurable) reportStandby(name, message string) {
	d.tuning.runBeforeStandbyReport(d.throttle)
	d.throttle.reportStandby(d.tuning.log, name, message)
}

const heldElsewhere = "dispatch delivery: NATS consumer held by another process; standing by"

const holdChangedSinceRead = "dispatch delivery: the NATS consumer's hold changed between this intake's read and its take; standing by"

func (d *heldDurable) takeHold(ctx context.Context) (left time.Duration) {
	holdName := intakeHoldName(d.name)
	bounded, cancel := d.tuning.aroundTake(d.holdClock).WithTimeout(ctx, intakeHoldRenew)
	defer cancel()
	token, left, err := duty.HoldToken(bounded, d.leases, holdName)
	switch {
	case err != nil:
		if ctx.Err() == nil {
			d.tuning.log.Error("dispatch delivery: read the intake's hold", "name", d.name, "hold", holdName, "error", err)
		}
		return 0
	case left > 0:
		d.reportStandby(d.name, heldElsewhere)
		return left
	}
	recorded := parseIntakeHoldToken(token)
	if !d.authorityOnShared && d.narrowsAuthorityScope(recorded.scope) {
		d.reportStandby(d.name, authorityScopeNotDrained)
		return 0
	}
	ttl, renew, _ := d.tuning.holdSchedule()
	hold, err := duty.TryHold(bounded, d.leases, holdName, d.holder, duty.HoldOptions{
		TTL: ttl, Renew: renew, Margin: intakeHoldMargin, Token: token, CompareToken: true, Logger: d.tuning.log,
		Clock: d.holdClock,
	})
	if err != nil {
		if ctx.Err() == nil {
			d.tuning.log.Error("dispatch delivery: take the intake's hold", "name", d.name, "hold", holdName, "error", err)
		}
		return 0
	}
	if hold == nil {
		d.reportStandby(d.name, holdChangedSinceRead)
		return 0
	}
	d.hold, d.settled, d.recorded = hold, new(atomic.Bool), recorded
	d.tuning.log.Info("dispatch delivery: took the intake's hold", "name", d.name, "hold", holdName)
	return 0
}

func (d *heldDurable) boundElsewhere(info *natsgo.ConsumerInfo) bool {
	if !info.PushBound || info.Config.DeliverSubject == d.recorded.subject {
		return false
	}
	d.reportStandby(info.Config.Durable, "dispatch delivery: NATS consumer bound to a process that holds no hold; standing by until it lets go")
	return true
}

func (d *heldDurable) holds() bool {
	return d.hold != nil && d.holdClock.Now().Before(d.hold.Deadline())
}

const durableDeliversElsewhere = "dispatch delivery: the NATS consumer no longer delivers to this intake; it stops delivering"

const durableLost = "dispatch delivery: the NATS consumer this intake had bound is gone; the next take-over creates it again at start_seq"

const handlingFenced = "dispatch delivery: the hold's generation moved past this intake's while it still holds the hold; it stops delivering, and the next take-over advances the generation again"

func (d *heldDurable) fenced() bool {
	d.mu.Lock()
	delivery := d.delivering
	d.mu.Unlock()
	return delivery != nil && fencedOut(delivery.handling)
}

func fencedOut(ctx context.Context) bool {
	return errors.Is(context.Cause(ctx), duty.ErrFenced)
}

func (d *heldDurable) check(ctx context.Context) {
	if d.subject == "" {
		d.tuning.metrics.ackFloorAge(d.name, 0)
		return
	}
	if d.refreshPeer != nil {
		d.refreshPeer(ctx)
	}
	info, err := d.lookupDurable(ctx)
	if err != nil {
		d.tuning.metrics.noFloorAge(d.name)
	}
	switch {
	case errors.Is(err, natsgo.ErrConsumerNotFound):
		d.recordLoss(ctx)
	case err != nil:
		return
	case info.Config.DeliverSubject == d.subject:
		if !deliveredNothing(info) {
			d.resumeAt = bus.AckFloor(consumerPosition(info)) + 1
			d.recordFloor(ctx)
		}
		d.observeAckFloor(ctx, info)
		switch {
		case d.fenced():
			if d.holds() {
				d.tuning.log.Warn(handlingFenced, "name", d.name)
			}
		case !d.onFallback || d.refusalFresh():
			return
		default:
			d.tuning.log.Info(fallbackRetried, "name", d.name, "generation", consumerConfigGeneration)
		}
	default:
		d.tuning.log.Warn(durableDeliversElsewhere, "name", d.name)
		d.tuning.metrics.noFloorAge(d.name)
	}
	d.stopDeliveringWithin(intakeHoldRenew)
	d.subject = ""
}

// observeAckFloor sets the durable's floor-age gauge from a check's ConsumerInfo: the time since the
// stream stored the oldest message the durable waits on (oldestWaiting), by the hold's clock, and 0
// while no message waits for its acknowledgement. The time is the stream's, so the first check of a
// subscription this process has just taken over reports the whole wait. A read of that message
// that fails, or that finds none while the durable reports messages pending, gives no sample, as a
// check whose read of the durable fails does (check): the gauge then shows no series for the
// durable rather than a sample of a check before. Its limit: the age is this process's clock less
// the NATS server's, so a skew between the two moves it by as much.
func (d *heldDurable) observeAckFloor(ctx context.Context, info *natsgo.ConsumerInfo) {
	if info.NumAckPending == 0 {
		d.tuning.metrics.ackFloorAge(d.name, 0)
		return
	}
	stored, found, err := d.oldestWaiting(ctx, info)
	if err != nil || !found {
		d.tuning.metrics.noFloorAge(d.name)
		return
	}
	d.tuning.metrics.ackFloorAge(d.name, max(d.holdClock.Now().Sub(stored), 0))
}

type storedAfterFloor struct {
	at    time.Time
	found bool
}

// oldestWaiting reads when the stream stored the oldest message the durable waits on: the first
// message the stream holds after the durable's ack floor under the durable's filters
// (bus.Client.FirstStoredAfter), within intakeHoldRenew and the hold. It reads by filter, not the
// sequence after the floor: the server does not move a filtered durable's floor past messages of
// other subjects it was not woken for, so the sequence after the floor can be another subject's
// older message. A message after the floor that is gone from the stream is skipped the same way.
// Its limits: it reads after the durable's ConsumerInfo, not as one snapshot with it, so an
// acknowledgement, a purge or a new stream between the two reads can make it name a later message;
// and it takes the earliest time among each filter's first message, so a step of the server's clock
// between those messages can make it name one that is not the first by sequence. Its cost: one
// stored-message read per filter of the durable, on each check that sees a message wait.
func (d *heldDurable) oldestWaiting(ctx context.Context, info *natsgo.ConsumerInfo) (time.Time, bool, error) {
	bounded, cancel := d.withinHold(ctx, intakeHoldRenew)
	defer cancel()
	read, _ := clock.WithShownDeadline(bounded)
	oldest, err := onConnection(read, d.nats, func(call context.Context) (storedAfterFloor, error) {
		at, found, err := d.nats.FirstStoredAfter(call, info.AckFloor.Stream, durableFilters(info.Config))
		return storedAfterFloor{at: at, found: found}, err
	})
	return oldest.at, oldest.found, err
}

// durableFilters are the subjects a durable's config takes: its filters, or the whole stream.
func durableFilters(config natsgo.ConsumerConfig) []string {
	switch {
	case len(config.FilterSubjects) > 0:
		return config.FilterSubjects
	case config.FilterSubject != "":
		return []string{config.FilterSubject}
	}
	return []string{">"}
}

// forgetAckFloor sets the durable's floor-age gauge to 0, for a process that no longer delivers the
// durable: it stopped, or it lost its hold.
func (d *heldDurable) forgetAckFloor() {
	d.tuning.metrics.ackFloorAge(d.name, 0)
}

func (d *heldDurable) recordFloor(ctx context.Context) {
	if d.resumeAt <= d.recorded.start {
		return
	}
	floor := d.recorded
	floor.start = d.resumeAt
	write, end := d.withinHold(ctx, intakeHoldRenew)
	defer end()
	if err := d.hold.SetToken(write, floor.String()); err != nil {
		d.tuning.log.Warn("dispatch delivery: record the NATS consumer's floor", "name", d.name, "start_seq", d.resumeAt, "error", err)
		return
	}
	d.recorded = floor
}

func (d *heldDurable) recordLoss(ctx context.Context) {
	d.tuning.log.Error(durableLost, "name", d.name, "start_seq", d.resumeAt)
	pending := d.recorded
	pending.start = d.resumeAt
	if err := d.hold.SetToken(ctx, pending.String()); err != nil {
		d.tuning.log.Error("dispatch delivery: record the lost NATS consumer's start", "name", d.name, "start_seq", d.resumeAt, "error", err)
	}
	d.recorded = pending
}

func (d *heldDurable) stop(ctx context.Context) {
	d.endWorkUnderHold()
	d.StopDelivering(ctx)
	d.forgetAckFloor()
	if d.hold == nil {
		return
	}
	hold, lapse := d.hold, d.recorded.start != 0 || d.recorded.scope != ""
	d.hold, d.settled, d.subject = nil, nil, ""
	d.mu.Lock()
	delivery := d.delivering
	d.mu.Unlock()
	if d.handBacksReached(ctx, delivery, hold) {
		delivery.markSettled()
		d.releaseHold(hold, lapse)
		return
	}
	select {
	case <-hold.Lost():
	default:
		d.tuning.log.Warn(intakeHoldFinalizing, "name", d.name)
		d.finalizers.Add(1)
		go func() {
			defer d.finalizers.Done()
			d.finalizeHandBacks(delivery, hold, lapse)
		}()
	}
}

const intakeHoldFinalizing = "dispatch delivery: the stop has not confirmed that what it handed back and acknowledged reached NATS, so the intake keeps its hold renewing"

func (d *heldDurable) finalizeHandBacks(delivery *intakeDelivery, hold *duty.Hold, lapse bool) {
	select {
	case <-delivery.handBacksLanded():
	case <-hold.Lost():
		return
	}
	retry := clock.NewTicker(d.holdClock, intakeFlushWait, false)
	defer retry.Stop()
	for settled := d.handBacksSettled(); !settled; {
		select {
		case <-hold.Lost():
			return
		case <-retry.C():
			retry.Took()
		}
		if settled = d.handBacksSettled(); !settled {
			retry.Next()
		}
	}
	d.tuning.runBeforeRelease()
	select {
	case <-hold.Lost():
	default:
		delivery.markSettled()
		d.releaseHold(hold, lapse)
	}
}

const intakeHandBacksSevered = "dispatch delivery: the intake's hold is lost with a hand-back NATS may not have yet, so its connection is severed and the hand-back never reaches the durable the next holder takes over"

func (d *heldDurable) severHandBacks() {
	d.tuning.log.Warn(intakeHandBacksSevered, "name", d.name)
	d.nats.Sever()
}

func (d *heldDurable) watchLoss(delivery *intakeDelivery, hold *duty.Hold) {
	defer d.lossWatchers.Add(-1)
	select {
	case <-hold.Lost():
		d.lostWith(delivery, nil)
		return
	case <-delivery.sealedSignal:
	}
	if !delivery.handedBack() {
		return
	}
	retry := clock.NewTicker(d.holdClock, intakeFlushWait, false)
	defer retry.Stop()
	for flushes := 0; ; flushes++ {
		confirming := d.confirmHandBacks(delivery)
		select {
		case <-hold.Lost():
			d.lostWith(delivery, confirming)
			return
		case settled := <-confirming:
			if settled {
				select {
				case <-hold.Lost():
					d.lostWith(delivery, nil)
				default:
				}
				return
			}
		}
		if flushes > 0 {
			retry.Next()
		}
		select {
		case <-hold.Lost():
			d.lostWith(delivery, nil)
			return
		case <-retry.C():
			retry.Took()
		}
	}
}

func (d *heldDurable) lostWith(delivery *intakeDelivery, confirming <-chan bool) {
	if delivery.settledBeforeRelease() {
		return
	}
	delivery.seal()
	if !delivery.handedBack() {
		return
	}
	if confirming == nil {
		confirming = d.confirmHandBacks(delivery)
	}
	wait := d.holdClock.NewTimer(intakeFlushWait)
	defer wait.Stop()
	select {
	case settled := <-confirming:
		if settled {
			return
		}
	case <-wait.C():
	}
	d.severHandBacks()
}

func (d *heldDurable) confirmHandBacks(delivery *intakeDelivery) <-chan bool {
	confirmed := make(chan bool, 1)
	go func() {
		<-delivery.handBacksLanded()
		confirmed <- d.handBacksSettled()
	}()
	return confirmed
}

func (d *heldDurable) waitFinalizers() { d.finalizers.Wait() }

func (d *heldDurable) releaseHold(hold *duty.Hold, lapse bool) {
	release := hold.Release
	if lapse {
		release = hold.Lapse
	}
	releasing, cancel := d.holdClock.WithTimeout(context.Background(), intakeHoldRenew)
	defer cancel()
	if err := release(releasing); err != nil {
		d.tuning.log.Error("dispatch delivery: release the intake's hold", "name", d.name, "error", err)
	}
}

func (d *heldDurable) handBacksReached(ctx context.Context, delivery *intakeDelivery, hold *duty.Hold) bool {
	if delivery == nil || !delivery.handedBack() {
		return d.flushHandBacks()
	}
	landed := delivery.handBacksLanded()
	select {
	case <-landed:
	case <-hold.Lost():
	case <-ctx.Done():
	}
	select {
	case <-landed:
	default:
		return false
	}
	return d.flushHandBacks()
}

func (d *heldDurable) flushHandBacks() bool {
	flushing, cancel := clock.WithShownTimeout(d.holdClock, context.Background(), intakeFlushWait)
	defer cancel()
	settled, _, _ := bus.Bounded(flushing, nil, func() (bool, error) { return d.handBacksSettled(), nil })
	return settled
}

func (d *heldDurable) handBacksSettled() bool {
	return d.nats.ConfirmMarked(intakeFlushWait)
}

const intakeFlushWait = time.Second
