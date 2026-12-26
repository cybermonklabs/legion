// Package service is envoy-fanout's service (cmd/fanout): one replica of Envoy's production
// fan-out. Run starts it on the replica's storage connection with Options, which carry the table's
// settings (Settings, ReadSettings) and the spec's times: it reads each store fan-out uses, which it
// never creates, then runs the scan arm (internal/fanout/scan), which contends for each partition of
// the partition count that no live owner holds and runs each it acquires. Health reports where the
// replica is, Handler serves that report on /healthz and /readyz with the service's metrics on
// /metrics, and Drain ends it. Each of its hooks (RegisterStandingMark, RegisterMoveBack,
// RegisterRetireEnd and RegisterBatchBoundReached) is registered once per replica, before the arm
// runs, so no partition runs on a built-in answer the registration replaces: a second
// registration, or one after that, fails the service's start or stops it, and never replaces a
// hook a partition runs with.
//
// The move-back endpoint is the handler registered on RegisterMoveBack, served on
// listenerwire.MoveBackSubject in listenerwire.MoveBackQueue; with none registered, the replica
// subscribes no such subject. A replica subscribes it once it has read its stores and frozen its
// hooks, the hub check running before this subscription, and before it reports healthy, and drops
// the subscription when its run ends, at Drain or where the arm stopped on its own, so a replica
// that does not serve answers nothing. It passes the handler, with the arm as its MoveOps
// (scan.Arm.Retire), only a request whose raw header block listenerwire.CheckMoveBackSender
// accepts, that block's length being Msg.Size() less the subject, the reply and the payload, since
// nats.go keeps no raw block on a core subscription; it answers any other request empty, with
// nothing done, since a CLIENTS client's answer aimed at the subject also reaches it as a request.
// A handler that fails, and a request handled once the run has ended, get no answer.
//
// The hold gauges are computed at each scrape, on the scrape's goroutine, from what each owner of
// the replica's partitions published (scan.Arm.HeldSessions), over its held sessions that have
// presence by the owner's presence reader (store.PresenceReader.Present) or whose mark.<sid> the
// registered standing-mark reader lists: native.FanoutHoldSecondsSeries is the longest such hold,
// now less its hold_at, and native.FanoutHoldOldestAgeSeries the largest age of the source such a
// hold position names, now less its stored time; each is 0 with none, carries no label beyond the
// scrape's and is exported from the service's start. A partition the replica no longer runs counts
// nothing. A standing-mark reader that answers an error counts every held session as standing, so
// the gauges can only read high while that read fails. The standing-mark series
// (listenerwire.FanoutStandingMarksSeries, FanoutStandingMarkOldestAgeSeries) are the count of the
// marks that reader lists and now less the oldest marked_at, 0 with none; they read the same on
// every replica, since the reader lists every standing mark whatever partition owns its session, so
// a reader of them takes their max across replicas, never their sum, and a scrape whose reader
// answers an error exports neither, so an absent series reads as unknown, not as no marks.
// Every store mutation, owner acquisition, consumer open and request subscription asks the shared
// hub gate through Config.Serving. The gate checks the storage connection and the current pinned
// connection, including replacements, against the compiled rule. A refusal cancels serving and
// closes owners without a checkpoint or liveness delete, and removes request subscriptions.
// A publish already handed to nats.go before a reconnect can still land; the gate refuses the next
// write rather than claiming to undo that publish.
//
// Past contracts.ClockSkewBound, the service stops serving, releases owned partitions without a
// held commit, samples ENVOY_NOTIFICATIONS at its leader each liveness interval, and contends
// again only after a reading below half the bound.
package service

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/fanout/scan"
	"github.com/sjawhar/envoy/internal/fanout/store"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/serviceboot"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsversion"
	"github.com/sjawhar/envoy/topology"
)

