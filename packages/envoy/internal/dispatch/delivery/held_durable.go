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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
)

// durableBindInterval is how often an intake that does not deliver tries for its durable's hold,
// and for the durable under it, on the hold's clock (heldDurable.holdClock). It is
// cmd/listener/durable.go's interval: a standby polls every durableBindInterval, so it starts to take the
// durable over within one interval of the holder releasing its hold. A release wakes no standby
// here (the intake listens on no duty.HoldReleasedChannel), and the take-over's own statements and
// JetStream calls come after that start. When the holder dies it starts to take the durable over
// at the hold's lapse (intakeHoldTTL) rather than at the poll after it, which comes up to one
// interval later: a poll that finds the hold live arms a timer to the lapse it read
// (heldDurable.run).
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
// standby can take it. A holder that dies is to be replaced within intakeHoldTTL plus one
// durableBindInterval of its death. No code holds that bound:
// TestADeadHolderIsReplacedWithinTheStatedBoundAtTheWorstPhase asserts it at the worst phase
// (worstPhasePoll), on the standby's hold clock (holdClock), which counts the waits the take-over
// makes on that clock and not the time Postgres and NATS take to answer its statements. The bound
// holds only while they answer promptly. The holder checks that the durable still delivers to it on
// the same interval it renews (heldDurable.check).
const (
	intakeHoldTTL    = 15 * time.Second
	intakeHoldRenew  = 5 * time.Second
	intakeHoldMargin = 2 * time.Second
)

func intakeHoldName(durable string) string { return "delivery-intake-" + durable }

// intakeFallbackRetry is how long an intake whose grant refused its durable's config delivers from
// the fallback's config (heldDurable.fallback) before its check takes the durable over again with
// its own (heldDurable.check). A try under a grant that still refuses it costs a take-over -- the
// open heads' marks (markOpenHeadsOwed), a delete, the refused create, and the fallback's create at
// the ack floor, which delivers again what was in flight -- so it is tried four times an hour
// rather than at each check. A process's first take-over tries its own config at once.
const intakeFallbackRetry = 15 * time.Minute

