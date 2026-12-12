// Package processor is webhook intake's private processor (R5, R6, R7, R8, R9, R10, R12 and R20
// of dispatch://INFRA-8421): it pulls the stored deliveries of envoy-intake-github and
// envoy-intake-slack apart, so a GitHub backlog never delays a Slack event, maps each with the
// listener's own mappers, publishes each envelope with a publication id keyed on the sender's id
// and the topic, records each CI observation, publishes each GitHub delivery's CI-lane observation
// or keeps the delivery for it (internal/intake/pending), and acknowledges the delivery only after.
// A body that does not decode is acknowledged and counted malformed; a delivery an envelope of
// which NATS refuses for good is written to the held bucket first (internal/intake/held). It
// deletes a delivery's object once the delivery is processed. At startup and once a minute, its
// reclaim lists both body stores and fences each unreferenced object an hour after this process
// first listed it. It hosts the CI fold and its summary loop. It refuses a hook list with a hook no
// sweep is built for or a second App (sweep.Plan), counts each stored delivery whose hook is not
// on the list, and, once the hand-over lets it (internal/intake/handover), runs the sweep of each
// hook on the list (internal/intake/sweep), the reconcile of the repositories Dispatch covers
// (internal/intake/reconcile), the answers to the CI store's verify and read requests of the
// repositories it covers (internal/intake/reads), and the hand-over's reader, which counts each
// change of the CI state and redelivery buckets that no intake processor or Dispatch fallback
// marked.
package processor

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cistore"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/intake/admission"
	"github.com/sjawhar/envoy/internal/intake/bodies"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/github"
	"github.com/sjawhar/envoy/internal/intake/handover"
	"github.com/sjawhar/envoy/internal/intake/held"
	"github.com/sjawhar/envoy/internal/intake/hooks"
	"github.com/sjawhar/envoy/internal/intake/pending"
	"github.com/sjawhar/envoy/internal/intake/reads"
	"github.com/sjawhar/envoy/internal/intake/reconcile"
	"github.com/sjawhar/envoy/internal/intake/sweep"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
)

// DrainLimit is the processor's drain limit, which the program passes to serviceboot.Run (R19):
// the durables' acknowledgement wait, after which a delivery the processor has not acknowledged
// comes back to its durable anyway.
const DrainLimit = 30 * time.Second

// Publisher publishes an envelope on each of its topics, keyed on its publication id, as the
// listener's publish path does (ghrename.Publishing over bus.Client): published is called for each
// topic, with whether the stream answered it a duplicate. An error that is bus.ErrRefused is a
// refusal for good.
type Publisher interface {
	PublishEachWithin(ctx context.Context, item contracts.Envelope, published func(topic string, duplicate, resent bool)) error
}