// Options are what Run runs the service with: the table's settings, the replica's pinned
// connection, its logger and the spec's times. The program fills each time from the spec's
// constants and reads none from the environment; a test passes shorter ones.
type Options struct {
	// Settings are the table's values (ReadSettings).
	Settings Values
	// Pinned is the replica's pinned connection (store.KeepPinnedClient), on which each owner
	// confirms each registration (scan.Config.Pinned); required.
	Pinned *store.PinnedClient
	// HubGate makes the required hub check over each connection the replica holds.
	HubGate bus.HubGateMaker
	// Logger takes what the service reports; nil is slog.Default.
	Logger *slog.Logger
	// CopyTTL is each copy's and marker's Nats-TTL: store.CopyTTL, the spec's 72 hours.
	CopyTTL time.Duration
	// CheckpointEvery is how long an owner leaves its progress uncommitted at most:
	// store.CheckpointEvery, one second.
	CheckpointEvery time.Duration
	// LivenessEvery is how often an owner renews its liveness key, store.LivenessEvery, and
	// ContendEvery how often the replica reads each partition's liveness key, store.LivenessReadEvery.
	LivenessEvery, ContendEvery time.Duration
	// FenceRefreshEvery is how often an owner stores a new version of its fences:
	// store.FenceRefreshEvery, 24 hours.
	FenceRefreshEvery time.Duration
	// AuthorityPassEvery is partition 0's authority pass interval, store.AuthorityPassEvery, and
	// AuthorityRewriteEvery the longest a key's sets in force go without a record,
	// protocol.AuthorityRewriteInterval, 24 hours.
	AuthorityPassEvery, AuthorityRewriteEvery time.Duration
	// ReadinessEvery is the readiness report and partition-zero batch interval.
	ReadinessEvery time.Duration
	// AbsenceLimit and WakeAfter are the protocol's stored-time bounds; RetirementResendEvery is
	// the minimum interval between requests for the same retirement.
	AbsenceLimit, RetirementResendEvery, WakeAfter time.Duration
	// Clock, which only a test sets, is the clock every owner's intervals run on and the hold
	// gauges' now; nil is the wall clock.
	Clock clock.Clock
	// HoldHooks, which only a test sets, are each owner's test seams of its session holds
	// (scan.HoldHooks).
	HoldHooks scan.HoldHooks
	// LagReadEvery is how often each owner reads its partition's oldest owed source again after
	// its acquisition, which the partition lag gauge exports; 0 for scan.DefaultLagReadEvery, one
	// minute. LagClock, which only a test sets, is the clock that read's timer runs on; nil is the
	// clock of the owners' other intervals.
	LagReadEvery time.Duration
	LagClock     clock.Clock
}

// check refuses options the service cannot run with, naming what is wrong: settings outside their
// rows' rules, no pinned connection, or a time that is not positive, since the service takes no
// default for any.
func (o Options) check() error {
	v := o.Settings
	switch {
	case v.Partitions < 1 || v.Partitions > listenerwire.FanoutMaxPartitions:
		return fmt.Errorf("service: %s is %d: want 1 to %d", PartitionsSetting, v.Partitions, listenerwire.FanoutMaxPartitions)
	case v.Batch < 1:
		return fmt.Errorf("service: %s is %d: want at least 1", BatchSetting, v.Batch)
	case v.ContextCap < minContextCap || v.ContextCap > listenerwire.CatchupSlotsMax:
		return fmt.Errorf("service: %s is %d: want %d to %d", ContextCapSetting, v.ContextCap, minContextCap, listenerwire.CatchupSlotsMax)
	case v.Holder == "":
		return fmt.Errorf("service: %s is empty", HolderSetting)
	case o.Pinned == nil:
		return errors.New("service: the options name no pinned connection")
	case o.HubGate == nil:
		return errors.New("service: Options.HubGate is required")
	}
	for _, t := range []struct {
		name  string
		value time.Duration
	}{
		{"CopyTTL", o.CopyTTL},
		{"CheckpointEvery", o.CheckpointEvery},
		{"LivenessEvery", o.LivenessEvery},
		{"ContendEvery", o.ContendEvery},
		{"FenceRefreshEvery", o.FenceRefreshEvery},
		{"AuthorityPassEvery", o.AuthorityPassEvery},
		{"AuthorityRewriteEvery", o.AuthorityRewriteEvery},
		{"ReadinessEvery", o.ReadinessEvery},
		{"AbsenceLimit", o.AbsenceLimit},
		{"RetirementResendEvery", o.RetirementResendEvery},
		{"WakeAfter", o.WakeAfter},
	} {
		if t.value <= 0 {
			return fmt.Errorf("service: Options.%s is %s: want a positive duration", t.name, t.value)
		}
	}
	return nil
}

