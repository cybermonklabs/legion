package delivery

import (
	"cmp"
	"log/slog"
	"sync/atomic"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
)

// intakeTuning is what one intake times its work by, the logger it writes its lines to, and the
// steps a test reaches into it at: newIntakeTuning gives production's values, which StartIntakes
// builds both intakes with, options applied (tunedBy). Each intake holds its tuning
// (heldDurable.tuning) and every delivery it makes holds the same one (intakeDelivery.tuning), so
// a test that shortens a timer, hooks a step or reads the lines of its own intakes runs beside
// tests that do not: no test changes a value another test's intake reads. The durations,
// createDurable and log are read once the intake
// runs, and the clock as it is built, so a test sets them before it builds its intakes; the waits
// and hooks a test changes while its intakes run are atomic. The clock every intake built with the
// tuning runs its own deadlines and waits on (newHeldDurable) is the tuning's (clock); the hold's
// clock is the intake's own (heldDurable.holdClock), beside it. A test of this package moves a fake
// past such a span rather than shortening it.
type intakeTuning struct {
	// messageTimeout bounds one handler's own work (Intake.deliver) and one job read
	// (JobIntake.fire) on the intake's clock (heldDurable.clock): intakeMessageTimeout.
	messageTimeout time.Duration
	// maxAckPending is the durable's MaxAckPending: intakeMaxAckPending. Together with
	// messageTimeout and ackLanding it sets the durable's ack wait (ackWait).
	maxAckPending int
	// ackLanding is what the durable's ack wait leaves an acknowledgement to land in once every
	// message outstanding has had its messageTimeout (ackWait): intakeAckLanding. It is the
	// server's own span, which no clock of this module reaches, so a row that counts each message
	// handled once and needs the server's redelivery inside its run sets it, with messageTimeout,
	// to an ack wait above one handling and its acknowledgement's trip.
	ackLanding time.Duration
	// stopBudget is the one deadline of the intake's stop, counted on the intake's clock from the
	// moment Run's context ends (stopContext): intakeStopBudget.
	stopBudget time.Duration
	// takeDeadline is the end of each try an intake makes to take its durable: the read of the hold's
	// token and the take after it (heldDurable.takeHold), and the step a take-over runs before it
	// changes the durable (heldDurable.runBeforeTakeOver). Its zero value is production's bounds on
	// the hold's clock from the try's start: intakeHoldRenew for the hold, takeOverCallTimeout for
	// the step. A test process sets the moment its own waits give up (WithTakeDeadline), so a try
	// a starved machine or database makes slow is answered, not ended at its bound and logged at
	// ERROR. In a test process the hold's token can then be read long before the take that writes
	// over it, which production's one bound on both keeps under the hold's lifetime; no test that
	// sets the deadline records a take-over start in that gap.
	takeDeadline clock.Deadline
	// clock is the time every intake built with this tuning runs its own deadlines and waits on
	// (heldDurable.clock, which newHeldDurable sets to it), and the settings cache built with it
	// arms its retry on (newSettingsCache): clock.Real, unless a test sets a clocktest.Fake it moves
	// before it builds its intakes.
	clock intakeClock
	// callClock is the time callNATS waits for a call's answer on (callWait): clock.Real, unless a
	// test that asserts the give-up -- a stop that goes on without a call NATS cannot answer -- sets
	// a clocktest.Fake before it builds its intakes, and moves it past callWait once a call has armed
	// its wait there. It is not the intake's own clock (clock): a row moves that one for the timer it
	// asserts, a burst's read or a stop's deadline, and while the wait was armed there such a move
	// gave up whatever call to NATS was still in flight. The job row (race leg 4 at 7341d0f1) read the
	// job acknowledgement's wait as the burst's read it waited to be armed, and its move to the read
	// fired that wait and passed the read, armed only after it, so the run's jobs were never read.
	// Every other test runs with callWait at no bound, so it depends on no timer of callNATS, on the
	// real clock or a fake (INFRA-3149's ruling,
	// dispatch://INFRA-3149/comment/f4f5a56b-7336-4b86-8475-fee649287192).
	callClock intakeClock
	// headWriteMaxDeliveries is how many deliveries an envelope whose own write failed (a head row
	// that could not be stored, a settlement's mark that could not be written, or a merge group
	// event's record for the merge-group cancel that could not be stored) gets before deliver
	// acknowledges it (headWriteDeliveriesSpent): headWriteMaxDeliveries.
	headWriteMaxDeliveries uint64
	// headWriteRedeliverAfter is how long the server waits before it delivers again an envelope whose
	// own write failed (a head row, a settlement's mark or a merge group event's record for the
	// merge-group cancel), which deliver hands back with that delay
	// (intakeDelivery.handBackOwn): headWriteRedeliverAfter. It is the server's own span (a delayed
	// negative acknowledgement), which no clock of this module reaches, so a row that waits for the
	// hand-back's redelivery sets it short, where no verdict of the row reads its length.
	headWriteRedeliverAfter time.Duration
	// createDurable creates the durable a take-over configured on the notification stream
	// (heldDurable.finishTakeOver): addDurable, unless a test fails the create after its delete, or
	// answers a durable that resumed a deleted one's state (resumeFirstCreate).
	createDurable func(js natsgo.JetStreamContext, config *natsgo.ConsumerConfig, opts ...natsgo.JSOpt) (*natsgo.ConsumerInfo, error)
	// fallbackRetry is how long after the connection's grant refused the durable's config
	// (heldDurable.refused) the intake delivers from the fallback's config before its check takes
	// the durable over again with its own (heldDurable.check): intakeFallbackRetry, on the hold's
	// clock. A row shortens it rather than moving a fake past it, since a move that long would pass
	// the hold's loss deadline (intakeHoldTTL) before a renewal could land.
	fallbackRetry time.Duration
	// callWait is how long callNATS waits for a call's answer, in nanoseconds, on the tuning's
	// callClock: bus.ConnLockWait. The tests' tuning holds it at no bound (math.MaxInt64), so each
	// call is waited for whatever its time, and a test that asserts the give-up sets production's
	// back; one sets it to 0, so the timer is ready at once and a call may outlive the wait, to show
	// the bookkeeping inside each call completes either way.
	callWait atomic.Int64
	// drainWait is how long the stop waits for its subscription's drain once the last handler
	// returned, in nanoseconds (intakeDelivery.stop), read on the intake's clock
	// (intakeDelivery.clock): nats.go's DefaultDrainTimeout, the bound nats.go itself gives a
	// connection's drain (bus connections never set their own), rather than messageTimeout, which
	// bounds a handler, and the handlers are done by then. All that is left is nats.go's: the
	// callback handing back what the client had buffered, which never blocks, and the drain's flush
	// to the server. The stop's context ending cuts it shorter. A test raises it to keep it from
	// ending the wait and see what else does.
	drainWait atomic.Int64
	// stopArmed, when set, runs in the stop once its give-up is armed (intakeDelivery.stop), where
	// a test waits for the handler the give-up wakes to decide its hand-back. Nil outside tests.
	stopArmed atomic.Pointer[func()]
	// beforeRelease, when set, runs as a finalizer finds every hand-back of its delivery settled,
	// before it releases the hold (heldDurable.finalizeHandBacks), so a test sees that
	// stopIntakes waits for it. Nil outside tests.
	beforeRelease atomic.Pointer[func()]
	// attempted, when set, runs after each of the intake's tries for the hold and the durable
	// (heldDurable.attempt), once the try has ended and the run loop has armed its next tick, so a
	// test waits for the tries it asserts about rather than for a span of the clock, and a test that
	// moves the hold clock on it moves it past an armed tick (heldDurable.run says why). Each call
	// names the durable whose try ended, so a test whose intakes share one tuning tells their tries
	// apart. Nil outside tests.
	attempted atomic.Pointer[func(d *heldDurable)]
	// retrying, when set, reports a take-over step's retry wait just before it sleeps
	// (heldDurable.retryHeld), so a test can advance the hold clock to wake it. It reports only a
	// wait above zero: a try lost with its connection, which retryHeld tries again at once, reports
	// nothing. Each call names the durable whose step waits, as attempted's does. Nil outside tests.
	retrying atomic.Pointer[func(d *heldDurable, wait time.Duration)]
	// checked, when set, runs after each of the intake's checks of its durable (heldDurable.run's
	// check arm, heldDurable.check), once the check has ended and the run loop has armed its next
	// check, so a test waits for the checks it asserts about rather than for a span of the clock, and
	// a test that moves the hold clock on it moves it past an armed tick (heldDurable.run). Nil
	// outside tests.
	checked atomic.Pointer[func()]
	// awaitingSettings, when set, runs as Intake.Run begins to wait for its settings cache's first
	// read (SettingsCache.Read), so a test knows the intake is waiting for it. Nil outside tests.
	awaitingSettings atomic.Pointer[func()]
	// settingsWaiting, when set, runs after each reload of a SettingsCache built with this tuning
	// (newSettingsCache, which startIntakes calls with it), told whether that read requested a retry.
	// The loop arms a retry timer only after Pass returns. A test must observe the clock itself
	// to synchronize with timer arming. Nil outside tests.
	settingsWaiting atomic.Pointer[func(retrying bool)]
	// recordWatchAttached, when set, runs each time the CI record watch has started its watch of
	// the bucket and before it marks every issue with an open head (recordWatch.watch), so a test
	// writes between the two or waits for an attach rather than for a span of the clock. Nil
	// outside tests.
	recordWatchAttached atomic.Pointer[func()]
	// log is where the intake side writes its lines: both intakes, their deliveries, callNATS,
	// and the SettingsCache startIntakes builds for them. newIntakeTuning sets the default logger
	// as it is at that moment, which is what those lines went to before, so a program that sets
	// no logger of its own writes exactly what it wrote. A test sets a logger over a buffer of its
	// own (captureIntakeLogs) and reads its own intakes' lines without the default's.
	log *slog.Logger
}

