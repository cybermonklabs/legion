package server

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/roleservice/authority"
	"github.com/sjawhar/envoy/internal/roleservice/generation"
	"github.com/sjawhar/envoy/internal/roleservice/jsstore"
	"github.com/sjawhar/envoy/internal/roleservice/markers"
	"github.com/sjawhar/envoy/internal/senderbudget"
	reconcile "github.com/sjawhar/envoy/internal/topology"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natsversion"
	"github.com/sjawhar/envoy/rolegeneration"
	"github.com/sjawhar/envoy/rolelease"
	"github.com/sjawhar/envoy/topology"
)

const (
	retryInitial  = 250 * time.Millisecond
	retryMaximum  = 5 * time.Second
	recheckPeriod = time.Minute
	passPeriod    = time.Minute
	startBound    = 30 * time.Second
	recheckBound  = 10 * time.Second
	storeTimeout  = bus.RequestTimeout

	marksProbeSession = "envoy-role-service"
)

// Credentials supplies the separate RPC and storage connection options and optional keepers for one attempt.
type Credentials func() (rpcOpt, storageOpt nats.Option, rpcKeeper, storageKeeper natscred.Keeper)

// Config configures one production role-service supervisor.
type Config struct {
	Values        Values
	Logger        *slog.Logger
	Metrics       *metrics.Registry
	Clock         clock.Clock
	Authority     *rolegeneration.Authority
	Credentials   Credentials
	RecheckPeriod time.Duration
	PassPeriod    time.Duration
}

// Supervisor owns connection-bound serving attempts, readiness and background loops.
type Supervisor struct {
	values        Values
	logger        *slog.Logger
	metrics       *metrics.Registry
	clock         clock.Clock
	authority     *rolegeneration.Authority
	credentials   Credentials
	recheckPeriod time.Duration
	passPeriod    time.Duration
	hubGate       func(rpc, storage *nats.Conn) *bus.HubGate

	markerPasses *metrics.Counter

	publicAnswered atomic.Bool
	marksRead      atomic.Bool

	mu         sync.RWMutex
	ready      bool
	generation uint64
	serving    func() bool
	reason     string
}

// New constructs a role-service supervisor that stays not-ready until an attempt passes all checks.
func New(cfg Config) *Supervisor {
	reg := cmp.Or(cfg.Metrics, metrics.New())
	logger := cmp.Or(cfg.Logger, slog.Default())
	clk := cmp.Or(cfg.Clock, clock.Real())
	s := &Supervisor{
		values:        cfg.Values,
		logger:        logger,
		metrics:       reg,
		clock:         clk,
		authority:     cfg.Authority,
		credentials:   cfg.Credentials,
		recheckPeriod: cmp.Or(cfg.RecheckPeriod, recheckPeriod),
		passPeriod:    cmp.Or(cfg.PassPeriod, passPeriod),
		reason:        "starting",
	}
	s.markerPasses = reg.NewCounter("envoy_role_marker_collection_passes_total", "Completed role bucket delete-marker collection passes, by bucket.")
	s.markerPasses.Declare([2]string{"bucket", rolelease.LeaseBucket})
	s.markerPasses.Declare([2]string{"bucket", rolelease.SuccessionBucket})
	reg.NewGaugeFunc("envoy_role_service_ready", "Whether the role service is currently serving an anchored generation.", func() int64 {
		if s.Ready() {
			return 1
		}
		return 0
	})
	reg.NewGaugeFunc("envoy_role_service_generation", "The holder generation currently served, or 0 while not ready.", func() int64 {
		if !s.Ready() {
			return 0
		}
		s.mu.RLock()
		defer s.mu.RUnlock()
		return int64(s.generation)
	})
	reg.NewGaugeFunc("envoy_roles_marks_reader_ready", "Whether the marks bucket accepted this replica's fenced read and, outside named-only, Dispatch has classified a project since the process started.", func() int64 {
		if s.marksReaderReady() {
			return 1
		}
		return 0
	})
	return s
}