// omit is the omitted-source fault's hook (fault_envoyfanoutfault.go): the sources it answers true
// for are omitted. Only a build with that file's tag sets it; nil omits nothing.
var omit func(subject string, seq uint64) bool

// armConfig is the scan arm's configuration of o: the settings' partition count, holder, Batch,
// context cap, agent-input cut and publisher-source check, judging by the contracts' lane table
// (native.PublisherSourceAllowed); the contracts' scope predicate, which the core asks with each
// project's visibility from the pass records; partition 0's authority writer reading the settings'
// projects from Cipher and each project's visibility from Dispatch's membership answer, as the
// projected token each token file holds; o's times; the pinned connection; the guard's unreadable
// subjects counted on unreadable; each owner's landing waits set on landingWait;
// each refused wake counted on wakesRefused; the omitted-source fault's hook, omit; and the
// replica's hooks, h.
func (o Options) armConfig(logger *slog.Logger, unreadable, wakesRefused *metrics.Counter, landingWait *metrics.FixedGauge, h *hooks) scan.Config {
	v := o.Settings
	return scan.Config{
		Partitions:             v.Partitions,
		Holder:                 v.Holder,
		ContextCap:             v.ContextCap,
		TTL:                    o.CopyTTL,
		Batch:                  v.Batch,
		ScopePermits:           native.ScopePermits,
		SourceCheck:            v.SourceCheck,
		PublisherSourceAllowed: native.PublisherSourceAllowed,
		AgentInputAfter:        v.AgentInputAfter,
		Authority: store.AuthorityConfig{
			Projects:      v.Projects,
			CipherURL:     v.CipherURL,
			CipherAccount: ciphertoken.NewAccountToken(CipherTokenFileSetting, v.CipherTokenFile),
			Visibility:    store.NewDispatchVisibility(v.DispatchURL, ciphertoken.NewAccountToken(DispatchTokenFileSetting, v.DispatchTokenFile), nil),
			PassEvery:     o.AuthorityPassEvery,
			RewriteEvery:  o.AuthorityRewriteEvery,
		},
		CheckpointEvery: o.CheckpointEvery,
		AbsenceLimit:    o.AbsenceLimit, WakeAfter: o.WakeAfter, RetirementResendEvery: o.RetirementResendEvery,
		LivenessEvery:     o.LivenessEvery,
		FenceRefreshEvery: o.FenceRefreshEvery,
		ContendEvery:      o.ContendEvery,
		Clock:             o.Clock,
		Logger:            logger,
		Pinned:            o.Pinned,
		Unreadable:        unreadable,
		LandingWait:       landingWait,
		WakesRefused:      wakesRefused,
		LagReadEvery:      o.LagReadEvery,
		LagClock:          o.LagClock,
		Omit:              omit,
		HoldHooks:         o.HoldHooks,
		RetireEnd:         h.retire,
		BatchBoundReached: h.batchBoundReached,
	}
}

func landingWaitGauge(registry *metrics.Registry, partitions uint32) *metrics.FixedGauge {
	values := make([]string, partitions)
	for n := range partitions {
		values[n] = strconv.FormatUint(uint64(n), 10)
	}
	return registry.NewFixedGauge("envoy_fanout_landing_wait_seconds",
		"Seconds a partition's owner has waited for its head values to land in ENVOY_NOTIFICATIONS, from the wait's start, by wait: start, before any copy, and boundary, the restore boundary; 0 while no wait is open.",
		metrics.Label{Name: "partition", Values: values},
		metrics.Label{Name: "wait", Values: []string{scan.LandingWaitStart, scan.LandingWaitBoundary}})
}

// PartitionLagSeries is the partition lag gauge: for each partition the replica owns, labelled
// partition with listenerwire.PartitionToken, now less the stored time of the partition's oldest
// owed source (scan.OwedRead.Lag).
const PartitionLagSeries = "envoy_fanout_partition_lag_seconds"

