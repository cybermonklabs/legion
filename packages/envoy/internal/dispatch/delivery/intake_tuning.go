//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package delivery

import (
	"cmp"
	"log/slog"
	"sync"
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
	shortHolds              bool
	reportEveryStandby      bool
	clock                   intakeClock
	callClock               intakeClock
	mergedHeadClock         clock.Clock
	headWriteMaxDeliveries  uint64
	headWriteRedeliverAfter time.Duration
	envelopeParkAge         time.Duration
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
	metrics                 *intakeMetrics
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
		envelopeParkAge:         envelopeParkAge,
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

// ShortTestIntakeRenewal is the renewal and check period used with WithShortTestHolds.
const ShortTestIntakeRenewal = intakeHoldRenew / 2

const shortTestHeadWriteRedeliverAfter = time.Second

// WithShortTestHolds halves the expiry, renewal and standby poll intervals together, so a
// subprocess test need not move the database's clock ahead of the stopped holder's loss timer.
// An event whose write was not stored is delivered again after shortTestHeadWriteRedeliverAfter,
// not headWriteRedeliverAfter. The loss margin, statement budgets and ownership checks are unchanged.
func WithShortTestHolds(enabled bool) IntakeOption {
	return func(tuning *intakeTuning) {
		tuning.shortHolds = enabled
		if enabled {
			tuning.headWriteRedeliverAfter = shortTestHeadWriteRedeliverAfter
		}
	}
}

// WithTestStandbyReports reports every actual standby decision without changing timers or ownership.
func WithTestStandbyReports(enabled bool) IntakeOption {
	return func(tuning *intakeTuning) { tuning.reportEveryStandby = enabled }
}

// WithMetrics counts the intake's parked envelopes, its durables' starts past the stream's end and
// the age of their ack floors on registry. Without it, or with a nil registry, nothing is counted.
func WithMetrics(registry *metrics.Registry) IntakeOption {
	return func(tuning *intakeTuning) { tuning.metrics = newIntakeMetrics(registry) }
}

// intakeMetrics is what the GitHub intake and its held durables count. Its methods count nothing
// on a nil *intakeMetrics.
type intakeMetrics struct {
	parked       *metrics.Counter
	startPastEnd *metrics.Counter

	mu        sync.Mutex
	floorAges map[string]int64
}

// One registry gets one set of series however many intakes or tunings count on it.
var intakeMetricsByRegistry sync.Map

func newIntakeMetrics(registry *metrics.Registry) *intakeMetrics {
	if registry == nil {
		return nil
	}
	made, _ := intakeMetricsByRegistry.LoadOrStore(registry, sync.OnceValue(func() *intakeMetrics {
		m := &intakeMetrics{
			parked: registry.NewCounter("dispatch_delivery_envelopes_parked_total",
				"Rows the GitHub intake wrote in delivery_owed_envelopes for the reconcile, one per authority envelope parked on its first failed delivery at or past the park age (35 minutes since the stream stored it, when the envelope becomes parkable; that delivery can start later, behind the other handlers of its key, and a lost acknowledgement adds the consumer's AckWait), by kind; it counts the row written, not the acknowledgement that follows it"),
			startPastEnd: registry.NewCounter("dispatch_delivery_start_past_end_total",
				"Creations of a durable a take-over moved to the stream's first message, by durable; moved_to is always first: the start lay past one read of the stream's end (a recorded start of a durable that was gone, or a durable's floor), or that read showed the stream was created after the durable, and its first message lay below that start; counted after the creation succeeds"),
			floorAges: map[string]int64{},
		}
		registry.NewGaugeSetFunc("dispatch_delivery_ack_floor_age_seconds",
			"Seconds since the stream stored the oldest message a held durable waits on (the first message the stream holds after its ack floor under its filters, read after the durable and not as one snapshot with it), by this process's clock, by durable; 0 when none is pending, when this process holds no durable, and after it stops or loses its hold; no series for a durable whose last check could not read the durable or that message, or found it delivering to another subscription",
			m.floorAgeSamples)
		return m
	}))
	return made.(func() *intakeMetrics)()
}

func (m *intakeMetrics) parkedEnvelope(kind string) {
	if m != nil {
		m.parked.Inc([2]string{"kind", kind})
	}
}

func (m *intakeMetrics) startedPastEnd(name string) {
	if m != nil {
		m.startPastEnd.Inc([2]string{"name", name}, [2]string{"moved_to", "first"})
	}
}

func (m *intakeMetrics) ackFloorAge(name string, age time.Duration) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.floorAges[name] = int64(age / time.Second)
}

// noFloorAge drops the floor-age sample of durable name, for a check that could not read the age or
// found the durable delivering to another subscription: the gauge then has no series for it, rather
// than the sample of a check before.
func (m *intakeMetrics) noFloorAge(name string) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	delete(m.floorAges, name)
}

func (m *intakeMetrics) floorAgeSamples() []metrics.GaugeSample {
	m.mu.Lock()
	defer m.mu.Unlock()
	samples := make([]metrics.GaugeSample, 0, len(m.floorAges))
	for name, age := range m.floorAges {
		samples = append(samples, metrics.GaugeSample{Labels: [][2]string{{"name", name}}, Value: age})
	}
	return samples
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
