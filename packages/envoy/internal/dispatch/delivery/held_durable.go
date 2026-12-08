package delivery

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
)

// durableBindInterval is how often an intake that does not deliver tries for its durable's hold,
// and for the durable under it, on the hold's clock (heldDurable.holdClock). It is
// cmd/listener/durable.go's interval: a standby polls every two seconds, so it takes the durable
// over within one interval of the holder releasing its hold, and within one interval of the hold's
// lapse when the holder dies (intakeHoldTTL).
//
// Unlike the listener, which gives up at its durableBindDeadline and exits so the runtime starts
// it again, Dispatch's standby polls for the life of the process: there is no deadline and no
// exit. A durable another envoy-dispatch process holds is not a failed start but the ordinary
// state of every process but one, which has every other thing a Dispatch server does to get on
// with meanwhile.
const durableBindInterval = 2 * time.Second

// standbyLogEvery bounds how often one intake says it is standing by for its durable. The first
// refusal is logged as it happens, so an operator sees at once which process stood by and why;
// the hold is then tried every durableBindInterval, and an unthrottled line would be 1,800 an hour
// per durable, each saying exactly what the first said.
const standbyLogEvery = 30 * time.Second

// The hold a process delivers from a durable under (intakeHoldName, duty.Hold): it lasts
// intakeHoldTTL on the database's clock after each renewal, is renewed every intakeHoldRenew, and
// reports itself lost intakeHoldMargin before it lapses, so the holder stops delivering before any
// standby can take it. A holder that dies is replaced within intakeHoldTTL plus one
// durableBindInterval. The holder checks that the durable still delivers to it on the same
// interval it renews (heldDurable.check).
const (
	intakeHoldTTL    = 15 * time.Second
	intakeHoldRenew  = 5 * time.Second
	intakeHoldMargin = 2 * time.Second
)

func intakeHoldName(durable string) string { return "delivery-intake-" + durable }

// intakeHoldToken is what an intake's hold records as its token:
//
//   - subject, the deliver subject the last holder made the durable deliver to, which tells the
//     next holder whether a binding it finds is a holder's (heldDurable.boundElsewhere);
//   - start, the stream sequence a take-over that deleted the durable creates it again at, or 0
//     for none. A take-over records it before its delete and clears it once its create succeeds.
//     What a take-over that never creates the durable again leaves in the row, and who reads
//     that start next, is on heldDurable.finishTakeOver. A holder that stops with the start set
//     lapses its hold rather than deleting the row (heldDurable.stop), so the next holder still
//     reads it.
//
// The token is the subject alone, or the subject followed by intakeHoldTokenStart and the
// sequence in decimal. A deliver subject holds no space, so the two never mix. A token of any
// other shape reads as a subject alone.
type intakeHoldToken struct {
	subject string
	start   uint64
}

const intakeHoldTokenStart = " start="

func (t intakeHoldToken) String() string {
	if t.start == 0 {
		return t.subject
	}
	return t.subject + intakeHoldTokenStart + strconv.FormatUint(t.start, 10)
}

func parseIntakeHoldToken(token string) intakeHoldToken {
	subject, start, found := strings.Cut(token, intakeHoldTokenStart)
	if !found {
		return intakeHoldToken{subject: token}
	}
	sequence, err := strconv.ParseUint(start, 10, 64)
	if err != nil || sequence == 0 {
		return intakeHoldToken{subject: token}
	}
	return intakeHoldToken{subject: subject, start: sequence}
}

// DurableLeases is the pool a held durable takes its hold and consumer lease on and renews the hold
// through: the reservation ReserveDurableLeases makes of store.Pool.Leases, which StartIntakes hands
// each intake and a held durable outside this package (NewHeldDurable) takes from its own. A
// *pgxpool.Pool is both.
type DurableLeases interface {
	duty.Leases
	duty.Holds
}

// consumerLease names the lease every change to one durable runs under: this build's take-over
// (heldDurable.takeOver), and the configuration reconciliation of the build before holds, whose
// processes still run during a rolling release and take the same lease. So the two never delete,
// create or update one durable at once.
//
// The name carries the durable because that, and only that, is what the exclusion is about: two
// processes over one durable. One name over both delivery durables coupled two independent
// reconciliations, and INFRA-66 measured what that cost against a real nats-server and the real
// envoy-dispatch binary, with the Dispatch user denied exactly
// $JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.delivery-events.> (envoy-infra's live row "without
// the delivery consumer create Dispatch leaves only that intake unbound"). A denied AddConsumer
// drew no reply at all then, so the create blocked for the client's whole JetStream MaxWait -- 10 s
// (internal/bus/nats.go, nats.MaxWait) -- and the lease was held for every second of it; it now
// ends as the server's refusal arrives (internal/bus/refusal_reads.go), and a take-over step the
// grant refuses is not tried again (retryHeld), so the lease is released within milliseconds,
// while a change that is stuck some other way still holds its lease for as long as it takes. The
// events intake took the lease again on its next durableBindInterval poll and held it for another
// 10 s, round after round:
//
//	17:57:16.232 ERROR dispatch delivery: create NATS consumer name=delivery-events error="context deadline exceeded"
//	17:57:16.232 INFO  dispatch duty: leased pass ran  lease=delivery-consumers
//	17:57:26.235 ERROR dispatch delivery: create NATS consumer name=delivery-events error="context deadline exceeded"
//	17:57:26.236 INFO  dispatch duty: leased pass ran  lease=delivery-consumers
//
// Under that one name the job intake, whose own durable is created by a pass under the same lease,
// could only get in during the milliseconds between those holds: in CI's run of that row it never
// did, and the row failed with "consumer delivery-jobs was not push-bound within 20s". A lease per
// durable keeps a stuck change to the durable it is stuck on.
func consumerLease(durable string) string { return "delivery-consumer-" + durable }

// bindThrottle is one intake's own standby-log state for its own durable: when it last said it
// was standing by for it, and why. Per intake rather than a package-global map keyed by consumer
// name, because an intake is exactly what the window is about -- one process's repeated polls of
// one durable -- and a global outlives the durable it throttles: a second intake of the same name
// would stand by silently for a durable it has said nothing about.
type bindThrottle struct {
	mu sync.Mutex
	// standby is when the last standby line was logged and standbyReason the message it carried,
	// so a change of state -- the hold going from another process's to a binding no hold recorded
	// -- is said at once rather than waiting out the window of the line before it.
	standby       time.Time
	standbyReason string
}

// reportStandby logs message at INFO to logger, the intake's -- this durable is not this
// process's to deliver from yet, for the reason message names -- unless this intake logged that
// same message within standbyLogEvery.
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