// WakesRefusedSeries counts each wake ENVOY_NOTIFICATIONS refuses, which the owner keeps in the
// session's wake key and sends again (scan.Config.WakesRefused).
const WakesRefusedSeries = "envoy_fanout_wakes_refused_total"

// storeReadEvery is how long the service waits after a read of a store that failed before it
// reads the store again, and storeReadTimeout bounds each read.
const (
	storeReadEvery   = time.Second
	storeReadTimeout = 5 * time.Second
)

// Service is one running replica of fan-out (Run).
type Service struct {
	conn     *nats.Conn
	client   *bus.Client
	pinned   *store.PinnedClient
	settings Values
	log      *slog.Logger
	clock    clock.Clock
	arm      *scan.Arm
	// registry is the service's metrics, which /metrics serves.
	registry *metrics.Registry
	// stop closes once Drain begins, which ends the context of the run and of everything it runs
	// (serviceboot.FromStop); done closes once the run has returned.
	stop, done chan struct{}

	mu sync.Mutex
	// health is the run's own report: starting, unhealthy while a store is missing or once the arm
	// has stopped on its own, healthy while the arm runs.
	health   listenerwire.Health
	draining bool
	// err is why the arm stopped on its own, nil while it runs or once it ended at the drain.
	err            error
	hooks          hooks
	failRun        context.CancelCauseFunc
	readinessEvery time.Duration
	hub            hubCheck
	cancelServing  context.CancelCauseFunc
	skewChanged    chan struct{}
	skewEvery      time.Duration
}

// Run starts the service on conn, the replica's storage connection as fan-out's storage user
// (store.DialStorage), which the arm and every owner it runs share, with opts, and returns at once:
// it reads each store fan-out uses (stores), each again every storeReadEvery until it reads, then
// runs the scan arm until Drain. It refuses options it cannot run with (Options.check), and runs
// with the guard's unreadable subjects exported at 0 for each stream fan-out guards
// (store.RegisterUnreadableSeries) from its start, envoy_fanout_landing_wait_seconds at 0 for
// each partition and wait (landingWaitGauge), and the hold gauges and the standing-mark
// series, each computed at the scrape (holdGauges). Its hooks (RegisterStandingMark,
// RegisterMoveBack, RegisterRetireEnd, RegisterBatchBoundReached) register between Run's return and
// the arm's run: a registration that fails stops the service, which Err then names.
func Run(conn *nats.Conn, opts Options) (*Service, error) {
	if err := opts.check(); err != nil {
		return nil, err
	}
	logger := cmp.Or(opts.Logger, slog.Default())
	registry := metrics.New()
	unreadable := bus.RegisterUnreadableSubjects(registry)
	store.RegisterUnreadableSeries(unreadable)
	wakesRefused := registry.NewCounter(WakesRefusedSeries, "Wakes ENVOY_NOTIFICATIONS refused, for room, for no stream capturing the wake's lane, or for any other cause; the owner keeps each in the session's wake key and sends it again.")
	wakesRefused.Declare()
	s := &Service{
		conn: conn, client: store.StorageClient(conn), pinned: opts.Pinned, settings: opts.Settings, log: logger,
		clock:    cmp.Or[clock.Clock](opts.Clock, clock.Real()),
		registry: registry, stop: make(chan struct{}), done: make(chan struct{}),
		readinessEvery: opts.ReadinessEvery,
		health:         listenerwire.Health{Status: listenerwire.HealthStarting, Error: "the fan-out service has not read its stores yet"},
	}
	s.hub.factory, s.hub.changed = opts.HubGate, make(chan struct{}, 1)
	registry.NewGaugeSetFunc("envoy_fanout_hub_check", "Whether the connected hub permits fan-out to serve.", func() []metrics.GaugeSample {
		s.hub.mu.Lock()
		defer s.hub.mu.Unlock()
		var value int64
		if s.hub.read && s.hub.err == nil {
			value = 1
		}
		return []metrics.GaugeSample{{Labels: [][2]string{{"rule", HubRuleLabel(natsversion.CurrentHubRule())}}, Value: value}}
	})
	cfg := opts.armConfig(logger, unreadable, wakesRefused, landingWaitGauge(registry, opts.Settings.Partitions), &s.hooks)
	cfg.Serving = s.serving
	var err error
	if s.arm, err = scan.New(conn, cfg); err != nil {
		return nil, err
	}
	s.registerHoldGauges()
	registry.NewGaugeSetFunc(PartitionLagSeries, "Seconds from the stored time of the partition's oldest owed source of ENVOY_NOTIFICATIONS to now, one series for each partition the replica owns: 0 where nothing is owed, and no series until the owner's read of it answers.", func() []metrics.GaugeSample {
		now := time.Now()
		var samples []metrics.GaugeSample
		for partition, read := range s.arm.OwedReads() {
			if lag, ok := read.Lag(now); ok {
				samples = append(samples, metrics.GaugeSample{Labels: [][2]string{{"partition", listenerwire.PartitionToken(partition)}}, FloatValue: lag.Seconds()})
			}
		}
		return samples
	})
	registry.NewFloatGaugeFunc("envoy_fanout_clock_skew_seconds", "Newest server-minus-replica clock skew in seconds.", func() float64 {
		reading, _ := s.arm.ClockSkew().Reading()
		return reading.Skew.Seconds()
	})
	s.skewChanged = make(chan struct{}, 1)
	s.skewEvery = opts.ContendEvery
	stopped, cancel := serviceboot.FromStop(context.Background(), s.stop)
	ctx, failRun := context.WithCancelCause(stopped)
	s.failRun = failRun
	go func() {
		defer close(s.done)
		defer cancel()
		watchCtx, stopWatch := context.WithCancel(ctx)
		watched, watchDone := make(chan struct{}), make(chan struct{})
		go func() {
			defer close(watchDone)
			s.watchHub(watchCtx, watched)
		}()
		defer func() {
			stopWatch()
			<-watchDone
		}()
		skewCtx, stopSkew := context.WithCancel(ctx)
		skewDone := make(chan struct{})
		go func() {
			defer close(skewDone)
			s.watchSkew(skewCtx)
		}()
		defer func() {
			stopSkew()
			<-skewDone
		}()
		<-watched
		s.run(ctx)
	}()
	return s, nil
}

