// Package processor is webhook intake's private processor (R5, R6, R7, R8, R9 and R20 of
// dispatch://INFRA-8421): it pulls the stored deliveries of envoy-intake-github and
// envoy-intake-slack apart, so a GitHub backlog never delays a Slack event, maps each with the
// listener's own mappers, publishes each envelope with a publication id keyed on the sender's id
// and the topic, records each CI observation, publishes each GitHub delivery's CI-lane observation
// or keeps the delivery for it (internal/intake/pending), and acknowledges the delivery only after.
// A body that does not decode is acknowledged and counted malformed; a delivery an envelope of
// which NATS refuses for good is written to the held bucket first (internal/intake/held). It
// deletes a delivery's object once the delivery is processed. At startup and once a minute, its
// reclaim lists both body stores and fences each unreferenced object an hour after this process
// first listed it. It hosts the CI fold and its summary loop.
package processor

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/intake/bodies"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/held"
	"github.com/sjawhar/envoy/internal/intake/hooks"
	"github.com/sjawhar/envoy/internal/intake/pending"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
)

// errNotBuilt is what each call answers until the processor is built.
var errNotBuilt = errors.New("intake processor: not built")

// Publisher publishes an envelope on each of its topics, keyed on its publication id, as the
// listener's publish path does (ghrename.Publishing over bus.Client): published is called for each
// topic, with whether the stream answered it a duplicate. An error that is bus.ErrRefused is a
// refusal for good.
type Publisher interface {
	PublishEachWithin(ctx context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) error
}

// CIRecorder records each CI observation of a GitHub delivery into the fold, a run's with Record
// and a suite's with RecordSuite, as the listener's webhook.CIRecorder does.
type CIRecorder interface {
	Record(ctx context.Context, observation contracts.CIObservation) error
	RecordSuite(ctx context.Context, observation contracts.CIObservation) error
}

// The processor's metrics (the spec's "Names a reader needs").
const (
	// ProcessedMetric counts each delivery the processor acknowledges, by route and outcome:
	// processed, malformed, held once its held record is written, or body_absent
	// when a late delivery or held record names an object already reclaimed.
	ProcessedMetric = "envoy_intake_processed_total"
	// LateCopiesMetric counts by hook each copy taken more than LateCopyAge after the receiver
	// stored it.
	LateCopiesMetric = "envoy_intake_late_copies_total"
	// UnlistedHookMetric counts by hook each stored delivery whose hook is not on the hook list.
	UnlistedHookMetric = "envoy_intake_unlisted_hook_deliveries_total"
	// StoreFullMetric counts by store each write of the processor a full store refused.
	StoreFullMetric = "envoy_intake_store_full_refusals_total"
	// legacyHeldMetric is the gauge the summary loop sets to the records a head-gated listener left
	// unsettled that its last pass held back, under the listener's name.
	legacyHeldMetric = "envoy_ci_legacy_records_held"
)

// The outcomes ProcessedMetric counts.
const (
	Processed  = "processed"
	Malformed  = "malformed"
	Held       = "held"
	BodyAbsent = "body_absent"
)

// LateCopyAge is the age past which a copy's envelopes can publish again:
// ENVOY_NOTIFICATIONS' duplicate window (contracts.DeliveryDuplicateWindow).
const LateCopyAge = contracts.DeliveryDuplicateWindow

// ReclaimAge is the minimum time since this process first listed an object
// before its reclaim can fence and delete it.
const ReclaimAge = time.Hour

// MaxRetryBackoff is the longest a delivery waits between two tries of a step that failed: the
// processor tries it again with a backoff that doubles from a second up to this, with no age limit.
const MaxRetryBackoff = time.Minute

// ReclaimInterval bounds the delay to an object's first listing and to each
// later pass. A restart starts a new first-listing hour.
const ReclaimInterval = time.Minute

// The summary loop's debounce and tick, the listener's defaults (ENVOY_CI_DEBOUNCE, ciSummaryTick):
// a record is settled once it has been quiet for SummaryDebounce, at the next instant of a grid of
// SummaryTick.
const (
	SummaryDebounce = 5 * time.Second
	SummaryTick     = time.Second
)