// CIRecorder records each CI observation of a GitHub delivery into the fold, a run's with Record
// and a suite's with RecordSuite, as the listener's webhook.CIRecorder does. The processor uses
// the error alone; the listener counts the fold's decision in its webhook metrics.
type CIRecorder interface {
	Record(ctx context.Context, observation contracts.CIObservation) (cistore.Decision, error)
	RecordSuite(ctx context.Context, observation contracts.CIObservation) (cistore.Decision, error)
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
	// Hooks is the hook list (ENVOY_INTAKE_HOOK_LIST): New refuses a list sweep.Plan refuses.
	Hooks hooks.List
	// GitHub carries each call of the sweep of the configured App's hook to GitHub's API at
	// GitHubAPI where the processor has no Cipher: a stand-in a test gives, each call recorded as
	// Cipher's would be (github.Recorder). Where both it and Cipher are nil the processor sweeps no
	// hook, and says so as it starts.
	GitHub    http.RoundTripper
	GitHubAPI string
	// Cipher is the processor's route to Cipher for its grants (R13): the broker's session client
	// and the signer of the enrollment its pod made. With it, the sweep of the configured App's
	// hook calls GitHub through the grant of the App's profile entry, Cipher's proxy putting the
	// App's token on each call, and starts once that grant is served; the processor holds no App
	// key and no token.
	Cipher *github.Cipher
	// Installations is the configured App's installations, from each account's login to its
	// installation id: an installation token's call names the installation of the account its
	// path names, and a covered repository of an account they do not name gets no read grant.
	// Where it is empty, New takes them from the App entry of the hook list (hooks.Hook's
	// Installations).
	Installations map[string]string
	// ReadProfile is the Cipher profile entry of the read grants (ENVOY_INTAKE_GITHUB_READ_PROFILE),
	// and Covered reads Dispatch's covered-repositories list they are asked for and the reconcile
	// reconciles; with Cipher and both, the processor keeps its read grants (ReadGrants). Where
	// Covered is nil, New reads it from Dispatch's route at DispatchURL (DISPATCH_URL) through
	// Dispatch, the transport that presents the processor's Dispatch credential
	// (github.DispatchTransport).
	ReadProfile string
	Covered     func(ctx context.Context) ([]string, error)
	DispatchURL string
	Dispatch    http.RoundTripper
	// ReadGitHub carries each call of the reconcile and the reads to GitHub's API at GitHubAPI
	// where the processor has no Cipher: a stand-in a test gives for the read grants, which names
	// every repository, each call recorded as Cipher's would be. With Cipher the read grants carry
	// them (ReadGrants). The processor runs its reconcile and its reads only with one of them and
	// Covered.
	ReadGitHub http.RoundTripper
	// Holder names this process in the leases it takes, the held records' timer's among them.
	Holder string
	// VerdictAppID and MentionTrigger are the listener's ENVOY_VERDICT_APP_ID and
	// ENVOY_GITHUB_MENTION_TRIGGER, which the mappers take; an empty trigger is the listener's
	// default, @legion.
	VerdictAppID   string
	MentionTrigger string
	// Verify is the listener's ENVOY_CI_VERIFY: a settlement waits for a read of its head.
	Verify bool
	// MergeWindowApp is the listener's ENVOY_MERGE_WINDOW_APP_ID, the App whose merge-window runs the
	// fold marks as the merge window's own (cistore.WithMergeWindowApp); empty marks no run.
	MergeWindowApp string
	// Clock is the clock each copy's age, each wait before a step's next try, the fold's waits and
	// its summary loop, each held record's next try and each object's age are read on.
	Clock clock.Clock
	// FaultRepositories is the allow-list of public test repositories. It never arms the fault.
	// FaultExit defaults to os.Exit; a test may observe the exit without ending its own binary.
	FaultRepositories []string
	FaultExit         func(int)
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
	// Each route and stage owns its materialization slots independently.
	admission *admission.Limiter
	// Test-only setters install these before Run; production leaves both nil.
	afterBodyRead func(context.Context, admission.Stage, delivery.Delivery)
	afterMapping  func(context.Context, admission.Stage, delivery.Delivery)

	// ci is the recorder shared by durable handling and held replay. Run binds the hosted
	// fold before starting either path; ciMu keeps it alive through an in-flight held replay.
	ciMu sync.RWMutex
	ci   CIRecorder

	processed, lateCopies, unlistedHooks, storeFull *metrics.Counter
	legacyHeld                                      *metrics.Gauge
	// github counts the GitHub calls and the grants, recorder records each GitHub call, live reads
	// the live grants, appGrant is the App entry's grant the sweep waits on and readGrants the read
	// grants; live, appGrant and readGrants are nil without Config.Cipher.
	github      *github.Metrics
	recorder    *github.Recorder
	live        *github.Live
	appGrant    *github.Keeper
	readGrants  *github.ReadGrants
	adminGitHub http.RoundTripper
	// sweeps is the sweep of each hook on the list (sweep.Plan), none where the processor has no
	// transport to GitHub; handover is the hand-over they, the reconcile and the reads wait for, and
	// reader its reader, which runs once the hand-over lets the loops start.
	sweeps   []*sweep.Sweeper
	handover *handover.Handover
	reader   *handover.Reader
	// pulls is the processor's record of pull requests, from the reconcile's listings and the
	// pull_request deliveries it processed since; answers answers the CI store's reads, reconciler
	// reconciles the covered repositories, and answerer answers Dispatch's coverage asks. Each is nil
	// where the processor runs no reconcile (openReads).
	pulls      *reads.Pulls
	answers    *reads.Reads
	reconciler *reconcile.Reconciler
	answerer   *handover.Answerer
	// verifyWatch is the process's one watch of the verify requests, which every writer of the
	// reads and the reconcile lists them from (cistore.NewVerifyWatch).
	verifyWatch *cistore.VerifyWatch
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

	// draining is closed by Drain, which stops the pulls of Run; started is closed once Run has
	// opened the fold and started its pulls, and done once Run has returned.
	drainOnce               sync.Once
	fault                   atomic.Pointer[faultTarget]
	draining, started, done chan struct{}
	running                 atomic.Bool
}