// Ready reports whether the supervisor is currently serving an anchored generation.
func (s *Supervisor) Ready() bool {
	s.mu.RLock()
	ready, serving := s.ready, s.serving
	s.mu.RUnlock()
	return ready && serving != nil && serving()
}

func (s *Supervisor) markReady(attempt context.Context, result generation.Result, serving func() bool) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if attempt.Err() != nil {
		return false
	}
	s.ready = true
	s.generation = result.Copy.Body.Generation
	s.serving = serving
	s.reason = ""
	return true
}

func (s *Supervisor) markNotReady(reason string) {
	s.mu.Lock()
	s.ready = false
	s.generation = 0
	s.serving = nil
	s.reason = reason
	s.mu.Unlock()
}

func (s *Supervisor) marksReaderReady() bool {
	return s.marksRead.Load() && (s.values.ProjectAccessMode == projectAccessNamedOnly || s.publicAnswered.Load())
}

func (s *Supervisor) publicReader(attempt context.Context) (func(context.Context, string) (bool, error), func() bool) {
	read := publicProjectsOn(attempt, s.values, s.clock)
	if read == nil {
		return nil, nil
	}
	return func(ctx context.Context, project string) (bool, error) {
		public, err := read(ctx, project)
		if err == nil && project == roleservice.PublicProbeProject {
			s.publicAnswered.Store(true)
		}
		return public, err
	}, s.publicAnswered.Load
}

func (s *Supervisor) readMarks(attempt context.Context, marks *jsstore.MarksReader) {
	if s.marksRead.Load() {
		return
	}
	ctx, cancel := s.clock.WithTimeout(attempt, recheckBound)
	defer cancel()
	if _, err := marks.Read(ctx, marksProbeSession, jsstore.MarkReadOptions{Mode: jsstore.MarkReadFresh}); err != nil {
		if attempt.Err() == nil {
			s.logger.Info("the marks bucket has not accepted this replica's fenced read", "error", err)
		}
		return
	}
	s.marksRead.Store(true)
}

// Run supervises serving attempts until parent is cancelled.
func (s *Supervisor) Run(parent context.Context) error {
	if s.authority == nil && s.values.GenerationObject == "" {
		s.markNotReady("generation authority is not configured")
		<-parent.Done()
		return nil
	}
	auth, closeAuth, err := s.openAuthority(parent)
	if err != nil {
		if parent.Err() != nil {
			s.markNotReady("shutting down")
			return nil
		}
		return err
	}
	if closeAuth != nil {
		defer func() { _ = closeAuth() }()
	}
	object := authority.New(auth)
	backoff := retryInitial
	for {
		if parent.Err() != nil {
			s.markNotReady("shutting down")
			return nil
		}
		served, attemptErr := s.runAttempt(parent, object)
		if parent.Err() != nil {
			s.markNotReady("shutting down")
			return nil
		}
		if served {
			backoff = retryInitial
		}
		if attemptErr != nil {
			s.markNotReady(attemptErr.Error())
			s.logger.Warn("role service attempt ended", "error", attemptErr, "retry_in", backoff)
		}
		if err := s.clock.Sleep(parent, backoff); err != nil {
			s.markNotReady("shutting down")
			return nil
		}
		backoff = min(backoff*2, retryMaximum)
	}
}

func (s *Supervisor) openAuthority(parent context.Context) (*rolegeneration.Authority, func() error, error) {
	if s.authority != nil {
		return s.authority, nil, nil
	}
	backoff := retryInitial
	for {
		if parent.Err() != nil {
			return nil, nil, parent.Err()
		}
		openCtx, cancel := s.clock.WithTimeout(parent, startBound)
		auth, closer, err := rolegeneration.Open(openCtx, s.values.GenerationObject)
		cancel()
		if err == nil {
			return auth, closer, nil
		}
		s.markNotReady("generation authority unavailable: " + err.Error())
		s.logger.Warn("role service could not open generation authority", "error", err, "retry_in", backoff)
		if sleepErr := s.clock.Sleep(parent, backoff); sleepErr != nil {
			return nil, nil, sleepErr
		}
		backoff = min(backoff*2, retryMaximum)
	}
}