// heldDurable is one intake's delivery from its durable, which it does only while it holds the
// durable's hold (intakeHoldName), so that of every envoy-dispatch process -- of this build and of
// the build before it, during a rolling release -- one delivers from the durable at a time:
//
//   - A standby tries for the hold every durableBindInterval and takes it when no holder holds it
//     live: released, lapsed, or never taken.
//   - Under the hold, and under the durable's consumer lease, it takes the durable over
//     (takeOver): it records the stream sequence after the durable's ack floor in the hold's
//     token, deletes the durable, subscribes to a fresh deliver subject, creates the durable again
//     at that sequence on that subject, and records the subject alone as the hold's token
//     (intakeHoldToken). The delete and create, rather than an update of the deliver subject,
//     redeliver a dead holder's unacked messages at once and fence the holder off: a
//     subscription its client sends again after a reconnect is on a subject the durable no
//     longer delivers to.
//     nats-server refuses that update anyway while the old subject still has interest, which a
//     dead connection keeps for minutes; a delete has no such check. Subscribing before the
//     create leaves the durable push-bound from the moment it exists. A durable bound to a
//     subject no hold recorded is a process of the build before holds, which binds by lookup and
//     holds nothing: it is never taken from it, and the take-over waits until it lets go.
//   - The holder stops delivering at once when its hold is lost, and when its check finds the
//     durable delivering to another subject (check); it does not handle a message it is handed
//     once its hold's loss deadline has passed, and leaves it with the durable rather than
//     answering for it (intakeDelivery.receive, intakeDelivery.handBack). A hand-back it began
//     that may still reach the server when the hold is lost has its connection severed, before
//     any standby can recreate the durable, by a watcher of the hold of its own (watchLoss).
//   - When its process stops, it stops delivering and hands back every message it was delivered
//     and did not handle. Once no hand-back can begin any more (intakeDelivery.seal) and every one
//     that began reached the server, it releases the hold (stop), so a standby takes over at once
//     and is redelivered those messages within seconds rather than after the ack wait. A stop with
//     a hand-back still pending, or whose flush cannot confirm the hand-backs reached the server,
//     keeps the hold renewing until they have, or until its connection has closed, and releases it
//     only then (finalizeHandBacks); a hold lost meanwhile severs that connection instead
//     (severHandBacks).
//
// The run loop owns hold, recorded, subject and resumeAt; mu guards delivering, which
// StopDelivering reads from any goroutine.
type heldDurable struct {
	nats   *bus.Client
	leases DurableLeases
	// holder names this intake in its hold's row: each intake draws one as it is built.
	holder uuid.UUID
	// throttle is this intake's own standby-log state (bindThrottle).
	throttle *bindThrottle
	// config is the durable's config in this build, timed by tuning; each call draws a fresh
	// deliver subject.
	config func(*intakeTuning) natsgo.ConsumerConfig
	// name is the durable's name: config's Durable, which every call returns alike.
	name string
	// tuning is what this intake times its work by and the steps a test hooks (intakeTuning),
	// shared with every delivery it makes.
	tuning *intakeTuning
	// key reads whether this intake wants a message at all and the key whose goroutine handles it
	// (intakeKey for the delivery intake, jobKey for the job intake).
	key func(*natsgo.Msg) (string, *contracts.Envelope, bool)
	// handle handles one message on its key's goroutine and answers it there, under the delivery
	// it arrived on: that is what carries the handler's context and what says whether an answer
	// of the handler's own is still the hold's to make (intakeDelivery.mayAnswer).
	handle func(delivery *intakeDelivery, message intakeMessage)

	// hold is the durable's hold while this intake holds it.
	hold *duty.Hold
	// settled is hold's settlement, made with it (takeHold) and shared by every delivery made under
	// it (intakeDelivery.markSettled).
	settled *atomic.Bool
	// recorded is the token the hold's row records (intakeHoldToken): the deliver subject the last
	// holder made the durable deliver to, which may be this intake's own, and the start a take-over
	// that deleted the durable and did not create it again recorded.
	recorded intakeHoldToken
	// subject is the deliver subject this intake delivers at, and empty while it delivers nothing.
	subject string
	// resumeAt is the stream sequence the durable this intake bound is created again at if it is
	// lost outside a take-over (check): the start it was created at, and then the sequence after
	// the ack floor each check reads of it (bus.AckFloor). 0 is no start known, while this intake
	// has bound nothing or created the durable with none.
	resumeAt uint64
	// subscribing, when not nil, is the owner's callback for each subscription subscribe makes: it
	// runs before the subscription is sent, so before the server can deliver it a message, and the
	// owner starts again there what it keeps for one subscription. The subscription before it was
	// stopped by then, and handed back or dropped what still waited on its keys (StopDelivering).
	// The two intakes of this package set none; a held durable outside it names one
	// (NewHeldDurable).
	subscribing func()
	// bound, when not nil, is the owner's take-over callback: it runs on the run loop once each
	// take-over has bound the durable, with the subject recorded and the subscription delivering,
	// so work it queues on a key (HeldDurable.Queue) runs on that subscription's keyed runner. The
	// two intakes of this package set none; a held durable outside it names one (NewHeldDurable).
	bound func()
	// boundHook, when not nil, runs once a take-over has bound the durable, before the take-over
	// returns. It is nil outside tests: a test sets it to hold a take-over that has bound the
	// durable until past Run's ctx's end.
	boundHook func()
	// refusals, when not nil, is how this durable waits out its grant's refusal of a take-over
	// call (WithRefusalWait, refused). It is nil for the two intakes here.
	refusals *refusalWait
	// clock is the time this intake's own deadlines and waits run on (intakeClock): its stop's
	// deadline (stopContext), each message's handling deadline (Intake.deliver), the stop's wait for
	// its drain (intakeDelivery.clock), the job intake's bursts and reads (JobIntake.schedule,
	// JobIntake.fire), and the waits between the tries of the GitHub page reads its handlers make
	// (readGitHubPage). The clock of the intakes' tuning (intakeTuning.clock), which newHeldDurable
	// gives it: clock.Real in production, or a test's clocktest.Fake, set on the tuning or here
	// before Run, on which each of them ends only where the test moves it.
	clock intakeClock
	// holdClock is the time this intake reads and bounds its hold on: its tries for the hold every
	// durableBindInterval and its checks of the durable every intakeHoldRenew (run), the bound of each call
	// it makes of the hold or of the durable's state (takeHold, lookupDurable, releaseHold), the hold's
	// renewals and its loss deadline (duty.HoldOptions.Clock, duty.Hold.Deadline), every reading of
	// whether it still holds the hold (holds, intakeDelivery.holdCovers, retryHeld), the budget its
	// handlers are given when the hold is lost or the durable is found elsewhere
	// (stopDeliveringWithin), the take-over's bound and its waits between tries (finishTakeOver,
	// retryHeld), and the flushes that confirm its hand-backs, the waits between them and their bounds
	// (finalizeHandBacks, watchLoss, lostWith, flushHandBacks). clock.Real, which newHeldDurable gives
	// it, and a test's clocktest.Fake, set before Run. Whether another process may take the hold is
	// the database's clock either way: the hold's row lapses intakeHoldTTL after its last renewal on
	// the database's now() (duty.TryHold), which no Go clock moves.
	holdClock clock.Clock

	mu sync.Mutex
	// delivering is the latest subscription subscribe made, which StopDelivering stops.
	delivering *intakeDelivery
	// finalizers keep a stopped hold renewing while a hand-back still can reach NATS. The caller
	// that closes d.nats waits for them after that close, while its database pool is still open
	// (waitFinalizers).
	finalizers sync.WaitGroup
	// lossWatchers counts this intake's loss watchers still running (watchLoss): subscribe raises it
	// as it starts one, before the watcher's goroutine runs, and the watcher lowers it as it returns.
	// Nothing in production reads it. A test reads it to require that a watcher ends with its
	// delivery's hand-backs and not with the hold, counting this intake's watchers alone rather than
	// every goroutine of the process.
	lossWatchers atomic.Int32
}