// buckets are the key-value buckets the processor opens on its one client.
type buckets struct {
	ciState, evidence, redelivery, state, held bus.KeyValue
}

// openWait bounds each open of a bucket or the body store at New.
const openWait = bus.RequestTimeout

// New is the processor config describes: it refuses a hook list sweep.Plan refuses, opens each
// bucket and the body store on config.Bus, each of which the hub's provisioning made, and refuses
// a store that is absent.
func New(config Config) (*Processor, error) {
	if config.Bus == nil {
		return nil, errors.New("intake processor: no NATS client")
	}
	if config.Publisher == nil {
		return nil, errors.New("intake processor: no publisher")
	}
	planned, err := sweep.Plan(config.Hooks)
	if err != nil {
		return nil, fmt.Errorf("intake processor: %w", err)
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
	if len(config.Installations) == 0 {
		config.Installations = installationsOf(planned)
	}
	if config.Covered == nil && config.DispatchURL != "" && config.Dispatch != nil {
		config.Covered = reconcile.Dispatch{URL: config.DispatchURL, Transport: config.Dispatch}.Covered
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
	if b.evidence, err = cistore.OpenEvidenceBucket(ctx, conn, js); err != nil {
		return nil, fmt.Errorf("intake processor: open the CI evidence bucket: %w", err)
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
		admission:     admission.New(),
		ci:            config.CI,
		processed:     config.Metrics.NewCounter(ProcessedMetric, "Deliveries the intake processor acknowledged, by route and outcome."),
		lateCopies:    config.Metrics.NewCounter(LateCopiesMetric, "Copies the intake processor took more than 72 hours after they were stored, by hook."),
		unlistedHooks: config.Metrics.NewCounter(UnlistedHookMetric, "Stored deliveries whose hook is not on the intake processor's hook list, by hook."),
		storeFull:     config.Metrics.NewCounter(StoreFullMetric, "Writes of the intake processor a full store refused, by store."),
		legacyHeld:    config.Metrics.NewGauge(legacyHeldMetric, "CI records a head-gated listener left unsettled that the summary loop's last pass held back"),
		failures:      newFailureLines(failuresKept, LateCopyAge),
		fullStores:    map[string]bool{},
		routeBounds:   map[delivery.Route]int{},
		heldFull:      map[delivery.Route]int{},
		firstListed:   map[string]time.Time{},
		pendingListed: map[string]time.Time{},
		draining:      make(chan struct{}),
		started:       make(chan struct{}),
		done:          make(chan struct{}),
	}
	if err := p.openHeld(); err != nil {
		return nil, err
	}
	sweepTransport, err := p.openGitHub(planned)
	if err != nil {
		return nil, err
	}
	if err := p.openSweeps(planned, sweepTransport); err != nil {
		return nil, err
	}
	if err := p.openReads(); err != nil {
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
// both durables and processes each, until ctx ends or Drain stops it; once the hand-over lets it,
// it runs the sweep of each hook too (runSweeps), the reconcile and the reads (runReads), and the
// hand-over's reader (runReader). An end of ctx is a kill: it returns once its pulls, its sweeps,
// its reconcile, its reads and its reader, the deliveries in hand and the summary loop have
// stopped, and a delivery in hand is not acknowledged, so its durable gives it again after its
// acknowledgement wait. Drain stops the pulls, the sweeps, the reconcile, the reads and the reader
// alone, and Run returns once each delivery in hand is processed to its end.
func (p *Processor) Run(ctx context.Context) error {
	p.running.Store(true)
	defer close(p.done)
	// The fold writes envoy_ci_state through the processor's marked handle, as the reconcile and
	// the reads do, so the hand-over's reader counts none of its writes (R11).
	fold, err := cistore.Open(ctx, p.config.Bus.Connection(), p.config.Logger,
		cistore.WithKeyValue(p.buckets.ciState.MarkedBy(bus.IntakeProcessorMark)), cistore.WithVerify(p.config.Verify), cistore.WithClock(p.config.Clock),
		cistore.WithMergeWindowApp(p.config.MergeWindowApp), cistore.WithEvidenceBucket(p.buckets.evidence))
	if err != nil {
		return fmt.Errorf("intake processor: host the CI fold on %s: %w", bus.CIStateBucket, err)
	}
	defer fold.StopWatch()
	send, err := cistore.CIRevisionsSetting("on")
	if err != nil {
		return err
	}
	cistore.LogCIRevisionsSetting(p.config.Logger, send)
	revisions, err := jetstream.New(p.config.Bus.Connection())
	if err != nil {
		return fmt.Errorf("intake processor: open the CI revisions handle: %w", err)
	}
	var ci CIRecorder = fold
	if p.config.CI != nil {
		ci = p.config.CI
	}
	p.ciMu.Lock()
	p.ci = ci
	p.ciMu.Unlock()
	defer func() {
		p.ciMu.Lock()
		defer p.ciMu.Unlock()
		p.ci = p.config.CI
	}()
	// pulling ends at Drain or at ctx's end: the pulls of the three durables, the held records'
	// timer, which gives up its lease as it returns, and the reclaim. ctx alone ends the handling
	// of a delivery or a pending copy in hand, and settling ends once that handling has.
	pulling, stopPulls := context.WithCancel(ctx)
	defer stopPulls()
	go func() {
		select {
		case <-p.draining:
			stopPulls()
		case <-pulling.Done():
		}
	}()
	settling, stopSettling := context.WithCancel(ctx)
	defer stopSettling()
	summary := cistore.StartSummaryLoop(settling, fold, settlements{ctx: settling, publisher: p.config.Publisher, processor: p}, SummaryDebounce, SummaryTick, p.legacyHeld, p.config.Logger)
	revisionLoop, err := cistore.StartRevisionLoop(settling, fold, cistore.RevisionLoopConfig{Revisions: revisions, Send: send})
	if err != nil {
		stopSettling()
		<-summary
		return fmt.Errorf("intake processor: start the CI revision loop: %w", err)
	}
	defer func() {
		stopSettling()
		<-revisionLoop.Done()
	}()
	var pulls, handling sync.WaitGroup
	pulls.Go(func() { _ = p.heldTimer.Run(pulling) })
	pulls.Go(func() { p.runReclaim(pulling) })
	pulls.Go(func() { p.lane.Run(pulling, ctx) })
	pulls.Go(func() { p.runSweeps(pulling) })
	pulls.Go(func() { p.runReads(pulling) })
	pulls.Go(func() { p.runReader(pulling) })
	pulls.Go(func() { p.runGrants(pulling) })
	for _, route := range delivery.Routes() {
		pulls.Go(func() { p.pull(pulling, ctx, route, ci, &handling) })
	}
	close(p.started)
	pulls.Wait()
	handling.Wait()
	stopSettling()
	<-summary
	return nil
}

// Started is closed once Run has opened the fold and started its pulls.
func (p *Processor) Started() <-chan struct{} { return p.started }

// Drain stops the processor as the program's first signal does (R19): Run stops pulling from the
// durables envoy-intake-github, envoy-intake-slack and envoy-intake-ci-pending, processes each
// delivery and pending copy in hand to its acknowledgement, stops the summary loop and the fold's
// watch, and the held records' timer gives up its lease; then the processor's NATS client drains.
// It returns once all of that is done, or with ctx's error once ctx ends first, when the program
// exits with no further wait.
func (p *Processor) Drain(ctx context.Context) error {
	p.drainOnce.Do(func() { close(p.draining) })
	if p.running.Load() {
		select {
		case <-p.done:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	limit := DrainLimit
	if deadline, ok := ctx.Deadline(); ok {
		limit = time.Until(deadline)
	}
	if limit <= 0 {
		return context.DeadlineExceeded
	}
	return p.config.Bus.Drain(limit)
}

// settlements is the summary loop's publisher (cistore.Publisher) over the processor's one
// publisher: each settlement is published as a delivery's envelope is, its copy under a renamed
// repository's former name included, within the run's ctx, so a stop ends a publish in flight, and
// within the bus's own publish bound.
type settlements struct {
	ctx       context.Context
	publisher Publisher
	processor *Processor
}

func (s settlements) Publish(item contracts.Envelope) error {
	if err := s.publisher.PublishEachWithin(s.ctx, item, nil); err != nil {
		return err
	}
	return s.processor.afterSettlement(item)
}

// TryHeld is one pass of the held records' timer (held.Timer.Pass), which Run makes each time a
// record's next try comes due: under the timer's lease, it publishes each due record's delivery as
// Run publishes a stored one.
func (p *Processor) TryHeld(ctx context.Context) (held.Report, error) {
	return p.heldTimer.Pass(ctx)
}