// newIntakeTuning is production's tuning, a new one for each call, logging to the default logger
// as it is when newIntakeTuning is called.
func newIntakeTuning() *intakeTuning {
	tuning := &intakeTuning{
		messageTimeout:          intakeMessageTimeout,
		maxAckPending:           intakeMaxAckPending,
		ackLanding:              intakeAckLanding,
		stopBudget:              intakeStopBudget,
		clock:                   clock.Real(),
		callClock:               clock.Real(),
		headWriteMaxDeliveries:  headWriteMaxDeliveries,
		headWriteRedeliverAfter: headWriteRedeliverAfter,
		createDurable:           addDurable,
		fallbackRetry:           intakeFallbackRetry,
		log:                     slog.Default(),
	}
	tuning.callWait.Store(int64(bus.ConnLockWait))
	tuning.drainWait.Store(int64(natsgo.DefaultDrainTimeout))
	return tuning
}

func addDurable(js natsgo.JetStreamContext, config *natsgo.ConsumerConfig, opts ...natsgo.JSOpt) (*natsgo.ConsumerInfo, error) {
	info, err := js.AddConsumer(bus.Stream, config, opts...)
	eventline.APIError("addDurable", "CONSUMER.CREATE", err)
	return info, err
}

// IntakeOption sets a part of an intake's tuning a caller outside this package may set:
// StartIntakes and NewHeldDurable take them.
type IntakeOption func(*intakeTuning)