// newHeldDurable builds the delivery from config's durable on natsClient, taking its hold and
// consumer lease on leases, routing each message by key and handing it to handle, timed by tuning,
// with its own deadlines on tuning's clock (clock) and its hold on the real one (holdClock).
func newHeldDurable(tuning *intakeTuning, natsClient *bus.Client, leases DurableLeases, config func(*intakeTuning) natsgo.ConsumerConfig,
	key func(*natsgo.Msg) (string, *contracts.Envelope, bool), handle func(*intakeDelivery, intakeMessage),
) heldDurable {
	return heldDurable{
		nats: natsClient, leases: leases, holder: uuid.New(), throttle: &bindThrottle{},
		config: config, name: config(tuning).Durable, tuning: tuning, key: key, handle: handle,
		clock: tuning.clock, holdClock: clock.Real(),
	}
}

// intakeClock is the time an intake's own deadlines and waits run on (heldDurable.clock), a
// narrowing of clock.Clock: clock.Real in production and a test's clocktest.Fake. The job intake
// arms a read for a moment as the wait from the clock's present at the arm (JobIntake.schedule),
// a handler's deadline and a read's are the clock's (Intake.deliver, JobIntake.fire), and so are
// the waits between a page read's tries (pageClock) and the stop's wait for its drain
// (intakeDelivery.awaitDrain), so a test moves time past each rather than waiting it out. A call's
// wait for NATS runs on a clock of the same kind, the tuning's own (intakeTuning.callClock).
type intakeClock interface {
	pageClock
	Now() time.Time
	NewTimer(d time.Duration) clock.Timer
	AfterFunc(d time.Duration, f func()) clock.Timer
	WithTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc)
}

// intakeHoldLost is the line of an intake whose durable's hold is no longer its own, so it stops
// delivering (run).
const intakeHoldLost = "dispatch delivery: the intake's hold is lost; it stops delivering"

// takeOverStepRetried is the line of a take-over step retryHeld tries again.
const takeOverStepRetried = "dispatch delivery: take-over step failed; trying it again"

// run delivers from the durable while this intake holds its hold, and stands by for it otherwise,
// until ctx ends; then it stops delivering and releases the hold (stop), under the one stop
// deadline armed on the intake's clock (stopContext), so a take-over under way at that moment spends
// that budget rather than starting one of its own. The deadline is armed once, by whichever comes
// first, ctx's end or run's own call of arm as its stop begins, so the stop never begins unarmed:
// production's budget is intakeStopBudget from ctx's end, give or take the moment between that end
// and run's read of it. A stop that ends before its deadline leaves the armed timer behind, which
// later calls a cancel that release has already run.
//
// At once and each durableBindInterval while it delivers nothing, it tries for the hold and the
// durable (attempt), unless WithRefusalWait is waiting out its grant's refusal (waitsOutRefusal);
// each intakeHoldRenew while it delivers, it checks the durable still delivers to it (check); and
// the moment its hold is lost it stops delivering. The tries and checks tick on the hold's clock
// (holdClock), each on a clock.Ticker whose next tick is armed once the work before it is done.
//
// A test's hook on the tuning, when one is set, runs once a try (attempted) or a check (checked) has
// ended and the tick after it is armed; the try as the loop starts runs it as it ends, since the tick
// after it was armed as the ticker was made. So a row that moves a fake hold clock on the hook moves
// it past an armed tick, which fires. A hook run before the arm would let that move land between
// clock.Ticker.Next's read of the clock and its arm, which arms the tick one interval past the
// moment the row moved to, and the row would wait for a try or a check that never comes.
func (d *heldDurable) run(ctx context.Context) {
	// Made before the first attempt, so ctx's end arms the stop's deadline while a take-over is
	// still under way -- a standby's poll, whose JetStream calls take their own time -- and that
	// take-over spends the stop's budget rather than starting it late.
	stopping, arm, release := stopContext(ctx, d.clock, d.tuning.stopBudget)
	defer release()
	defer func() {
		arm()
		d.stop(stopping)
	}()
	binds := clock.NewTicker(d.holdClock, durableBindInterval, false)
	defer binds.Stop()
	checks := clock.NewTicker(d.holdClock, intakeHoldRenew, false)
	defer checks.Stop()
	// attempt tries for the hold and the durable while this intake delivers nothing, and reports
	// whether it tried.
	attempt := func() bool {
		if d.subject != "" || d.waitsOutRefusal() {
			return false
		}
		d.attempt(ctx)
		return true
	}
	// attempted runs the tuning's attempted hook, when a test set one, for a try that has ended.
	attempted := func() {
		if hook := d.tuning.attempted.Load(); hook != nil {
			(*hook)(d)
		}
	}
	if attempt() {
		attempted()
	}
	for {
		// lost stays nil, and so never ready, while this intake holds no hold.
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
				attempted()
			}
		case <-checks.C():
			checks.Took()
			d.check(ctx)
			checks.Next()
			if hook := d.tuning.checked.Load(); hook != nil {
				(*hook)()
			}
		case <-lost:
			d.tuning.log.Warn(intakeHoldLost, "name", d.name)
			// The hold lasts intakeHoldMargin longer on the database's clock, so a handler that
			// finishes within it finished while the hold still held; the rest are given up,
			// since another process may take the hold from that moment. The delivery's loss
			// watcher seals it and settles its hand-backs meanwhile (watchLoss), on a goroutine
			// of its own, so nothing this loop waits for can delay that.
			d.stopDeliveringWithin(intakeHoldMargin)
			d.hold, d.settled, d.subject = nil, nil, ""
		}
	}
}

// stopDeliveringWithin stops this intake's subscription, giving the handlers still running budget
// to finish and be acknowledged before it gives them up (StopDelivering). The budget runs on the
// hold's clock (holdClock), as the hold's loss deadline and the check that call it do, so a test
// moves a fake past it rather than waiting it out. It runs on a context of its own, so a stop of the
// process does not cut the hand-back short.
func (d *heldDurable) stopDeliveringWithin(budget time.Duration) {
	ctx, cancel := d.holdClock.WithTimeout(context.Background(), budget)
	defer cancel()
	d.StopDelivering(ctx)
}

// attempt tries to make this intake the one delivering from the durable: it takes the hold when
// no other process holds it live, then takes the durable over under it (takeOver). A durable
// bound to a subject no hold recorded is read first outside the consumer lease, so a holder that
// waits for a process of the build before holds to let go takes no lease on every poll.
func (d *heldDurable) attempt(ctx context.Context) {
	if d.hold == nil && !d.takeHold(ctx) {
		return
	}
	info, err := d.lookupDurable(ctx)
	if d.refused("look up NATS consumer", err) {
		return
	}
	if err == nil && d.boundElsewhere(info) {
		return
	}
	// The take-over asked for mutual exclusion and nothing else, and no tick is due (the zero time).
	// The lease's lines are the intake's, so they go to its logger.
	duty.Exclusive(ctx, d.tuning.log, d.leases, consumerLease(d.name), time.Time{}, 0, d.takeOver)
}

