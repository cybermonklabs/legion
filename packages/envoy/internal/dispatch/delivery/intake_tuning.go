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

type IntakeOption func(*intakeTuning)

func WithTakeDeadline(deadline clock.Deadline) IntakeOption {
	return func(tuning *intakeTuning) { tuning.takeDeadline = deadline }
}

const ShortTestIntakeRenewal = intakeHoldRenew / 2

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