func (s *Supervisor) attemptCredentials() (rpcOpt, storageOpt nats.Option, rpcKeeper, storageKeeper natscred.Keeper) {
	if s.credentials != nil {
		return s.credentials()
	}
	reader := s.values.credential()
	rpcOpt, rpcKeeper = natscred.RoleRPC(reader)
	storageOpt, storageKeeper = natscred.RoleStorage(reader)
	return rpcOpt, storageOpt, rpcKeeper, storageKeeper
}

func (s *Supervisor) runAttempt(parent context.Context, object generation.Object) (bool, error) {
	defer s.marksRead.Store(false)
	attempt, cancelAttempt := context.WithCancel(parent)
	endAttempt := sync.OnceFunc(func() {
		cancelAttempt()
		s.markNotReady("serving attempt ended")
	})
	defer endAttempt()

	var keepersWG sync.WaitGroup
	rpcOpt, storageOpt, rpcKeeper, storageKeeper := s.attemptCredentials()
	dialClock := cancelableClock{Clock: s.clock, ctx: attempt}

	storageConn, err := bus.Dial("envoy-role-service-storage", s.values.NATSURLs, s.values.Lookup,
		bus.WithCredential(roleConnOption(storageOpt, endAttempt), nil),
		bus.WithInboxPrefix(natsgrant.RoleStorageInbox),
		bus.WithDialClock(dialClock),
		bus.WithLogger(s.logger),
	)
	if err != nil {
		return false, fmt.Errorf("dial role storage connection: %w", err)
	}
	rpcConn, err := bus.Dial("envoy-role-service-rpc", s.values.NATSURLs, s.values.Lookup,
		bus.WithCredential(roleConnOption(rpcOpt, endAttempt), nil),
		bus.WithInboxPrefix(natsgrant.RoleRPCInbox),
		bus.WithDialClock(dialClock),
		bus.WithLogger(s.logger),
	)
	if err != nil {
		storageConn.Close()
		return false, fmt.Errorf("dial role rpc connection: %w", err)
	}
	stopClose := context.AfterFunc(attempt, func() {
		rpcConn.Close()
		storageConn.Close()
	})
	defer func() {
		endAttempt()
		stopClose()
		rpcConn.Close()
		storageConn.Close()
		keepersWG.Wait()
	}()

	startKeeper := func(keeper natscred.Keeper, conn *nats.Conn) {
		if keeper == nil {
			return
		}
		keepersWG.Add(1)
		go func() {
			defer keepersWG.Done()
			keeper.Keep(attempt, conn)
			endAttempt()
		}()
	}
	startKeeper(storageKeeper, storageConn)
	startKeeper(rpcKeeper, rpcConn)

	startCtx, cancelStart := s.clock.WithTimeout(attempt, startBound)
	defer cancelStart()

	hubGate := s.hubGateFor(rpcConn, storageConn)
	if err := hubGate.Serving(startCtx); err != nil {
		return false, fmt.Errorf("hub compatibility check failed: %w", err)
	}

	stores, err := requiredStores(s.values.SenderLimit.PerMinute > 0)
	if err != nil {
		return false, err
	}
	if storageConn.ConnectedClusterName() == "" {
		reconcile.CapReplicas(stores, 1)
	}
	diffs, err := reconcile.Check(startCtx, attemptRequests{attempt: attempt, conn: storageConn}, stores)
	if err != nil {
		return false, fmt.Errorf("role store check failed: %w", err)
	}
	if len(diffs) > 0 {
		return false, fmt.Errorf("role stores differ from declared topology: %s", formatDifferences(diffs))
	}

	leaseBucket, err := jsstore.NewBucket(attempt, storageConn, rolelease.LeaseBucket)
	if err != nil {
		return false, err
	}
	successionBucket, err := jsstore.NewBucket(attempt, storageConn, rolelease.SuccessionBucket)
	if err != nil {
		return false, err
	}
	if _, err := leaseBucket.Info(startCtx); err != nil {
		return false, fmt.Errorf("role lease bucket identity check failed: %w", err)
	}
	if _, err := successionBucket.Info(startCtx); err != nil {
		return false, fmt.Errorf("role succession bucket identity check failed: %w", err)
	}
	mailbox, err := jsstore.NewMailbox(attempt, storageConn, native.MailboxStream)
	if err != nil {
		return false, fmt.Errorf("role mailbox open failed: %w", err)
	}
	notifications, err := jsstore.NewMailbox(attempt, storageConn, bus.Stream)
	if err != nil {
		return false, fmt.Errorf("notifications stream open failed: %w", err)
	}
	records, err := newLeaderRecords(attempt, storageConn)
	if err != nil {
		return false, err
	}
	budget, err := senderbudget.NewOn(attempt, storageConn, s.values.SenderLimit, s.clock.Now)
	if err != nil {
		return false, err
	}

	claims, err := jsstore.NewBucket(attempt, storageConn, bus.RoleClaimBucket)
	if err != nil {
		return false, err
	}
	presence := presenceReader{records}

	driver := generation.New(object, leaseBucket, mailbox, notifications, generation.Sources{
		Succession: successionBucket, Claims: claims, Presence: presence,
		Action: func(ctx context.Context, key string, record rolelease.SendRecord, now time.Time) (rolelease.ActionRead, rolelease.StreamPosition, error) {
			return roleservice.ActionEvidence(ctx, notifications, key, record, now)
		},
		Unattributed: func(_ context.Context, subject string, sequence uint64) {
			s.logger.Warn("role recovery passed over a stored message that names no role and cannot be read", "subject", subject, "sequence", sequence)
		},
	}, s.clock)
	stopInvalidate := context.AfterFunc(attempt, driver.Invalidate)
	defer func() {
		stopInvalidate()
		driver.Invalidate()
	}()

	result, err := driver.Start(startCtx)
	if err != nil {
		return false, fmt.Errorf("generation start failed: %w", err)
	}
	if !result.Serving() {
		return false, fmt.Errorf("generation not serving (%s)", result.Answer)
	}

	capacities := make(map[string]*jsstore.Capacity, 3)
	for _, stream := range []string{"KV_" + rolelease.LeaseBucket, native.MailboxStream, bus.Stream} {
		capacity, err := jsstore.NewCapacity(attempt, storageConn, stream)
		if err != nil {
			return false, fmt.Errorf("role store capacity identity check failed: %w", err)
		}
		capacities[stream] = capacity
	}
	legacy := legacyOn(records, s.clock)
	marks, err := jsstore.NewMarksReader(attempt, storageConn)
	if err != nil {
		return false, err
	}
	isPublicProject, publicAnswered := s.publicReader(attempt)
	engine, err := roleservice.New(roleservice.Config{
		Attempt:       attempt,
		Generation:    driver,
		Store:         leaseBucket,
		Mailbox:       mailbox,
		Notifications: notifications,
		Presence:      presence,
		Clock:         s.clock,
		RetryClock:    s.clock,
		Capacity: func(ctx context.Context, store string) (int64, error) {
			capacity := capacities[store]
			if capacity == nil {
				return 0, fmt.Errorf("role store %s has no attempt capacity reader", store)
			}
			return capacity.FreeRoom(ctx)
		},
		Legacy:          legacy.resolve,
		Budget:          budgetAdapter(budget),
		Execute:         executeOn(attempt, storageConn),
		Wake:            roleWake,
		IsPublicProject: isPublicProject,
		PublicAnswered:  publicAnswered,
		Logger:          s.logger,
		StoreTimeout:    storeTimeout,
		LegacyRoleRoute: true,
	})
	if err != nil {
		return false, err
	}
	retriesDone := make(chan struct{})
	go func() {
		defer close(retriesDone)
		engine.RunRetries()
	}()
	defer func() {
		endAttempt()
		<-retriesDone
	}()

	counted := func(bucket string) {
		s.markerPasses.Inc([2]string{"bucket", bucket})
	}
	leaseMarkers, err := markers.New(attempt, rolelease.LeaseBucket, result.Copy.Body.Generation, leaseBucket, s.clock, counted)
	if err != nil {
		return false, err
	}
	successionMarkers, err := markers.New(attempt, rolelease.SuccessionBucket, result.Copy.Body.Generation, successionBucket, s.clock, counted)
	if err != nil {
		return false, err
	}

	rpc, err := startRPC(attempt, rpcConn, s.values, engine, s.logger)
	if err != nil {
		return false, fmt.Errorf("register role micro service: %w", err)
	}
	defer func() {
		endAttempt()
		rpc.stop()
	}()
	if err := rpcConn.FlushWithContext(startCtx); err != nil {
		return false, fmt.Errorf("flush role rpc subscriptions: %w", err)
	}
	if err := engine.Start(startCtx); err != nil {
		if attempt.Err() != nil {
			return false, attempt.Err()
		}
		if _, ok := driver.State(); !ok {
			return false, fmt.Errorf("engine start lost serving authority: %w", err)
		}
		s.logger.Warn("role service initial pass reported errors", "error", err)
	}
	if err := attempt.Err(); err != nil {
		return false, err
	}

	if !s.markReady(attempt, result, func() bool {
		if attempt.Err() != nil || !rpcConn.IsConnected() || !storageConn.IsConnected() {
			return false
		}
		_, ready := driver.State()
		return ready
	}) {
		return false, attempt.Err()
	}
	s.logger.Info("role service serving", "generation", result.Copy.Body.Generation)

	var loopsWG sync.WaitGroup
	loopsWG.Add(4)
	go func() {
		defer loopsWG.Done()
		s.recheckLoop(attempt, driver, hubGate, endAttempt)
	}()
	go func() {
		defer loopsWG.Done()
		s.passLoop(attempt, driver, engine, marks, endAttempt)
	}()
	go func() {
		defer loopsWG.Done()
		if err := leaseMarkers.Run(attempt); err != nil && errors.Is(err, markers.ErrHistoryChanged) {
			s.logger.Warn("role lease bucket history changed; ending attempt", "error", err)
			endAttempt()
		}
	}()
	go func() {
		defer loopsWG.Done()
		if err := successionMarkers.Run(attempt); err != nil && errors.Is(err, markers.ErrHistoryChanged) {
			s.logger.Warn("role succession bucket history changed; ending attempt", "error", err)
			endAttempt()
		}
	}()

	<-attempt.Done()
	s.markNotReady("serving attempt ended")
	driver.Invalidate()
	rpc.stop()
	rpcConn.Close()
	storageConn.Close()
	loopsWG.Wait()
	return true, attempt.Err()
}