// lookupDurable reads the durable's state from the server, bounded by intakeHoldRenew on the hold's
// clock (holdClock), the clock the try or the check that reads it runs on.
func (d *heldDurable) lookupDurable(ctx context.Context) (*natsgo.ConsumerInfo, error) {
	// nats.go is shown a deadline it can read: a fake's is its own (clock.WithShownTimeout).
	lookup, cancel := clock.WithShownTimeout(d.holdClock, ctx, intakeHoldRenew)
	defer cancel()
	return d.nats.JS().ConsumerInfo(bus.Stream, d.name, natsgo.Context(lookup))
}

// heldElsewhere is the standby line of an intake whose durable's hold another process holds live.
const heldElsewhere = "dispatch delivery: NATS consumer held by another process; standing by"

// takeHold takes the durable's hold when no holder holds it live, keeping the token its row
// records, and reports whether this intake holds it now. duty.TryHold records its own token as it
// takes a lapsed hold, so the lapsed hold's token is read first (duty.HoldToken). The read and the
// take are bounded together by intakeHoldRenew on the hold's clock (holdClock), the clock the try
// runs on.
func (d *heldDurable) takeHold(ctx context.Context) bool {
	holdName := intakeHoldName(d.name)
	bounded, cancel := d.holdClock.WithTimeout(ctx, intakeHoldRenew)
	defer cancel()
	token, live, err := duty.HoldToken(bounded, d.leases, holdName)
	switch {
	case err != nil:
		if ctx.Err() == nil {
			d.tuning.log.Error("dispatch delivery: read the intake's hold", "name", d.name, "hold", holdName, "error", err)
		}
		return false
	case live:
		d.throttle.reportStandby(d.tuning.log, d.name, heldElsewhere)
		return false
	}
	hold, err := duty.TryHold(bounded, d.leases, holdName, d.holder, duty.HoldOptions{
		TTL: intakeHoldTTL, Renew: intakeHoldRenew, Margin: intakeHoldMargin, Token: token, Logger: d.tuning.log,
		Clock: d.holdClock,
	})
	if err != nil {
		if ctx.Err() == nil {
			d.tuning.log.Error("dispatch delivery: take the intake's hold", "name", d.name, "hold", holdName, "error", err)
		}
		return false
	}
	if hold == nil {
		d.throttle.reportStandby(d.tuning.log, d.name, heldElsewhere)
		return false
	}
	d.hold, d.settled, d.recorded = hold, new(atomic.Bool), parseIntakeHoldToken(token)
	d.tuning.log.Info("dispatch delivery: took the intake's hold", "name", d.name, "hold", holdName)
	return true
}

// boundElsewhere reports whether info is a durable bound to a subject the hold does not record: a
// process of the build before holds, which this intake never takes the durable from. It says so
// at INFO, throttled.
func (d *heldDurable) boundElsewhere(info *natsgo.ConsumerInfo) bool {
	if !info.PushBound || info.Config.DeliverSubject == d.recorded.subject {
		return false
	}
	d.throttle.reportStandby(d.tuning.log, info.Config.Durable, "dispatch delivery: NATS consumer bound to a process that holds no hold; standing by until it lets go")
	return true
}

// holds reports whether this intake may still act under its hold: the hold's loss deadline has
// not passed (duty.Hold.Deadline), read on the hold's clock (holdClock).
func (d *heldDurable) holds() bool {
	return d.hold != nil && d.holdClock.Now().Before(d.hold.Deadline())
}

// takeOver makes the durable deliver to this intake, under the hold and the durable's consumer
// lease. A durable that does not exist is created with this build's config, at the start a
// take-over before this one, or a check that found the durable gone (check), recorded and did not
// create it again (intakeHoldToken), moved back to the first message the stream holds when it
// lies past the stream's end (withinStream). With no start recorded, it is created at the stream's
// next sequence, as an explicit start (takeOverStart says why the start is explicit). A durable
// bound to a subject no hold recorded is left as it is (boundElsewhere). Any other -- unbound, or
// bound to the subject the hold records, which is a holder that died or was cut off -- is deleted
// and created again on a fresh deliver subject at the start takeOverStart reads off it, and that
// start is recorded as the hold's token before the delete. The durable's state is read again here,
// under the lease, since a process of the build before holds can bind it between attempt's read
// and this one. The stream's ends are read once, after the durable (readStreamEnds, which says why
// one read is enough).
//
// This intake subscribes to the fresh deliver subject before it creates the durable, so the
// durable is push-bound from the moment it exists. A process of the build before holds binds by
// looking the durable up and binding it when the lookup reports it unbound; a durable created
// before its subscriber would leave a moment in which that lookup finds it unbound, and both
// processes would then be handed every message on one subject. The subscribe sends its SUB on
// the client's connection before the create's request goes out on the same connection, and the
// server handles one connection's protocol in order, so the subject has interest before the
// create is even read (TestATakeOverCreatesTheDurableAlreadyBound). Then this intake records the
// subject alone as the hold's token, still under the lease.
//
// From the delete on -- or from the lookup, when it finds no durable -- the take-over runs to its
// end inside this one lease (finishTakeOver, which says what a lease given up with the durable
// absent leaves behind).
func (d *heldDurable) takeOver(ctx context.Context) {
	js := d.nats.JS()
	wanted := d.config(d.tuning)
	name := wanted.Durable
	create := wanted
	deleteFirst := false
	var plan startPlan
	info, err := js.ConsumerInfo(bus.Stream, name, natsgo.Context(ctx))
	switch {
	case errors.Is(err, natsgo.ErrConsumerNotFound):
		ends, read := d.readStreamEnds(ctx)
		if !read {
			return
		}
		plan = createStart(d.recorded.start, ends)
		create = startingAt(wanted, plan.start)
	case err != nil:
		if d.refused("look up NATS consumer", err) {
			return
		}
		d.tuning.log.Error("dispatch delivery: look up NATS consumer", "name", name, "error", err)
		return
	case d.boundElsewhere(info):
		return
	default:
		ends, read := d.readStreamEnds(ctx)
		if !read {
			return
		}
		plan = takeOverStart(info, ends)
		create = takeOverConfig(info, wanted, plan.start)
		if !d.holds() {
			return
		}
		pending := intakeHoldToken{subject: d.recorded.subject, start: create.OptStartSeq}
		if err := d.hold.SetToken(ctx, pending.String()); err != nil {
			d.tuning.log.Error("dispatch delivery: record the take-over's start before deleting NATS consumer", "name", name, "start_seq", create.OptStartSeq, "error", err)
			return
		}
		d.recorded = pending
		deleteFirst = true
	}
	d.finishTakeOver(create, deleteFirst, plan.pastEnd)
}