// Config is one processor.
type Config struct {
	// Bus is the processor's one NATS client, built with bus.WithStreamMessageReads(): it pulls
	// both durables, reads and deletes the body store's objects, and opens every bucket the
	// processor uses (envoy_ci_state, envoy_webhook_redelivery, envoy_intake_state and
	// envoy_intake_held), each opened, never made, so every key read is a stream message get from
	// the bucket's leader and none is a direct get.
	Bus *bus.Client
	// Publisher publishes the envelopes, a delivery's and the fold's settlements alike, as the
	// listener's one publisher does (ghrename.Publishing over Bus).
	Publisher Publisher
	// CIPublisher publishes the CI lane's observations to ENVOY_CI_EVENTS; Bus where nil
	// (bus.Client.PublishCIObservation).
	CIPublisher pending.Publisher
	// CI records the CI observations in place of the fold the processor hosts, as a test that reads
	// the observations does; where it is nil, they are recorded into the fold.
	CI CIRecorder
	// Hooks is the hook list (ENVOY_INTAKE_HOOK_LIST).
	Hooks hooks.List
	// Holder names this process in the leases it takes, the held records' timer's among them.
	Holder string
	// VerdictAppID and MentionTrigger are the listener's ENVOY_VERDICT_APP_ID and
	// ENVOY_GITHUB_MENTION_TRIGGER, which the mappers take; an empty trigger is the listener's
	// default, @legion.
	VerdictAppID   string
	MentionTrigger string
	// Verify is the listener's ENVOY_CI_VERIFY: a settlement waits for a read of its head.
	Verify bool
	// Clock is the clock each copy's age, each wait before a step's next try, the fold's waits and
	// its summary loop, each held record's next try and each object's age are read on.
	Clock clock.Clock
	// Logger takes the processor's lines, each one JSON line, and Metrics its metrics.
	Logger  *logging.Logger
	Metrics *metrics.Registry
}

// Processor is one running processor.
type Processor struct {
	config Config
	// buckets are the processor's key-value buckets, each opened on Config.Bus.
	buckets buckets
	// bodies is the body store, envoy_intake_bodies, which each object is read and deleted
	// through.
	bodies *bodies.Store
	// pendingBodies is the pending body store, envoy_intake_ci_pending_bodies, which each pending
	// copy's large body is put in and deleted from.
	pendingBodies *bodies.Store
	// lane is the CI lane: its publish, its pending copies and the pending durable's probe.
	lane *pending.Lane

	processed, lateCopies, storeFull *metrics.Counter
	legacyHeld                       *metrics.Gauge
	// failures remembers the failures this process has logged at ERROR (failureLines).
	failures *failureLines
	// fullStores remembers the stores this process has logged full (storeFull).
	fullMu     sync.Mutex
	fullStores map[string]bool

	// The timer and intake path share this store and its current gauge snapshot.
	heldStore   *held.Store
	heldTimer   *held.Timer
	routeBounds map[delivery.Route]int
	heldFull    map[delivery.Route]int

	reclaimMu     sync.Mutex
	firstListed   map[string]time.Time
	pendingListed map[string]time.Time
}

// buckets are the key-value buckets the processor opens on its one client.
type buckets struct {
	ciState, redelivery, state, held bus.KeyValue
}

// openWait bounds each open of a bucket or the body store at New.
const openWait = bus.RequestTimeout

