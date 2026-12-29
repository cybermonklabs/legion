//envoyboundary:allow import github.com/sjawhar/envoy/internal/bus dispatch://INFRA-7349
package delivery

import (
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
)

type intakeTuning struct {
	messageTimeout          time.Duration
	maxAckPending           int
	ackLanding              time.Duration
	stopBudget              time.Duration
	takeDeadline            clock.Deadline
	shortHolds              bool
	reportEveryStandby      bool
	fencedHold              bool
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

// WithFencedHold fences the handling of what the durable delivers by its hold's generation: each
// subscription a take-over makes first advances the hold's generation (duty.AdvanceGeneration), and
// the handling of what that subscription delivers runs under it (duty.WithFence), so a write the
// handling makes through duty.BeginFenced commits only while no later take-over of the durable has
// advanced it.
func WithFencedHold() IntakeOption {
	return func(tuning *intakeTuning) { tuning.fencedHold = true }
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
				"Rows the GitHub intake wrote in delivery_owed_envelopes for the reconcile, one per envelope not applied in the deliveries allowed, by kind; it counts the row written, not the acknowledgement that follows it"),
			startPastEnd: registry.NewCounter("dispatch_delivery_start_past_end_total",
				"Creations of a durable whose start lay past one read of the stream's end, or whose stream began again, by durable and where it started: first (the stream's first message: the durable was gone, a read showed the stream began again, or the start stayed past the end of each read within a second) or start (no read showed the stream began again and a later read reached the start)"),
			floorAges: map[string]int64{},
		}
		registry.NewGaugeSetFunc("dispatch_delivery_ack_floor_age_seconds",
			"Seconds a held durable's ack floor has stood while messages waited, from the first check that saw them wait, by durable; 0 when none is pending, when this process holds no durable, and after it stops or loses its hold; a check whose read of the durable fails keeps the last sample",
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

func (m *intakeMetrics) startedPastEnd(name, movedTo string) {
	if m != nil {
		m.startPastEnd.Inc([2]string{"name", name}, [2]string{"moved_to", movedTo})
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