// The bounds on finishTakeOver, the part of a take-over that runs after it has recorded the
// durable's start, and that must not give up the consumer lease with the durable deleted.
//
// takeOverFinishWithin bounds the whole of it, from its first step to its last try, on the hold's
// clock (heldDurable.holdClock). It is under intakeHoldTTL - intakeHoldMargin (13 s), how long a
// hold lasts from its taking or its last renewal. A hold takeHold just took has at most 13 s left
// when attempt reaches these steps, less the lookup of the durable (lookupDurable, up to 5 s), the
// consumer lease (duty.Exclusive) and takeOver's read of the durable before them: with every
// renewal after the taking failing, the hold covers most of the 10 s of the steps, not always all
// of them. A take-over that runs again after a check found the durable delivering elsewhere
// (check) begins at any point in the renewal cycle of a hold this intake already held, so up to
// intakeHoldRenew (5 s) after its last renewal: with the renewals from there on failing, about 8 s
// of the hold are left against the 10 s bound. In both cases retryHeld stops at the hold's
// deadline. That exit is the safe one -- no step acts once another process can take the hold, and
// the next attempt takes the durable over again. takeOverFinishWithin is also inside
// intakeStopBudget, and so inside stopGrace (cmd/dispatch), since a stop that comes meanwhile
// waits for it to end.
//
// takeOverCallTimeout bounds each try of each step, so that one call that draws no answer -- a
// JetStream request during a leader change -- leaves room for the tries after it. A JetStream
// leader election ordinarily ends within it.
//
// A failed try waits takeOverFirstRetry on the hold's clock before the next one, doubling after
// each try up to takeOverLastRetry: with calls that fail at once, that is eight tries within
// takeOverFinishWithin. A try the connection's grant refuses (bus.ErrPublishDenied) is not tried
// again: the server refuses it again however often it is sent, so the step gives up at once and
// the consumer lease is released, rather than held for the rest of takeOverFinishWithin.
const (
	takeOverFinishWithin = 10 * time.Second
	takeOverCallTimeout  = 3 * time.Second
	takeOverFirstRetry   = 250 * time.Millisecond
	takeOverLastRetry    = 2 * time.Second
)

// finishTakeOver makes the durable deliver to this intake at create's start, under the consumer
// lease its caller (takeOver) holds: it deletes the durable when deleteFirst is set, subscribes
// to create's deliver subject, creates the durable with create, and records the subject alone as
// the hold's token; then it runs the owner's take-over callback (bound), if it names one. pastEnd
// is the start the rules moved back from past the stream's end to create's, 0 when none was
// (startPlan); once the create has succeeded it is logged at ERROR, as the session consumers log
// the start they clamp, since the stream was cut or created again and what it held between the two
// is gone. Each step that fails is tried again (retryHeld) until it succeeds, this intake no longer
// holds its hold, the grant refuses it, or takeOverFinishWithin has passed. It runs on a context of
// its own rather than the run's, so a stop that comes while the durable is deleted does not leave
// it so.
// Every step is safe to try again: a delete of a durable already gone succeeds, and a create of
// a durable that a timed-out try did create, with this same config, returns that durable (made
// again when it has delivered already, below).
//
// A create that fails after the delete is therefore tried again inside the one consumer lease, so
// among builds that take holds such a create loses neither the durable nor its start. The lease is
// given up with the durable absent only when this process is killed between the delete and the
// create, when it loses its hold, when the grant refuses the create, or when every try fails
// within takeOverFinishWithin. The start then stays in the hold's token (intakeHoldToken), and the
// next take-over of this build -- by
// this intake, or by the process that takes the hold next -- creates the durable at that old ack
// floor rather than at the stream's next sequence (takeOver). A process of the build before holds
// reconciles the durable under the same lease and never reads the token: finding the durable
// absent, it creates it at its own default start, the stream's first message for the events
// durable and the next new message for the jobs durable
// (TestATakeOverWhoseCreateFailsCreatesTheDurableBeforeAPreviousBuildReconciles).
//
// A create whose answer reports a delivery made a durable with state this take-over did not give
// it, and the create step makes that durable again. nats-server v2.15.1 takes the answer of a
// durable it makes afresh before the durable's delivery loop starts (consumer.go:1910, :1921), so
// that answer reports nothing delivered. But a delete takes the consumer out of the stream under
// the stream's lock (consumer.go:6852) and removes its store directory only later, outside that
// lock (consumer.go:6887, filestore.go:14609); the server answers the delete once the directory is
// gone (jetstream_api.go:5835-5841). A create of the same name in between reuses the directory
// (filestore.go:13523), loads the deleted consumer's state from it (filestore.go:13625) and applies
// it (consumer.go:1350-1353): the durable resumes the deleted one's delivered and ack-floor
// sequences, ignores create's start (OptStartSeq), and holds each message the deleted one had
// pending until its ack wait. The delete step lets a create into that gap when a try gives up
// waiting for its delete's answer and the next try answers ErrConsumerNotFound while the first
// delete still runs. So the create step deletes a durable whose answer reports a delivery
// (deliveredNothing), waits for that delete's answer within the try, and fails, naming what the
// durable resumed, and retryHeld's next try creates it again. The one edge: a durable that an
// earlier try of this same take-over made, whose answer that try did not get, and that has
// delivered since, is made again too, and redelivers from create's start what it had delivered:
// at least once, as every take-over is
// (TestATakeOverWhoseCreateResumesADeletedDurablesStateCreatesItAgain).
func (d *heldDurable) finishTakeOver(create natsgo.ConsumerConfig, deleteFirst bool, pastEnd uint64) {
	js := d.nats.JS()
	// deleteDurable is the delete the delete step and the create step share: a durable already gone
	// (ErrConsumerNotFound) counts as deleted.
	deleteDurable := func(call context.Context) error {
		if err := js.DeleteConsumer(bus.Stream, d.name, natsgo.Context(call)); err != nil && !errors.Is(err, natsgo.ErrConsumerNotFound) {
			return err
		}
		return nil
	}
	// nats.go is shown a deadline it can read: a fake's is its own (clock.WithShownTimeout).
	finish, cancel := clock.WithShownTimeout(d.holdClock, context.Background(), takeOverFinishWithin)
	defer cancel()
	if deleteFirst {
		if d.retryHeld(finish, "delete NATS consumer to take it over", deleteDurable) != nil {
			return
		}
	}
	if d.retryHeld(finish, "bind NATS consumer", func(context.Context) error {
		_, err := d.subscribe(create.DeliverSubject)
		return err
	}, "subject", create.FilterSubject) != nil {
		return
	}
	if d.retryHeld(finish, "create NATS consumer", func(call context.Context) error {
		created, err := d.tuning.createDurable(js, &create, natsgo.Context(call))
		if err != nil || deliveredNothing(created) {
			return err
		}
		resumed := fmt.Sprintf("the NATS consumer created resumed state the take-over did not give it: delivered %d (stream sequence %d), ack floor %d (stream sequence %d), ack pending %d",
			created.Delivered.Consumer, created.Delivered.Stream, created.AckFloor.Consumer, created.AckFloor.Stream, created.NumAckPending)
		// The next try's create is read here again. A delete that fails leaves the durable, which
		// that create answers as it stands (nats.go's AddConsumer returns a durable of the same
		// config). One that answers ErrConsumerNotFound found the durable already out of the stream,
		// which a delete under way does before it removes the directory (consumer.go:6852, :6887),
		// so that create can resume the same state again. Either way a durable that create resumes
		// answers its delivery, and is deleted again.
		if err := deleteDurable(call); err != nil {
			return fmt.Errorf("%s; its delete failed: %w", resumed, err)
		}
		return errors.New(resumed + "; it was deleted to be created again")
	}, "subject", create.FilterSubject, "start_seq", create.OptStartSeq) != nil {
		d.stopDeliveringWithin(intakeHoldRenew)
		return
	}
	if pastEnd != 0 {
		d.tuning.log.Error("dispatch delivery: a NATS consumer's start lay past the stream's end; it was created at the first message the stream holds",
			"name", d.name, "start_seq", pastEnd, "created_at", create.OptStartSeq)
	}
	bound := intakeHoldToken{subject: create.DeliverSubject}
	if d.retryHeld(finish, "record the intake's deliver subject", func(call context.Context) error {
		return d.hold.SetToken(call, bound.String())
	}) != nil {
		// The durable delivers here, but the hold does not say so: the next holder would take
		// the binding for a process that holds nothing and wait for it. Stop, and take the
		// durable over again on the next attempt.
		d.stopDeliveringWithin(intakeHoldRenew)
		return
	}
	d.recorded, d.subject, d.resumeAt = bound, create.DeliverSubject, create.OptStartSeq
	d.tuning.log.Info("dispatch delivery: NATS consumer bound", "name", d.name, "subject", create.FilterSubject,
		"start_seq", create.OptStartSeq, "generation", bus.MetadataGeneration(create.Metadata, consumerGenerationKey))
	if d.bound != nil {
		d.bound()
	}
	if d.boundHook != nil {
		d.boundHook()
	}
}