func (s *Supervisor) recheckLoop(attempt context.Context, driver *generation.Driver, hubGate *bus.HubGate, endAttempt func()) {
	ticks := clock.NewTicker(s.clock, s.recheckPeriod, false)
	defer ticks.Stop()
	for {
		select {
		case <-attempt.Done():
			return
		case <-ticks.C():
		}
		ticks.Took()
		ctx, cancel := s.clock.WithTimeout(attempt, recheckBound)
		keep, err := driver.Recheck(ctx)
		if keep {
			if gateErr := hubGate.Serving(ctx); gateErr != nil {
				keep, err = false, gateErr
			}
		}
		cancel()
		if !keep {
			if attempt.Err() == nil {
				s.logger.Warn("role service authority or hub recheck ended attempt", "error", err)
			}
			driver.Invalidate()
			endAttempt()
			return
		}
		ticks.Next()
	}
}

func (s *Supervisor) hubGateFor(rpcConn, storageConn *nats.Conn) *bus.HubGate {
	if s.hubGate != nil {
		return s.hubGate(rpcConn, storageConn)
	}
	return bus.NewHubGate(natsversion.ServiceRoleService, func() *nats.Conn { return rpcConn }, func() *nats.Conn { return storageConn })
}

func (s *Supervisor) passLoop(attempt context.Context, driver *generation.Driver, engine *roleservice.Engine, marks *jsstore.MarksReader, endAttempt func()) {
	ticks := clock.NewTicker(s.clock, s.passPeriod, false)
	defer ticks.Stop()
	s.readMarks(attempt, marks)
	for {
		select {
		case <-attempt.Done():
			return
		case <-ticks.C():
		}
		ticks.Took()
		if err := engine.Pass(attempt); err != nil && attempt.Err() == nil {
			s.logger.Warn("role service pass reported errors", "error", err)
		}
		s.readMarks(attempt, marks)
		if _, ok := driver.State(); !ok {
			endAttempt()
			return
		}
		ticks.Next()
	}
}