// New is the processor config describes: it opens each bucket and the body store on config.Bus,
// each of which the hub's provisioning made, and refuses a store that is absent.
func New(config Config) (*Processor, error) {
	if config.Bus == nil {
		return nil, errors.New("intake processor: no NATS client")
	}
	if config.Publisher == nil {
		return nil, errors.New("intake processor: no publisher")
	}
	if config.Clock == nil {
		config.Clock = clock.Real()
	}
	if config.Holder == "" {
		config.Holder = id.New()
	}
	if config.Logger == nil {
		config.Logger = logging.New(config.Holder)
	}
	if config.Metrics == nil {
		config.Metrics = metrics.New()
	}
	ctx, cancel := context.WithTimeout(context.Background(), openWait)
	defer cancel()
	conn, js := config.Bus.Connection(), config.Bus.JS()
	open := func(bucket string) (bus.KeyValue, error) {
		kv, err := bus.OpenKeyValue(ctx, conn, js, bucket)
		if err != nil {
			return bus.KeyValue{}, fmt.Errorf("intake processor: open the bucket %s: %w", bucket, err)
		}
		return kv, nil
	}
	var b buckets
	var err error
	for _, opened := range []struct {
		name string
		kv   *bus.KeyValue
	}{
		{bus.CIStateBucket, &b.ciState},
		{bus.WebhookRedeliveryBucket, &b.redelivery},
		{bus.IntakeStateBucket, &b.state},
		{bus.IntakeHeldBucket, &b.held},
	} {
		if *opened.kv, err = open(opened.name); err != nil {
			return nil, err
		}
	}
	store, err := bodies.Open(js, bus.IntakeBodiesBucket)
	if err != nil {
		return nil, fmt.Errorf("intake processor: %w", err)
	}
	pendingStore, err := bodies.Open(js, bus.IntakeCIPendingBodiesBucket)
	if err != nil {
		return nil, fmt.Errorf("intake processor: %w", err)
	}
	p := &Processor{
		config:        config,
		buckets:       b,
		bodies:        store,
		pendingBodies: pendingStore,
		processed:     config.Metrics.NewCounter(ProcessedMetric, "Deliveries the intake processor acknowledged, by route and outcome."),
		lateCopies:    config.Metrics.NewCounter(LateCopiesMetric, "Copies the intake processor took more than 72 hours after they were stored, by hook."),
		storeFull:     config.Metrics.NewCounter(StoreFullMetric, "Writes of the intake processor a full store refused, by store."),
		legacyHeld:    config.Metrics.NewGauge(legacyHeldMetric, "CI records a head-gated listener left unsettled that the summary loop's last pass held back"),
		failures:      newFailureLines(failuresKept, LateCopyAge),
		fullStores:    map[string]bool{},
		routeBounds:   map[delivery.Route]int{},
		heldFull:      map[delivery.Route]int{},
		firstListed:   map[string]time.Time{},
		pendingListed: map[string]time.Time{},
	}
	if err := p.openHeld(); err != nil {
		return nil, err
	}
	if p.lane, err = pending.New(pending.Config{
		Bus: config.Bus, Publisher: config.CIPublisher, Bodies: pendingStore, Hooks: config.Hooks,
		Clock: config.Clock, Logger: config.Logger, Metrics: config.Metrics, Full: p.full,
	}); err != nil {
		return nil, fmt.Errorf("intake processor: %w", err)
	}
	return p, nil
}

// Run hosts the fold on envoy_ci_state and its summary loop, and takes the stored deliveries of
// both durables and processes each, until ctx ends. It returns once its pulls, the deliveries in
// hand and the summary loop have stopped; a delivery in hand when ctx ends is not acknowledged, so
// its durable gives it again after its acknowledgement wait.
func (p *Processor) Run(ctx context.Context) error {
	fold, err := cistore.Open(ctx, p.config.Bus.Connection(), p.config.Logger,
		cistore.WithKeyValue(p.buckets.ciState), cistore.WithVerify(p.config.Verify), cistore.WithClock(p.config.Clock))
	if err != nil {
		return fmt.Errorf("intake processor: host the CI fold on %s: %w", bus.CIStateBucket, err)
	}
	defer fold.StopWatch()
	var ci CIRecorder = fold
	if p.config.CI != nil {
		ci = p.config.CI
	}
	summary := cistore.StartSummaryLoop(ctx, fold, settlements{ctx: ctx, publisher: p.config.Publisher}, SummaryDebounce, SummaryTick, p.legacyHeld, p.config.Logger)
	var pulls, handling sync.WaitGroup
	pulls.Add(1)
	go func() {
		defer pulls.Done()
		_ = p.heldTimer.Run(ctx)
	}()
	pulls.Add(1)
	go func() {
		defer pulls.Done()
		p.runReclaim(ctx)
	}()
	pulls.Add(1)
	go func() {
		defer pulls.Done()
		p.lane.Run(ctx)
	}()
	for _, route := range delivery.Routes() {
		pulls.Add(1)
		go func() {
			defer pulls.Done()
			p.pull(ctx, route, ci, &handling)
		}()
	}
	pulls.Wait()
	handling.Wait()
	<-summary
	return nil
}

// settlements is the summary loop's publisher (cistore.Publisher) over the processor's one
// publisher: each settlement is published as a delivery's envelope is, its copy under a renamed
// repository's former name included, within the run's ctx, so a stop ends a publish in flight, and
// within the bus's own publish bound.
type settlements struct {
	ctx       context.Context
	publisher Publisher
}

func (s settlements) Publish(item contracts.Envelope) error {
	return s.publisher.PublishEachWithin(s.ctx, item, nil)
}

// TryHeld is one pass of the held records' timer (held.Timer.Pass), which Run makes each time a
// record's next try comes due: under the timer's lease, it publishes each due record's delivery as
// Run publishes a stored one.
func (p *Processor) TryHeld(ctx context.Context) (held.Report, error) {
	return p.heldTimer.Pass(ctx)
}