// PushIntakeHold is the name of the hold (duty_holds) of the delivery intake's durable, under which
// the one process that delivers from it hands each push of a branch to its importer (PushImports).
// The intake takes the row before its NATS client has connected (attempt takes the hold before its
// first call to NATS), renews it every intakeHoldRenew while the database answers, whether NATS
// answers or not, and releases it when it stops; a dead holder's row lapses intakeHoldTTL after its
// last renewal. A live row so says that a process runs the intake that would hand a push over, not
// that pushes are arriving: while that process's NATS is out of reach, a source a recent sync
// covers waits for the importer's one-hour cover, which bounds the lag
// (architecture.Importer.ListDue).
func PushIntakeHold() string { return intakeHoldName(bus.DispatchDeliveryDurable) }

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
// grant refuses is not tried again once that refusal is read (retryHeld), so the pass returns and
// its lease is released, while a change that is stuck some other way still holds its lease for as
// long as it takes.
// The events intake took the lease again on its next durableBindInterval poll and held it again,
// round after round:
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
//   - A standby tries for the hold every durableBindInterval, and again the moment a hold it found
//     live lapses, and takes it when no holder holds it live: released, lapsed, or never taken.
//   - Under the hold, and under the durable's consumer lease, it takes the durable over
//     (takeOver): it keeps the durable or creates it, on a fresh deliver subject either way, as
//     takeOver, takeOverStart and keptConfig decide, and records that subject alone as the
//     hold's token (intakeHoldToken). The holder before it is fenced off: a subscription its
//     client sends again after a reconnect is on a subject the durable no longer delivers to. A
//     durable bound to a subject no hold recorded is a process of the build before holds, which
//     binds by lookup and holds nothing: it is never taken from it, and the take-over waits until
//     it lets go.
//   - The holder stops delivering at once when its hold is lost, and when its check finds the
//     durable delivering to another subject (check); it does not handle a message it is handed
//     once its hold's loss deadline has passed, and leaves it with the durable rather than
//     answering for it (intakeDelivery.receive, intakeDelivery.handBack). A hand-back it began
//     that may still reach the server when the hold is lost has its connection severed, before
//     any standby can take the durable over, by a watcher of the hold of its own (watchLoss).
//   - When its process stops, it stops delivering and hands back every message it was delivered
//     and did not handle; stop says when it then releases the hold.
//
// The run loop owns hold, recorded, subject, resumeAt, refusedAt and onFallback; mu guards
// delivering, which StopDelivering reads from any goroutine.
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
	// beforeTakeOver, when not nil, runs in each take-over under this intake's hold, before the
	// take-over changes the durable, and a take-over it fails does not go on: the delivery
	// intake's mark of every issue with an open head (markOpenHeadsOwed). Nil for the job intake
	// and for a held durable outside this package.
	beforeTakeOver func(ctx context.Context) error
	// fallback, when not nil, is the config a take-over creates the durable with in place of
	// config, the one it would create, while the connection's grant refuses that one
	// (refusalFresh): the delivery intake's generation 2 (deliveryFallbackConfig). Nil for the job
	// intake and for a held durable outside this package, whose take-overs end at a refusal.
	fallback func(config natsgo.ConsumerConfig) natsgo.ConsumerConfig
	// createdAtTip, when not nil, runs in a take-over that creates the durable with no start of
	// its own (createStart with none recorded), so at the stream's next message, past every message
	// the stream holds: the delivery intake records a gap of the merge window's events there
	// (Intake.recordTipCreateGap), and a take-over it fails does not go on. Nil for the job intake
	// and for a held durable outside this package.
	createdAtTip func(ctx context.Context) error
	// missed, when not nil, is told of each fall of the durable's NumPending by more than a
	// delivery takes (intakeDelivery.checkMissed): missed messages left the stream undelivered
	// between the deliveries at stream sequences after and at. It runs on the subscription's
	// callback and must not block it. The delivery intake records a gap of the merge window's events
	// there (Intake.recordMissedGap); nil for the job intake.
	missed func(missed, after, at uint64)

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
	// lost outside a take-over (check): the start it was created at, or the sequence after the ack
	// floor of the durable a take-over kept, and then the sequence after the ack floor each check
	// reads of it (bus.AckFloor). It is 0 until this intake first binds the durable.
	resumeAt uint64
	// refusedAt is when the connection's grant last refused this build's config of the durable
	// (refused), on the hold's clock, and the zero time while it has not. Each take-over until
	// tuning.fallbackRetry past it uses the fallback's config (refusalFresh).
	refusedAt time.Time
	// onFallback reports whether the durable this intake delivers from has the fallback's config
	// (recordBound), so check stops delivering from it once tuning.fallbackRetry has passed since
	// refusedAt, and the next take-over tries this build's config again.
	onFallback bool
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
	// delivery intake starts its CI record watch there (heldRecordWatch.start), which must not
	// block the run loop; the job intake sets none; a held durable outside this package names one
	// (NewHeldDurable).
	bound func()
	// boundHook, when not nil, runs once a take-over has bound the durable, before the take-over
	// returns. It is nil outside tests: a test sets it to hold a take-over that has bound the
	// durable until past Run's ctx's end.
	boundHook func()
	// bindEvery, when not zero, is how often run polls in place of durableBindInterval. It is zero
	// outside tests; worstPhasePoll (intake_takeover_lost_test.go) says why a row sets it.
	bindEvery time.Duration
	// attemptHook, when not nil, runs before each attempt run makes while this intake delivers
	// nothing, whatever started it: the first, a poll, or the lapse timer. It is nil outside tests,
	// where its only cost is one comparison per attempt; runNotingAttempts
	// (intake_lapse_timer_test.go) sets it to note when each attempt is made.
	attemptHook func()
	// clock is the time this intake's own deadlines and waits run on (intakeClock): its stop's
	// deadline (stopContext), each message's handling deadline (Intake.deliver), the stop's wait for
	// its drain (intakeDelivery.clock), the job intake's bursts and reads (JobIntake.schedule,
	// JobIntake.fire), and the waits between the tries of the GitHub page reads its handlers make
	// (readGitHubPage). The clock of the intakes' tuning (intakeTuning.clock), which newHeldDurable
	// gives it: clock.Real in production, or a test's clocktest.Fake, set on the tuning or here
	// before Run, on which each of them ends only where the test moves it.
	clock intakeClock
	// holdClock is the time this intake reads and bounds its hold on: its tries for the hold every
	// durableBindInterval, the lapse timer that tries again at the lapse of a hold it found held live,
	// and its checks of the durable every intakeHoldRenew (run), the bound of each call it makes of the
	// hold or of the durable's state (takeHold, lookupDurable, releaseHold), the hold's renewals and
	// its loss deadline (duty.HoldOptions.Clock, duty.Hold.Deadline), every reading of whether it
	// still holds the hold (holds, intakeDelivery.holdCovers, retryHeld), the budget its handlers are
	// given when the hold is lost or the durable is found elsewhere (stopDeliveringWithin), the
	// take-over's bound and its waits between tries (finishTakeOver, keepDurable, retryHeld), and the
	// flushes that confirm its hand-backs, the waits between them and their bounds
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