// errHoldNotHeld is retryHeld finding that this intake no longer holds its hold.
var errHoldNotHeld = errors.New("the intake no longer holds its hold")

// retryHeld calls step until it succeeds, while this intake holds its hold and finish has not
// ended, waiting takeOverFirstRetry on the hold's clock after the first failed try and twice as
// long after each one after it, up to takeOverLastRetry. Each try runs on a context that ends
// takeOverCallTimeout after it starts on that clock, or at the hold's loss deadline if that comes
// first, so no step acts once another process can hold the hold. A try the connection's grant
// refuses (bus.ErrPublishDenied) ends the step at once, since no later try gets past it; a durable
// built WithRefusalWait logs that refusal at WARN and waits before its next attempt (refused)
// rather than logging it at ERROR. A failed try is logged at WARN as doing what names, and the
// failure it gives up on at ERROR by failedStep, so a caller writes no step's text a second time
// and keeps only what it does next. It returns nil once step succeeds, and otherwise the last
// try's error, or errHoldNotHeld. attributes are the caller's own on that ERROR line.
func (d *heldDurable) retryHeld(finish context.Context, doing string, step func(context.Context) error, attributes ...any) error {
	wait := takeOverFirstRetry
	for {
		if !d.holds() {
			return d.failedStep(doing, errHoldNotHeld, attributes)
		}
		deadline := d.holdClock.Now().Add(takeOverCallTimeout)
		if lost := d.hold.Deadline(); lost.Before(deadline) {
			deadline = lost
		}
		call, cancel := d.holdClock.WithDeadline(finish, deadline)
		err := step(call)
		cancel()
		if err == nil {
			return nil
		}
		if errors.Is(err, bus.ErrPublishDenied) {
			if d.refused(doing, err) {
				return err
			}
			return d.failedStep(doing, err, attributes)
		}
		d.tuning.log.Warn(takeOverStepRetried, "name", d.name, "step", doing, "retry_in", wait, "error", err)
		if hook := d.tuning.retrying.Load(); hook != nil {
			(*hook)(d, wait)
		}
		if d.holdClock.Sleep(finish, wait) != nil {
			return d.failedStep(doing, err, attributes)
		}
		wait = min(2*wait, takeOverLastRetry)
	}
}

// failedStep logs the take-over step retryHeld gave up on at ERROR, as "dispatch delivery: " and
// doing, with the durable's name, the caller's own attributes and err, and answers err.
func (d *heldDurable) failedStep(doing string, err error, attributes []any) error {
	d.tuning.log.Error("dispatch delivery: "+doing, append(append([]any{"name", d.name}, attributes...), "error", err)...)
	return err
}

// refusalWaitFor is how long a held durable built WithRefusalWait waits after its grant refused a
// take-over call before its next attempt, and how often at most it logs RefusedDurableLine. A
// grant changes when its hub's operator renders it again, not from one minute to the next.
const refusalWaitFor = time.Minute

// RefusedDurableLine is the line of a held durable built WithRefusalWait whose grant refused a
// take-over call, at WARN, at once and then at most once per refusalWaitFor (refused). It names
// the durable, the call refused (step), the wait (retry_in) and the server's refusal (error).
const RefusedDurableLine = "dispatch delivery: the NATS user may not use this durable; its next attempt waits a minute"

// refusalWait is a held durable's wait after its grant's refusal (WithRefusalWait): until, the
// moment on now before which it makes no attempt, and logged, when it last logged
// RefusedDurableLine. The run loop owns both, since the attempt, its take-over and each step of
// that take-over run on it.
type refusalWait struct {
	now           func() time.Time
	until, logged time.Time
}

// refused reports whether err is the grant's refusal (bus.ErrPublishDenied) of the take-over call
// step, for a durable built WithRefusalWait, and records it: the next attempt waits refusalWaitFor
// (waitsOutRefusal), and the refusal is logged at WARN unless one was logged within
// refusalWaitFor. For any other durable or error it reports false and records nothing.
func (d *heldDurable) refused(step string, err error) bool {
	if d.refusals == nil || !errors.Is(err, bus.ErrPublishDenied) {
		return false
	}
	now := d.refusals.now()
	d.refusals.until = now.Add(refusalWaitFor)
	if d.refusals.logged.IsZero() || !now.Before(d.refusals.logged.Add(refusalWaitFor)) {
		d.refusals.logged = now
		d.tuning.log.Warn(RefusedDurableLine, "name", d.name, "step", step, "retry_in", refusalWaitFor, "error", err)
	}
	return true
}

// waitsOutRefusal reports whether this durable's next attempt is not due yet: it was built
// WithRefusalWait and its grant refused a take-over call less than refusalWaitFor ago (refused).
func (d *heldDurable) waitsOutRefusal() bool {
	return d.refusals != nil && d.refusals.now().Before(d.refusals.until)
}

// durableDeliversElsewhere is the line of an intake whose durable no longer delivers to its
// deliver subject, so it stops delivering (check).
const durableDeliversElsewhere = "dispatch delivery: the NATS consumer no longer delivers to this intake; it stops delivering"

// durableLost is the line of an intake whose bound durable is gone, which the next take-over
// creates again at start_seq (check), moved back to the first message the stream holds when it lies
// past the stream's end (createStart): the sequence after the last ack floor the intake read, or
// the start it was created at when no check had read one since. check runs only while this intake
// delivers from a durable it created, and every create names a start of at least 1
// (finishTakeOver sets resumeAt to it), so start_seq is never 0.
const durableLost = "dispatch delivery: the NATS consumer this intake had bound is gone; the next take-over creates it again at start_seq"