// run reads the stores, then runs the arm until ctx ends, reporting each step in health.
func (s *Service) run(ctx context.Context) {
	err := s.serve(ctx)
	if cause := context.Cause(ctx); cause != nil && !errors.Is(cause, context.Canceled) {
		err = cause
	} else if ctx.Err() != nil {
		return
	}
	if err == nil {
		err = errors.New("service: the arm's run ended on its own")
	}
	s.mu.Lock()
	s.err = err
	s.health = listenerwire.Health{Status: listenerwire.HealthUnhealthy, Error: err.Error()}
	s.mu.Unlock()
	s.log.Error("fan-out's arm stopped", "error", err)
}

func (s *Service) serve(ctx context.Context) error {
	if err := s.awaitHub(ctx); err != nil {
		return err
	}
	if err := s.awaitStores(ctx); err != nil {
		return err
	}
	if err := s.hooks.freeze(); err != nil {
		return err
	}
	readinessCtx, stopReadiness := context.WithCancel(ctx)
	readinessDone := make(chan struct{})
	go func() {
		defer close(readinessDone)
		s.readiness(readinessCtx, s.readinessEvery, s.clock)
	}()
	defer func() {
		stopReadiness()
		<-readinessDone
	}()
	for {
		if err := s.awaitHub(ctx); err != nil {
			return err
		}
		if err := s.awaitSkew(ctx); err != nil {
			return err
		}
		serving, stopServing := context.WithCancelCause(ctx)
		s.mu.Lock()
		s.cancelServing = stopServing
		s.mu.Unlock()
		err := s.serveOnce(serving)
		cause := context.Cause(serving)
		interrupted := serving.Err() != nil
		if errors.Is(err, store.ErrClockSkewHold) {
			cause, interrupted = err, true
		}
		stopServing(nil)
		s.mu.Lock()
		s.cancelServing = nil
		s.mu.Unlock()
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !interrupted {
			return err
		}
		if errors.Is(cause, store.ErrClockSkewHold) {
			if err := s.arm.Release(ctx); err != nil {
				if s.hubError() == nil {
					return err
				}
				s.arm.Close()
			}
		} else {
			s.arm.Close()
		}
	}
}