func budgetAdapter(budget *senderbudget.Budget) func(context.Context, string) (bool, time.Duration, error) {
	return func(ctx context.Context, sourceSession string) (bool, time.Duration, error) {
		charge, err := budget.Charge(ctx, sourceSession, senderbudget.AgentSource)
		if err != nil {
			return false, 0, err
		}
		if charge.Limited {
			return false, charge.RetryAfter, nil
		}
		return true, 0, nil
	}
}

func requiredStores(withBudget bool) ([]topology.Store, error) {
	want := map[string]bool{
		"KV_" + topology.RoleLeaseBucket:      true,
		"KV_" + topology.RoleSuccessionBucket: true,
		native.MailboxStream:                  true,
	}
	if withBudget {
		want["KV_"+topology.SenderBudgetBucket] = true
	}
	var stores []topology.Store
	for _, row := range topology.Declared() {
		if want[row.Name()] {
			stores = append(stores, row)
		}
	}
	if len(stores) != len(want) {
		return nil, fmt.Errorf("topology declares %d of %d required role stores", len(stores), len(want))
	}
	return stores, nil
}

func formatDifferences(diffs []reconcile.Difference) string {
	parts := make([]string, len(diffs))
	for i, d := range diffs {
		parts[i] = d.String()
	}
	return strings.Join(parts, "; ")
}

