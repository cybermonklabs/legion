//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package delivery

import (
	"log/slog"
	"sync/atomic"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
)

type intakeTuning struct {
	messageTimeout          time.Duration
	maxAckPending           int
	ackLanding              time.Duration
	stopBudget              time.Duration
	takeDeadline            clock.Deadline
	shortHolds              bool
	reportEveryStandby      bool
	clock                   intakeClock
	callClock               intakeClock
	headWriteMaxDeliveries  uint64
	headWriteRedeliverAfter time.Duration
	createDurable           func(js natsgo.JetStreamContext, config *natsgo.ConsumerConfig, opts ...natsgo.JSOpt) (*natsgo.ConsumerInfo, error)
	fallbackRetry           time.Duration
	callWait                atomic.Int64
	drainWait               atomic.Int64
	stopArmed               atomic.Pointer[func()]
	beforeRelease           atomic.Pointer[func()]
	attempted               atomic.Pointer[func(d *heldDurable)]
	retrying                atomic.Pointer[func(d *heldDurable, wait time.Duration)]
	checked                 atomic.Pointer[func()]
	awaitingSettings        atomic.Pointer[func()]
	settingsWaiting         atomic.Pointer[func(retrying bool)]
	recordWatchAttached     atomic.Pointer[func()]
	log                     *slog.Logger
}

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
	return js.AddConsumer(bus.Stream, config, opts...)
}

// historyTimeout is the deadline of a pull request's history read of the intake's own
// (recordPullRequestHead), armed on the intake's clock inside the handler's messageTimeout: two
// thirds of it, 40 s of production's minute. A cold history of #10241's 6,829 commits costs 32
// calls: its commit list's 3 pages, the pull request and its comparison's page 1, one after
// another, and then 27 pages two at a time (intakeHistoryWidth), 19 rounds of calls in all, about
// 26 s at 1.37 s a page, so it fits it, as the longest history a read takes does
// (intakeHistoryWidth), and the head write that follows keeps the rest.
func (t *intakeTuning) historyTimeout() time.Duration {
	return t.messageTimeout * 2 / 3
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

// ShortTestIntakeRenewal is the renewal and check period used with WithShortTestHolds.
const ShortTestIntakeRenewal = intakeHoldRenew / 2

// WithShortTestHolds halves the expiry, renewal and standby poll intervals together, so a
// subprocess test need not move the database's clock ahead of the stopped holder's loss timer.
// The loss margin, statement budgets and ownership checks are unchanged.
func WithShortTestHolds(enabled bool) IntakeOption {
	return func(tuning *intakeTuning) { tuning.shortHolds = enabled }
}

// WithTestStandbyReports reports every actual standby decision without changing timers or ownership.
func WithTestStandbyReports(enabled bool) IntakeOption {
	return func(tuning *intakeTuning) { tuning.reportEveryStandby = enabled }
}

func (t *intakeTuning) holdSchedule() (ttl, renew, poll time.Duration) {
	if t.shortHolds {
		return intakeHoldTTL / 2, ShortTestIntakeRenewal, durableBindInterval / 2
	}
	return intakeHoldTTL, intakeHoldRenew, durableBindInterval
}
func tunedBy(options []IntakeOption) *intakeTuning {
	tuning := newIntakeTuning()
	for _, option := range options {
		option(tuning)
	}
	return tuning
}