// storeRead is one store the service reads before it runs the arm: how Health names it, and its
// read.
type storeRead struct {
	what string
	read func(ctx context.Context) error
}

// stores are the stores fan-out uses, each read at its stream's leader on the storage connection:
// ENVOY_NOTIFICATIONS, ENVOY_MAILBOXES and ENVOY_CONTROL; the buckets envoy_context_records,
// envoy_fanout, envoy_fanout_liveness, envoy_presence and envoy_session_positions; and each
// partition's durable on ENVOY_NOTIFICATIONS (scan.Durable) and on each reader bucket
// (scan.ReaderDurable).
func (s *Service) stores() []storeRead {
	stream := func(name string) func(context.Context) error {
		return func(ctx context.Context) error {
			_, err := s.client.StreamStatus(ctx, name, "")
			return err
		}
	}
	durable := func(stream, name string) func(context.Context) error {
		return func(ctx context.Context) error {
			_, err := s.client.ConsumerState(ctx, stream, name)
			return err
		}
	}
	readerBuckets := []string{native.PresenceBucket, native.PositionsBucket}
	reads := []storeRead{
		{"stream " + bus.Stream, stream(bus.Stream)},
		{"stream " + native.MailboxStream, stream(native.MailboxStream)},
		{"stream " + topology.ControlStream, stream(topology.ControlStream)},
		{"bucket " + native.ContextRecordsBucket, stream("KV_" + native.ContextRecordsBucket)},
		{"bucket " + topology.FanoutStateBucket, stream("KV_" + topology.FanoutStateBucket)},
		{"bucket " + topology.FanoutLivenessBucket, stream("KV_" + topology.FanoutLivenessBucket)},
	}
	for _, bucket := range readerBuckets {
		reads = append(reads, storeRead{"bucket " + bucket, stream("KV_" + bucket)})
	}
	for p := range s.settings.Partitions {
		reads = append(reads, storeRead{"durable " + scan.Durable(p) + " of stream " + bus.Stream, durable(bus.Stream, scan.Durable(p))})
		for _, bucket := range readerBuckets {
			reads = append(reads, storeRead{"durable " + scan.ReaderDurable(bucket, p) + " of bucket " + bucket, durable("KV_"+bucket, scan.ReaderDurable(bucket, p))})
		}
	}
	return reads
}

// awaitStores reads each store of stores in order, each until its read succeeds, and answers nil
// once every one has, or ctx's error once ctx ends. While a store does not exist Health is
// unhealthy, naming it, since fan-out creates no store; while its read fails otherwise, Health is
// starting, naming it and the failure.
func (s *Service) awaitStores(ctx context.Context) error {
	for _, read := range s.stores() {
		reported := ""
		for {
			readCtx, cancel := context.WithTimeout(ctx, storeReadTimeout)
			err := read.read(readCtx)
			cancel()
			if err == nil {
				break
			}
			if ctx.Err() != nil {
				return ctx.Err()
			}
			status, why := listenerwire.HealthStarting, fmt.Sprintf("waiting for %s, whose read failed: %v", read.what, err)
			if errors.Is(err, bus.ErrNoStream) || errors.Is(err, bus.ErrNoConsumer) {
				status, why = listenerwire.HealthUnhealthy, read.what+" does not exist, and fan-out creates no store"
			}
			if why != reported {
				reported = why
				s.report(status, why)
				s.log.Warn("fan-out waits for a store", "store", read.what, "reason", why)
			}
			timer := time.NewTimer(storeReadEvery)
			select {
			case <-timer.C:
			case <-ctx.Done():
				timer.Stop()
				return ctx.Err()
			}
		}
	}
	return nil
}

// report sets the run's own health to status, with why.
func (s *Service) report(status, why string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.health = listenerwire.Health{Status: status, Error: why}
}

