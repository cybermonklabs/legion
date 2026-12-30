//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package delivery

import (
	"cmp"
	"log/slog"
	"sync/atomic"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
)

type intakeTuning struct {
	repository              string
	messageTimeout          time.Duration
	maxAckPending           int
	ackLanding              time.Duration
	stopBudget              time.Duration
	takeDeadline            clock.Deadline
	hooks                   intakeHooks
	clock                   intakeClock
	callClock               intakeClock
	mergedHeadClock         clock.Clock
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
	resultsSettler          ResultsSettler
	resultsBound            *metrics.Counter
}

func newIntakeTuning() *intakeTuning {
	tuning := &intakeTuning{
		messageTimeout:          intakeMessageTimeout,
		maxAckPending:           intakeMaxAckPending,
		ackLanding:              intakeAckLanding,
		stopBudget:              intakeStopBudget,
		clock:                   clock.Real(),
		callClock:               clock.Real(),
		mergedHeadClock:         clock.Real(),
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

func (t *intakeTuning) historyTimeout() time.Duration {
	return t.messageTimeout * 2 / 3
}

// IntakeOption sets a part of an intake's tuning a caller outside this package may set:
// StartIntakes and NewHeldDurable take them.
type IntakeOption func(*intakeTuning)

// WithIntakeRepository limits GitHub delivery and job intake to the broker reader's repository.
func WithIntakeRepository(repository string) IntakeOption {
	return func(tuning *intakeTuning) { tuning.repository = repository }
}

// WithTakeDeadline ends each try to take the durable's hold, its read and its take, at deadline in
// place of production's bound from the try's start (intakeTuning.takeDeadline). Every process passes
// it, and only a test process gives it a deadline other than the zero value
// (DISPATCH_TEST_INTAKE_TAKE_DEADLINE in cmd/dispatch): the moment its own waits give up.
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

// WithMergedHeadClock sets the clock that the merged-head reader's settler key scan, bounded by
// cistore.RecordWait, runs on: clock.Real() unless a test gives one, and when c is nil.
func WithMergedHeadClock(c clock.Clock) IntakeOption {
	return func(tuning *intakeTuning) {
		if c != nil {
			tuning.mergedHeadClock = c
		}
	}
}

// WithResultsSettler settles, at each closed and merged pull request the intake records, the
// results facts of the issue credited with it and of the issues behind its head branch
// (SettleMerge). Without it the intake settles no issue; it still records the facts a push or a
// merge group carries.
func WithResultsSettler(settler ResultsSettler) IntakeOption {
	return func(tuning *intakeTuning) { tuning.resultsSettler = settler }
}

// WithResultsWriterBound counts each event at which the intake reached its bound of GitHub reads
// of results facts in registry's ResultsWriterBound, under writer="intake". Without it the
// intake counts none, and still logs ResultsWriterBoundMessage.
func WithResultsWriterBound(registry *metrics.Registry) IntakeOption {
	return func(tuning *intakeTuning) { tuning.resultsBound = ResultsWriterBound(registry) }
}

func (t *intakeTuning) holdSchedule() (ttl, renew, poll time.Duration) {
	if ttl, renew, poll, short := t.hooks.shortSchedule(); short {
		return ttl, renew, poll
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