// check stops delivering when the durable no longer delivers to this intake's deliver subject:
// something deleted it, or replaced it with one on another subject. The intake keeps its hold, and
// its next attempt takes the durable over again, or waits for a process that binds without a
// hold. A lookup that fails says nothing, and changes nothing.
//
// A durable that still delivers here gives check its ack floor (bus.AckFloor, takeOverStart's
// floor rule), and the sequence after it is where the durable is created again if it is lost
// (resumeAt). A durable that has been delivered nothing (deliveredNothing) teaches nothing beyond
// the start it was created at, which resumeAt already holds. A durable that is gone was lost
// outside a take-over, by a delete or a stream's loss: check says so at ERROR, in the one line it
// writes for the loss, and records resumeAt as the start in the hold's token (recordLoss), so the
// next take-over, this intake's or the next holder's, creates it there (takeOver, createStart),
// moved back to the stream's first message if the stream's end now lies below it. Created at the
// stream's next message instead, as a durable with no start recorded is, it would skip every
// message unacknowledged at the loss and every one published before the new create, and no
// reconcile pass writes the head rows those messages carry (intake.go's package comment).
func (d *heldDurable) check(ctx context.Context) {
	if d.subject == "" {
		return
	}
	info, err := d.lookupDurable(ctx)
	switch {
	case errors.Is(err, natsgo.ErrConsumerNotFound):
		d.recordLoss(ctx)
	case err != nil:
		return
	case info.Config.DeliverSubject == d.subject:
		if !deliveredNothing(info) {
			d.resumeAt = bus.AckFloor(consumerPosition(info)) + 1
		}
		return
	default:
		d.tuning.log.Warn(durableDeliversElsewhere, "name", d.name)
	}
	// The durable's messages are the next holder's from here, so a handler still running after
	// the renewal interval is given up rather than left to write what that holder writes too.
	d.stopDeliveringWithin(intakeHoldRenew)
	d.subject = ""
}

// recordLoss says at ERROR that the durable this intake had bound is gone, and records resumeAt as
// the start in the hold's token, where the next take-over reads it (check). A token write that
// fails is logged and leaves the start in this intake's own record, so its own next take-over
// creates the durable there all the same; only another holder's would not.
func (d *heldDurable) recordLoss(ctx context.Context) {
	d.tuning.log.Error(durableLost, "name", d.name, "start_seq", d.resumeAt)
	pending := intakeHoldToken{subject: d.recorded.subject, start: d.resumeAt}
	if err := d.hold.SetToken(ctx, pending.String()); err != nil {
		d.tuning.log.Error("dispatch delivery: record the lost NATS consumer's start", "name", d.name, "start_seq", d.resumeAt, "error", err)
	}
	d.recorded = pending
}

// stop is the end of run: it stops delivering under ctx, the run's stop deadline, and releases the
// hold once every hand-back reached the server (handBacksReached), so a standby takes the durable
// over at once and is redelivered whatever this intake handed back. A hold whose token still records
// a take-over's start (intakeHoldToken) is lapsed instead, which frees it as Release does and keeps
// the row, so the next holder reads that start. The release runs on a context of its own: it is one
// statement, and it must reach the database even when the stop's budget has run out.
//
// A hand-back still pending when the stop's context ends does not keep Run past that context, and
// does not give the hold up either. A hand-back is a publish at the message's reply subject, which
// names the durable rather than the consumer: one that reached the server after a standby had taken
// the durable over, and recreated it under the same name, would move that message's pending entry on
// the standby's consumer and have it delivered a second time. So the hold keeps renewing on a
// goroutine of its own (finalizeHandBacks) until that hand-back lands and a flush on its own
// connection confirms it, or the intake client's connection closes. A socket that carries an
// unconfirmed hand-back is reset as it closes (bus.Client.MarkUnconfirmed), so at Close the
// hand-back is dropped with it, whether it was still in nats.go's buffer or in the kernel's send
// queue; only then is the hold released. The renewal ends with the process, together with the
// connection, so the row cannot lapse while the hand-back can still be sent.
// A hold lost before the hand-back is confirmed -- its renewals failing, as when the
// database is out of reach -- cannot be kept, so the intake client's connection is severed instead
// (severHandBacks), before the row lapses and a standby can take the durable over.
func (d *heldDurable) stop(ctx context.Context) {
	d.StopDelivering(ctx)
	if d.hold == nil {
		return
	}
	hold, lapse := d.hold, d.recorded.start != 0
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
		// Another holder may act once the row lapses, and there is no hold left to keep. The
		// delivery's loss watcher severs what may still reach NATS (watchLoss).
	default:
		d.tuning.log.Warn(intakeHoldFinalizing, "name", d.name)
		d.finalizers.Add(1)
		go func() {
			defer d.finalizers.Done()
			d.finalizeHandBacks(delivery, hold, lapse)
		}()
	}
}

// intakeHoldFinalizing is the line of a stop whose hand-back had not reached NATS by its deadline,
// so its hold stays renewing until it does (stop).
const intakeHoldFinalizing = "dispatch delivery: a hand-back has not reached NATS by the stop's deadline, so the intake's hold stays renewing until it does"