func roleConnOption(cred nats.Option, onDrop func()) nats.Option {
	return func(o *nats.Options) error {
		if cred != nil {
			if err := cred(o); err != nil {
				return err
			}
		}
		o.AllowReconnect = false
		o.MaxReconnect = 0
		o.ReconnectBufSize = -1
		o.ReconnectToServerCB = func([]nats.Server, nats.ServerInfo) (*nats.Server, time.Duration) { return nil, 0 }
		prevDisc := o.DisconnectedErrCB
		o.DisconnectedErrCB = func(nc *nats.Conn, err error) {
			if onDrop != nil {
				onDrop()
			}
			if prevDisc != nil {
				prevDisc(nc, err)
			}
		}
		prevClosed := o.ClosedCB
		o.ClosedCB = func(nc *nats.Conn) {
			if onDrop != nil {
				onDrop()
			}
			if prevClosed != nil {
				prevClosed(nc)
			}
		}
		return nil
	}
}

type cancelableClock struct {
	clock.Clock
	ctx context.Context
}

func (c cancelableClock) Sleep(ctx context.Context, d time.Duration) error {
	bound, cancel := context.WithCancel(ctx)
	stop := context.AfterFunc(c.ctx, cancel)
	defer func() {
		stop()
		cancel()
	}()
	if err := c.ctx.Err(); err != nil {
		return err
	}
	return c.Clock.Sleep(bound, d)
}
