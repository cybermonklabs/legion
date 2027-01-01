package delivery

import (
	"cmp"
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
)

type intakeTuning struct {
	intakeHooks

	repository              string
	messageTimeout          time.Duration
	maxAckPending           int
	ackLanding              time.Duration
	stopBudget              time.Duration
	takeDeadline            clock.Deadline
	clock                   intakeClock
	callClock               intakeClock
	mergedHeadClock         clock.Clock
	headWriteMaxDeliveries  uint64
	headWriteRedeliverAfter time.Duration
	createDurable           func(ctx context.Context, client *bus.Client, config *natsgo.ConsumerConfig) (*natsgo.ConsumerInfo, error)
	fallbackRetry           time.Duration
	callWait                atomic.Int64
	drainWait               atomic.Int64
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

// addDurable creates config's durable on the stream as the one create of a consumer the take-over
// has read as missing or deleted: bus.Client.CreateConsumer sends it under the action "create", which
// never updates a consumer, so the bus settles a refusal that another send could have drawn with a
// second send of the create on a connection of its own, and a grant that refuses the create is
// bus.ErrPublishDenied.
func addDurable(ctx context.Context, client *bus.Client, config *natsgo.ConsumerConfig) (*natsgo.ConsumerInfo, error) {
	return client.CreateConsumer(ctx, bus.Stream, *config)
}

// IntakeOption sets a part of an intake's tuning a caller outside this package may set:
// StartIntakes and NewHeldDurable take them.
type IntakeOption func(*intakeTuning)

// WithIntakeRepository limits the GitHub intake to the broker reader's repository.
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
// the intake keeps what failed or gives it up (headWriteMaxDeliveries), and the delay of each of
// its hand-backs (headWriteRedeliverAfter). A zero field keeps production's bound, so the zero
// IntakeLimits is production's.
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

func (t *intakeTuning) holdSchedule() (ttl, renew, poll time.Duration) {
	ttl, renew, poll = intakeHoldTTL, intakeHoldRenew, durableBindInterval
	t.runAfterHoldSchedule(&ttl, &renew, &poll)
	return ttl, renew, poll
}

func tunedBy(options []IntakeOption) *intakeTuning {
	tuning := newIntakeTuning()
	for _, option := range options {
		option(tuning)
	}
	return tuning
}