// Health is the service's health now: starting until it has read every store, naming what it
// waits for; unhealthy while a store does not exist, naming it, and once the arm has stopped on its
// own; healthy while the arm runs, with the storage and pinned connections connected, and degraded
// while either is not; and degraded once Drain begins. A healthy replica's every owned partition is
// active: the arm runs a partition only once its owner has activated.
func (s *Service) Health() listenerwire.Health {
	s.mu.Lock()
	health, draining := s.health, s.draining
	s.mu.Unlock()
	hubErr := s.hubError()
	switch {
	case draining:
		return listenerwire.Health{Status: listenerwire.HealthDegraded, Error: "the fan-out service is draining"}
	case hubErr != nil:
		return listenerwire.Health{Status: listenerwire.HealthStarting, Error: hubErr.Error()}
	case health.Status != listenerwire.HealthHealthy:
		return health
	case s.conn.Status() != nats.CONNECTED:
		return listenerwire.Health{Status: listenerwire.HealthDegraded, Error: "the storage connection to NATS is not connected"}
	}
	if client := s.pinned.Client(); client == nil || !client.Connected() {
		return listenerwire.Health{Status: listenerwire.HealthDegraded, Error: "the pinned connection to NATS is not connected"}
	}
	return health
}

// Handler serves the service's health (Health) on /healthz and /readyz as listenerwire.Health, the
// one health body of Envoy's services, and its metrics on /metrics. Liveness, /healthz, answers 200
// but for an unhealthy service, which answers 503; readiness, /readyz, answers 200 only for a
// healthy one. So a starting service answers 200 and 503, a healthy one 200 and 200, a degraded one
// 200 and 503, and an unhealthy one 503 and 503.
func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.Handle("/metrics", s.registry.Handler())
	for _, path := range []string{"/healthz", "/readyz"} {
		mux.HandleFunc(path, func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet {
				w.Header().Set("Allow", http.MethodGet)
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			health := s.Health()
			status := http.StatusOK
			if health.Status == listenerwire.HealthUnhealthy || (path == "/readyz" && health.Status != listenerwire.HealthHealthy) {
				status = http.StatusServiceUnavailable
			}
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(health)
		})
	}
	return mux
}

// Drain ends the service: it reports that it drains, closes the stop channel, which ends the
// context of the run and of every owner and reader the arm runs, and waits for the run to return;
// then it drains the arm (scan.Arm.Drain), whose owner of partition 0 first waits, until ctx ends,
// for an authority pass under way, which runs on a context of its own that the stop does not end,
// and each owner then commits through its last settled source and takes its liveness key out, so
// another replica takes the partition at once. ctx bounds it. A second Drain drains what the first
// left.
func (s *Service) Drain(ctx context.Context) error {
	s.mu.Lock()
	if !s.draining {
		s.draining = true
		close(s.stop)
	}
	s.mu.Unlock()
	select {
	case <-s.done:
	case <-ctx.Done():
		return ctx.Err()
	}
	if s.hubError() != nil {
		s.arm.Close()
		return nil
	}
	if s.arm.ClockSkew().Held() != nil {
		return s.arm.Release(ctx)
	}
	return s.arm.Drain(ctx)
}

// Done closes once the service's run has returned: at Drain, or before it where the arm stopped on
// its own, which Err then names.
func (s *Service) Done() <-chan struct{} { return s.done }

// Err is why the arm stopped on its own, nil while it runs or once Drain ended it.
func (s *Service) Err() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.err
}

// Owned is each partition the replica runs now, in ascending order (scan.Arm.Owned).
func (s *Service) Owned() []uint32 { return s.arm.Owned() }

// Counts are what the replica's owners counted since it started (scan.Arm.Counts), among them each
// partition's most decided sources above its committed checkpoint at once, which Batch bounds.
func (s *Service) Counts() scan.Counts { return s.arm.Counts() }

// LastOwedRead is the last read of partition's oldest owed source by the replica's owner of it
// (scan.Partition.LastOwedRead), and false where the replica does not run the partition or before
// its owner's first answered read.
func (s *Service) LastOwedRead(partition uint32) (scan.OwedRead, bool) {
	return s.arm.LastOwedRead(partition)
}