// WithTakeDeadline ends each try to take the durable, the hold's read and take and the step
// before a take-over, at deadline in place of production's bounds from the try's start
// (intakeTuning.takeDeadline). Every process passes it, and only a test process gives it a deadline
// other than the zero value (DISPATCH_TEST_INTAKE_TAKE_DEADLINE in cmd/dispatch): the moment its
// own waits give up.
func WithTakeDeadline(deadline clock.Deadline) IntakeOption {
	return func(tuning *intakeTuning) { tuning.takeDeadline = deadline }
}

// IntakeLimits lowers the delivery intake's head-write bounds for a test build of the server
// (cmd/dispatch's build settings): the deliveries an envelope whose own write failed gets before
// the intake gives it up (headWriteMaxDeliveries), and the delay of each of its hand-backs
// (headWriteRedeliverAfter). A zero field keeps production's bound, so the zero IntakeLimits is
// production's.
type IntakeLimits struct {
	HeadWriteMaxDeliveries  uint64
	HeadWriteRedeliverAfter time.Duration
}

// WithIntakeLimits runs the intakes under limits.
func WithIntakeLimits(limits IntakeLimits) IntakeOption {
	return func(tuning *intakeTuning) {
		tuning.headWriteMaxDeliveries = cmp.Or(limits.HeadWriteMaxDeliveries, tuning.headWriteMaxDeliveries)
		tuning.headWriteRedeliverAfter = cmp.Or(limits.HeadWriteRedeliverAfter, tuning.headWriteRedeliverAfter)
	}
}

// tunedBy is production's tuning (newIntakeTuning) with options applied.
func tunedBy(options []IntakeOption) *intakeTuning {
	tuning := newIntakeTuning()
	for _, option := range options {
		option(tuning)
	}
	return tuning
}