// takeOverBackoff is retryHeld's schedule of waits between the tries of one step, read by the wait
// it last used (Next): takeOverFirstRetry doubling up to takeOverLastRetry, with no jitter.
var takeOverBackoff = retry.Backoff{Base: takeOverFirstRetry, Cap: takeOverLastRetry}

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
// durable (attempt), and again the moment a hold an attempt found held live lapses, by the time
// that attempt's read left it; each intakeHoldRenew while it delivers, it checks the durable still
// delivers to it (check); and the moment its hold is lost it stops delivering. The tries, the lapse
// timer and the checks run on the hold's clock (holdClock): the tries and the checks each on a
// clock.Ticker whose next tick is armed once the work for the one before is done.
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
	binds := clock.NewTicker(d.holdClock, cmp.Or(d.bindEvery, durableBindInterval), false)
	defer binds.Stop()
	checks := clock.NewTicker(d.holdClock, intakeHoldRenew, false)
	defer checks.Stop()
	// lapse fires as the hold the last attempt found held live lapses: the
	// time that attempt's read left it on the database's clock, counted from the read's answer,
	// so it fires after the lapse and never before. A standby whose holder died tries again then
	// rather than at its next poll, which can come up to durableBindInterval after the lapse. The
	// attempt it makes is an ordinary one, which reads the hold again and takes it only if no
	// holder holds it live, so a holder whose renewal landed after the read the timer was armed
	// from keeps its hold (TestAHolderThatRenewsBetweenAStandbysReadAndItsLapseTimerKeepsTheHold).
	// An attempt that leaves this intake holding the hold stops the timer, so a lapse read before
	// a poll took the hold fires no attempt later (TestAStandbyWhosePollTakesTheHoldLeavesNoLapseTimerToFire).
	// Any other attempt that finds no hold held live leaves the timer as it was: one whose read
	// failed keeps the lapse the read before it found, and a timer that fires once another process
	// has taken the hold costs one attempt, which reads that process's hold and arms to its lapse.
	lapse := d.holdClock.NewTimer(time.Hour)
	lapse.Stop()
	defer lapse.Stop()
	// attempt tries for the hold and the durable while this intake delivers nothing, arming or
	// stopping the lapse timer by what the try found, and reports whether it tried.
	attempt := func() bool {
		if d.subject != "" {
			return false
		}
		if d.attemptHook != nil {
			d.attemptHook()
		}
		switch left := d.attempt(ctx); {
		case left > 0:
			lapse.Reset(left)
		case d.hold != nil:
			lapse.Stop()
		}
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
		case <-lapse.C():
			if attempt() {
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
// waits for a process of the build before holds to let go takes no lease on every poll. It
// answers what takeHold answers while this intake does not hold the hold, and zero once it does.
func (d *heldDurable) attempt(ctx context.Context) (left time.Duration) {
	if d.hold == nil {
		if left = d.takeHold(ctx); d.hold == nil {
			return left
		}
	}
	info, err := d.lookupDurable(ctx)
	if err == nil && d.boundElsewhere(info) {
		return 0
	}
	// The take-over asked for mutual exclusion and nothing else, and no tick is due (the zero time).
	// The lease's lines are the intake's, so they go to its logger.
	duty.Exclusive(ctx, d.tuning.log, d.leases, consumerLease(d.name), time.Time{}, 0, d.takeOver)
	return 0
}

// lookupDurable reads the durable's state from the server, bounded by intakeHoldRenew and the current
// hold's loss deadline on the hold's clock (holdClock), by ctx, and by the connection it goes out on
// (onConnection).
func (d *heldDurable) lookupDurable(ctx context.Context) (*natsgo.ConsumerInfo, error) {
	bounded, cancel := d.withinHold(ctx, intakeHoldRenew)
	defer cancel()
	// nats.go is shown a deadline it can read; the view arms no timer of its own.
	lookup, _ := clock.WithShownDeadline(bounded)
	return onConnection(lookup, d.nats, d.consumerInfo)
}

// withinHold bounds parent by within from now on the hold's clock (holdClock) and by the current
// hold's loss deadline (duty.Hold.Deadline), whichever comes first: a call on the hold's clock
// ends no later than the hold's loss deadline. With no hold, within alone bounds it.
func (d *heldDurable) withinHold(parent context.Context, within time.Duration) (context.Context, context.CancelFunc) {
	deadline := d.holdClock.Now().Add(within)
	if d.hold != nil {
		if lost := d.hold.Deadline(); lost.Before(deadline) {
			deadline = lost
		}
	}
	return d.holdClock.WithDeadline(parent, deadline)
}

// heldElsewhere is the standby line of an intake whose durable's hold another process holds live.
const heldElsewhere = "dispatch delivery: NATS consumer held by another process; standing by"

// holdChangedSinceRead is the standby line of an intake whose take of a hold its read found free
// took nothing: between the two, another process took the hold, or the holder the row names, which
// can be this intake, recorded another token in it. The next try reads the hold again.
const holdChangedSinceRead = "dispatch delivery: the NATS consumer's hold changed between this intake's read and its take; standing by"

// takeHold takes the durable's hold when no holder holds it live, keeping the token its row
// records, and sets d.hold once this intake holds it. When its read finds the hold held live, it
// answers how long the hold has left on the database's clock, as the read found it, and zero
// otherwise. duty.TryHold records its own token as it takes a lapsed hold, so the lapsed hold's
// token is read first (duty.HoldToken), in the read that says how long the hold has left, and the
// take is a compare-and-set on it (duty.HoldOptions.CompareToken). Between the read and the take,
// another process can take the hold, record a take-over's start (takeOver), delete the durable and
// stop before its create, lapsing the hold with that start still recorded (stop). A take that
// replaced it with the token read earlier would create the durable after the stream's last
// message, and the messages from the start on would never be delivered; this take takes nothing
// instead, and the next try reads the start. The read and the take are bounded together by
// intakeHoldRenew on the hold's clock (holdClock), the clock the try runs on.
func (d *heldDurable) takeHold(ctx context.Context) (left time.Duration) {
	holdName := intakeHoldName(d.name)
	bounded, cancel := d.holdClock.WithTimeout(ctx, intakeHoldRenew)
	defer cancel()
	token, left, err := duty.HoldToken(bounded, d.leases, holdName)
	switch {
	case err != nil:
		if ctx.Err() == nil {
			d.tuning.log.Error("dispatch delivery: read the intake's hold", "name", d.name, "hold", holdName, "error", err)
		}
		return 0
	case left > 0:
		d.throttle.reportStandby(d.tuning.log, d.name, heldElsewhere)
		return left
	}
	hold, err := duty.TryHold(bounded, d.leases, holdName, d.holder, duty.HoldOptions{
		TTL: intakeHoldTTL, Renew: intakeHoldRenew, Margin: intakeHoldMargin, Token: token, CompareToken: true, Logger: d.tuning.log,
		Clock: d.holdClock,
	})
	if err != nil {
		if ctx.Err() == nil {
			d.tuning.log.Error("dispatch delivery: take the intake's hold", "name", d.name, "hold", holdName, "error", err)
		}
		return 0
	}
	if hold == nil {
		d.throttle.reportStandby(d.tuning.log, d.name, holdChangedSinceRead)
		return 0
	}
	d.hold, d.settled, d.recorded = hold, new(atomic.Bool), parseIntakeHoldToken(token)
	d.tuning.log.Info("dispatch delivery: took the intake's hold", "name", d.name, "hold", holdName)
	return 0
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

// durableDeliversElsewhere is the line of an intake whose durable no longer delivers to its
// deliver subject, so it stops delivering (check).
const durableDeliversElsewhere = "dispatch delivery: the NATS consumer no longer delivers to this intake; it stops delivering"

// durableLost is the line of an intake whose bound durable is gone, which the next take-over
// creates again at start_seq (check), moved back to the first message the stream holds when it lies
// past the stream's end (createStart): the sequence after the last ack floor the intake read, or,
// when no check had read one since, the start it was created at or the sequence after the floor of
// the durable it kept. check runs only while this intake delivers from a durable it created or
// kept: every create names a start of at least 1, which finishTakeOver sets resumeAt to, and a
// keep sets it to the sequence after a floor (keepDurable), so start_seq is never 0.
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
//
// A durable that still delivers here from the fallback's config (onFallback) is let go too once
// tuning.fallbackRetry has passed since the grant refused this build's (refusalFresh): check says so
// at INFO (fallbackRetried), and the next attempt takes the durable over with this build's config,
// creating it again at its ack floor, or with the fallback's again if the grant still refuses it.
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
		if !d.onFallback || d.refusalFresh() {
			return
		}
		d.tuning.log.Info(fallbackRetried, "name", d.name, "generation", consumerConfigGeneration)
	default:
		d.tuning.log.Warn(durableDeliversElsewhere, "name", d.name)
	}
	// The durable's messages are the next take-over's from here, so a handler still running after
	// the renewal interval is given up rather than left to write what that take-over's delivery
	// writes too.
	d.stopDeliveringWithin(intakeHoldRenew)
	d.subject = ""
}

// recordLoss says at ERROR that the durable this intake had bound is gone, and records resumeAt as
// the start in the hold's token, where the next take-over reads it (check). A token write that
// fails is logged and leaves the start in this intake's own record, so its own next take-over under
// the same hold creates the durable there all the same; a take-over under a later hold, this
// intake's or another holder's, reads the token and would not.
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
// over without waiting for the hold to lapse and is redelivered whatever this intake handed back.
// A hold whose token still records a take-over's start (intakeHoldToken) is lapsed instead, which
// frees it as Release does and keeps the row, so the next holder reads that start.
// The release runs on a context of its own: it is one statement, and it must reach the database
// even when the stop's budget has run out.
//
// A hand-back still pending when the stop's context ends does not keep Run past that context, and
// does not give the hold up either. A hand-back is a publish at the message's reply subject, which
// names the durable rather than the consumer: one that reached the server after a standby had taken
// the durable over, created again under the same name or kept, can move that message's pending
// entry on the standby's consumer and have it delivered a second time. So the hold keeps renewing
// on a goroutine of its own (finalizeHandBacks) until that hand-back lands and a flush on its own
// connection confirms it, or the intake client's connection closes. A socket that carries an
// unconfirmed hand-back is reset as it closes (bus.Client.MarkUnconfirmed), so at Close the
// hand-back is dropped with it, whether it was still in nats.go's buffer or in the kernel's send
// queue; only then is the hold released. The renewal ends with the process, together with the
// connection, so the row cannot lapse while the hand-back can still be sent.
// A hold lost before a hand-back is confirmed -- its renewals failing, as when the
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

// intakeHoldFinalizing is the line stop logs as it leaves its hold renewing (finalizeHandBacks).
const intakeHoldFinalizing = "dispatch delivery: the stop has not confirmed that what it handed back and acknowledged reached NATS, so the intake keeps its hold renewing"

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
// hold, and the hand-back must not reach the durable that holder takes over.
//
// A stop whose delivery handed nothing back comes here too when handBacksReached is false.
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
const intakeHandBacksSevered = "dispatch delivery: the intake's hold is lost with a hand-back NATS may not have yet, so its connection is severed and the hand-back never reaches the durable the next holder takes over"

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
// standby can take the durable over. Keeping the hold renewing is no answer here: a lost hold is one
// this process could not renew, or one the database already names another holder in. The messages
// the hand-backs named stay outstanding, and the next holder's take-over hands them to it once,
// whether it creates the durable again at its ack floor or keeps it (takeOverStart).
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
// The confirmation wait on this goroutine is bounded. The flush itself may wait for nats.go's
// lock behind a write bounded by IntakeWriteDeadline. Sever resets the socket without that
// lock or the bus client's own lock, dropping queued bytes. The stop, durable checks and
// the finalizer cannot delay the watcher's decision.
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
// A delivery that handed nothing back is flushed too, for its handlers' acknowledgements: one still
// in nats.go's buffer or the socket's kernel send queue when the hold is released can reach the
// server after a standby has read the durable's state, and a standby that then creates the durable
// again is delivered the message again. The flush waits for no acknowledgement written on an
// earlier socket of the connection (bus.Client.ConfirmMarked), nor for one nats.go had not taken
// when its handler went on without it (callNATS). Its answer is false, too, while a hand-back of an
// earlier delivery stopped under the same hold is unconfirmed, since it confirms every marked
// hand-back of every delivery (bus.Client.ConfirmMarked).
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