// finalizeHandBacks keeps hold renewing while a hand-back of the stopped delivery is pending, and
// releases it once that hand-back has landed and a flush on the connection it was written to
// answers, or once the intake client's connection has closed (handBacksSettled). A connection that
// carries a hand-back no flush on it has confirmed resets its sockets as it closes
// (bus.Client.MarkUnconfirmed): at Close, which StartIntakes' stop makes, nats.go's final flush of
// its outbound buffer and whatever the kernel still holds of the hand-back are discarded rather than
// sent, and when nats.go gives a socket up as stale and reconnects, a flush on the new socket
// confirms nothing the old one could still send; only then is it safe to release the hold. It runs
// on a goroutine of its own that nothing in Run waits for, so it waits for nats.go's lock with no
// bound and makes one flush at a time, intakeFlushWait apart on the hold's clock.
// StartIntakes waits for it after it closes that client and before it returns to a caller that can
// close the database pool. A lost hold ends it, and severs the connection that carries the
// hand-back (severHandBacks): another holder may act once the row lapses, as after any loss of the
// hold, and the hand-back must not reach the durable that holder recreates.
func (d *heldDurable) finalizeHandBacks(delivery *intakeDelivery, hold *duty.Hold, lapse bool) {
	select {
	case <-delivery.handBacksLanded():
	case <-hold.Lost():
		// The delivery's loss watcher severs what may still reach NATS (watchLoss).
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
	if before := d.tuning.beforeRelease.Load(); before != nil {
		(*before)()
	}
	select {
	case <-hold.Lost():
	default:
		delivery.markSettled()
		d.releaseHold(hold, lapse)
	}
}

// intakeHandBacksSevered is the line of an intake whose hold was lost while a hand-back it began
// could still reach NATS, so it severs the connection that carries it (severHandBacks).
const intakeHandBacksSevered = "dispatch delivery: the intake's hold is lost with a hand-back NATS may not have yet, so its connection is severed and the hand-back never reaches the durable the next holder recreates"

// severHandBacks makes sure that no hand-back of this intake's stopped delivery reaches NATS, for a
// caller whose hold is lost while one may still reach the server: a publish NATS has not taken
// (intakeDelivery.handBacksLanded), or one nats.go took whose arrival no flush has confirmed. The
// delivery is sealed already (intakeDelivery.seal), so no hand-back begins any more. It severs the
// intake client's connection (bus.Client.Sever): every hand-back is a publish on that connection, or
// on one the client already closed, which sends nothing, since the client replaces only a closed
// connection. Sever resets the connection's sockets without waiting for nats.go's lock, which a write
// to a stalled socket holds until its write deadline, so a publish waiting behind that write never
// goes out, nor what the kernel had not sent yet; the client then dials a connection afresh.
//
// The hold reports itself lost intakeHoldMargin before its row lapses (duty.Hold), and no standby
// takes the durable over before the row lapses, so a sever made within that margin comes before any
// standby can recreate the durable. Keeping the hold renewing is no answer here: a lost hold is one
// this process could not renew, or one the database already names another holder in. The messages
// the hand-backs named stay outstanding, and the next holder's take-over recreates the durable at
// its ack floor and is handed them once (takeOverConfig).
func (d *heldDurable) severHandBacks() {
	d.tuning.log.Warn(intakeHandBacksSevered, "name", d.name)
	d.nats.Sever()
}

// watchLoss is a delivery's loss watcher, which subscribe starts for every delivery made under a
// hold. It waits for hold.Lost, which a release closes too, or for the delivery's seal at the end of
// its stop, whichever comes first:
//
//   - On the loss, it returns at once when the hold was released with every hand-back the connection
//     carries confirmed, which marks every delivery made under the hold (intakeDelivery.markSettled).
//     Otherwise it seals delivery, so no hand-back begins any more (intakeDelivery.seal), and severs
//     (severHandBacks) when a hand-back delivery began may still reach the server -- one NATS has not
//     taken (handBacksLanded), or one whose arrival a flush does not confirm within intakeFlushWait,
//     half the hold's margin (handBacksSettled).
//   - Once sealed, it returns when delivery handed nothing back, since nothing of it can reach the
//     server any more; otherwise it flushes until a flush confirms every hand-back, one flush at a
//     time, intakeFlushWait apart on the hold's clock, and returns then. A loss before that is handled
//     as above.
//
// So a watcher ends with its delivery's hand-backs, and not with the hold: the intake subscribes
// again under one live hold after a create or a token write that fails, and after a check that finds
// the durable elsewhere, and a watcher that waited for the hold's end kept one goroutine and one
// stopped delivery per take-over for as long as the hold lasted, which can be days. A stopped
// delivery whose hand-back is still pending keeps its watcher, and is severed for on the loss.
//
// Each wait for a flush's answer is bounded on this goroutine: the flush itself takes nats.go's lock,
// which a write to a stalled socket can hold for a minute, and runs on a goroutine of its own, which
// the sever's reset of that socket ends. Nothing else the intake does -- the run loop's stop, a check
// of the durable, the finalizer's own flush -- comes between the loss and the sever.
//
// A delivery that handed nothing back, or whose hand-backs the flush confirms, keeps its
// connection, so the handlers the run loop's stop waits for still acknowledge their messages
// through it.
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
			// The flush the tick began has answered: the tick after it is armed now (clock.Ticker).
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

// lostWith is the loss of the hold delivery was made under (watchLoss): unless the hold was
// released with every hand-back confirmed, it seals delivery and severs unless confirming -- a
// confirmation already under way, or a new one when nil -- answers within intakeFlushWait on the
// hold's clock that every hand-back delivery made has reached the server.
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

// confirmHandBacks answers, on the channel it returns, whether every hand-back delivery made has
// reached the server: once each has landed (handBacksLanded), whether a flush confirms them
// (handBacksSettled). It runs on a goroutine of its own, which a sever ends.
func (d *heldDurable) confirmHandBacks(delivery *intakeDelivery) <-chan bool {
	confirmed := make(chan bool, 1)
	go func() {
		<-delivery.handBacksLanded()
		confirmed <- d.handBacksSettled()
	}()
	return confirmed
}

// waitFinalizers waits for hand-backs a stopped durable left running to settle after its NATS
// client closes. They can then no longer wait for that client, and release their holds through the
// still-open database pool before its caller closes it (StartIntakes).
func (d *heldDurable) waitFinalizers() { d.finalizers.Wait() }

// releaseHold releases hold, or lapses it when the next holder must read a take-over's token,
// within intakeHoldRenew on the hold's clock (holdClock).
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

// handBacksReached reports whether every hand-back delivery published has reached the server. A
// publish NATS had not taken when the stop went on without it (intakeDelivery.publishHandBack) is
// waited for first, until ctx ends or hold is lost: the stop can return with one still waiting, since
// its drain ends once nats.go has answered the drain's flush and run the messages it had buffered,
// which need not wait for the write that holds nats.go's lock. Then the connection is flushed, a round
// trip to the server, so the hand-backs nats.go had queued have reached it (flushHandBacks). The stop
// sealed delivery before this reads it (intakeDelivery.seal), so no hand-back it does not count can
// begin afterwards: a subscription callback the stop's unsubscribe went on without is either counted
// here or withheld.
//
// A delivery that handed nothing back reports true at once only while the connection carries no
// hand-back a flush has not confirmed (bus.Client.CarriesUnconfirmed). A take-over the intake made
// again under the same hold -- after a create or a token write that failed, or a check that found the
// durable elsewhere -- leaves an earlier, stopped delivery, whose hand-back can still sit in the
// socket's kernel send queue; the release waits for it as for the latest delivery's own, since the
// flush confirms only once every marked hand-back of every delivery has been taken and reached the
// server (bus.Client.ConfirmMarked).
func (d *heldDurable) handBacksReached(ctx context.Context, delivery *intakeDelivery, hold *duty.Hold) bool {
	if delivery == nil || !delivery.handedBack() {
		return !d.nats.CarriesUnconfirmed() || d.flushHandBacks()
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

// flushHandBacks is handBacksSettled within intakeFlushWait on the hold's clock, on a
// bound of its own as the release that follows it is: both are part of what follows the stop's
// deadline (intakeStopBudget), and a healthy link answers the flush in a round trip. A flush that
// has not answered by then is false.
func (d *heldDurable) flushHandBacks() bool {
	// nats.go is shown a deadline it can read: a fake's is its own (clock.WithShownTimeout).
	flushing, cancel := clock.WithShownTimeout(d.holdClock, context.Background(), intakeFlushWait)
	defer cancel()
	settled, _, _ := bus.Bounded(flushing, nil, func() (bool, error) { return d.handBacksSettled(), nil })
	return settled
}

// handBacksSettled reports whether no hand-back nats.go had taken can reach the server later
// (bus.Client.ConfirmMarked): a flush answered within intakeFlushWait (nats.go's own span
// on the wall clock) on the socket each was written to, or on a newer one after the older was
// reset, so each has reached the server or was discarded; or the connection has closed, which
// reset every socket that carried an unconfirmed hand-back.
func (d *heldDurable) handBacksSettled() bool {
	return d.nats.ConfirmMarked(intakeFlushWait)
}

// intakeFlushWait bounds each flush that confirms a stop's hand-backs reached the server before its
// hold is released (handBacksSettled), and spaces the flushes that wait for them and a lost hold's
// wait for one on the hold's clock (finalizeHandBacks, watchLoss, lostWith).
const intakeFlushWait = time.Second
