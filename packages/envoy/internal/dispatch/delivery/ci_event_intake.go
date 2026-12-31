package delivery

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/eventline"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

const ciIntakeConnectionName = "dispatch-ci-intake"

const ciIntakeDurable = bus.DispatchCIDurable

// ReserveCIIntakeLeases reserves two connections for each durable: one for the intake goroutine
// to acquire and release its hold, and one for the renewal goroutine. The server reserves these
// connections even when NATS is not configured.
func ReserveCIIntakeLeases(callers *store.LeaseCallers) (DurableLeases, error) {
	return callers.ForAll(CIIntakeLeaseCallers()...)
}

func CIIntakeLeaseCallers() []string {
	var names []string
	for _, name := range CIIntakeDuties() {
		names = append(names, name, name+" renewal")
	}
	return names
}

func CIIntakeDuties() []string {
	var names []string
	for _, lane := range dedicatedCILanes {
		names = append(names, intakeHoldName(lane.positionKey))
	}
	return names
}

// StartDedicatedCIIntake starts the copy, receipt and repair consumers, each with its own
// hold and position. After ctx ends the returned function joins all three and closes the client.
func StartDedicatedCIIntake(ctx context.Context, connect func(name string) (*bus.Client, error), pool *store.Pool, leases DurableLeases, met *metrics.Registry, window CIWindow) (stop func(), err error) {
	return startDedicatedCIIntake(ctx, newCIIntakeTuning, connect, pool, leases, met, window)
}

func startDedicatedCIIntake(ctx context.Context, tuning func() *ciIntakeTuning, connect func(name string) (*bus.Client, error), pool *store.Pool, leases DurableLeases, met *metrics.Registry, window CIWindow) (stop func(), err error) {
	client, err := connect(ciIntakeConnectionName)
	if err != nil {
		return nil, fmt.Errorf("connect the CI intake: %w", err)
	}
	if met == nil {
		met = metrics.New()
	}
	registry := cievents.Default()
	var intakes []*CIIntake
	for _, lane := range dedicatedCILanes {
		intake := newCILane(tuning(), client, pool, leases, registry, lane.stream, lane.durable, lane.positionKey)
		if lane.stream != cievidence.ReceiptsStream {
			intake.window = window
		}
		intakes = append(intakes, intake)
	}
	copies := intakes[0]
	meters := registerCIIntakeMetrics(met, func() int {
		var held int
		for _, intake := range intakes {
			held += intake.heldCount()
		}
		return held
	}, copies.replayer.Attempts)
	windowFailures := ciIntakeWindowFailures(met)
	var running sync.WaitGroup
	for _, intake := range intakes {
		intake.metrics, intake.windowFailures = meters, windowFailures
		running.Go(func() { intake.Run(ctx) })
	}
	return sync.OnceFunc(func() {
		running.Wait()
		client.Close()
	}), nil
}

var dedicatedCILanes = [...]struct{ stream, durable, positionKey string }{
	{cievidence.CopiesStream, bus.DispatchCIDurable, bus.DispatchCICopiesPosition},
	{cievidence.ReceiptsStream, cievidence.ReceiptsDurable, cievidence.ReceiptsDurable},
	{bus.Stream, bus.DispatchCINotificationsDurable, bus.DispatchCINotificationsDurable},
}

// CIIntake is one process's CI-lane intake.
type CIIntake struct {
	tuning         *ciIntakeTuning
	nats           *bus.Client
	pool           *store.Pool
	leases         DurableLeases
	registry       *cievents.Registry
	replayer       *cievents.Replayer
	metrics        *ciIntakeMetrics
	holder         uuid.UUID
	stream         string
	durable        string
	positionKey    string
	window         CIWindow
	windowFailures *metrics.Counter

	epoch     atomic.Int64
	gone      atomic.Bool
	replaying bool
	// replayAfter is when the replay may try a batch again after a try failed
	// (ciIntakeTuning.replayRetryPause); zero after a try that did not fail.
	replayAfter time.Time
	backoff     time.Duration
	working     sync.WaitGroup
	open        ciOpenMessages
	openHeads   openHeadMarks
	frontier    ciDeliveryFrontier
	unsaved     []ciGap
	jumps       []ciJump
	unjudged    []ciDelivery
	seen        ciConsumerRead
	unjudgedOf  ciDeliveryFrontier
	oldEnd      oldEnd

	heldMu  sync.Mutex
	held    map[uint64]bool
	pending map[uint64][]func(cievents.HeldMessage)
}

func newCIIntake(tuning *ciIntakeTuning, client *bus.Client, pool *store.Pool, leases DurableLeases, registry *cievents.Registry, met *metrics.Registry) *CIIntake {
	if met == nil {
		met = metrics.New()
	}
	intake := newCILane(tuning, client, pool, leases, registry, bus.Stream, ciIntakeDurable, ciIntakeDurable)
	intake.metrics = registerCIIntakeMetrics(met, intake.heldCount, intake.replayer.Attempts)
	intake.windowFailures = ciIntakeWindowFailures(met)
	return intake
}

func newCILane(tuning *ciIntakeTuning, client *bus.Client, pool *store.Pool, leases DurableLeases, registry *cievents.Registry, stream, durable, positionKey string) *CIIntake {
	intake := &CIIntake{
		tuning: tuning, nats: client, pool: pool, leases: leases, registry: registry, holder: uuid.New(),
		stream: stream, durable: durable, positionKey: positionKey, held: map[uint64]bool{}, pending: map[uint64][]func(cievents.HeldMessage){},
		openHeads: openHeadMarks{pool: pool, log: tuning.log.With("durable", durable), intake: "dispatch ci intake"},
	}
	if durable == bus.DispatchCIDurable {
		intake.replayer = cievents.NewReplayer(registry, intake.publishReplay)
	}
	return intake
}

func ciIntakeWindowFailures(met *metrics.Registry) *metrics.Counter {
	return met.NewCounter("envoy_dispatch_ci_intake_window_failures_total",
		"Heads whose merge window view the CI intake could not record after a committed batch; the window's reconcile reads each again")
}

// Run binds the durable and delivers from it while this process holds its hold, until ctx ends: it
// tries every bindEvery, waiting for a durable the hub does not hold yet, and stands by while
// another process holds the hold. Once ctx ends it waits, up to the stop's budget, for the held
// work it started, under the hold, before it releases it (awaitHeldWork). It returns once the
// marking its bind started has ended (openHeadMarks), so no marking outlives the caller's pool.
func (c *CIIntake) Run(ctx context.Context) {
	defer c.openHeads.running.Wait()
	for {
		hold := c.bind(ctx)
		if hold == nil {
			c.awaitHeldWork()
			return
		}
		c.deliver(ctx, hold)
		if ctx.Err() != nil {
			c.awaitHeldWork()
		}
		c.open.clear()
		c.clearHolderGauges()
		releaseCtx, cancel := context.WithTimeout(context.Background(), intakeHoldRenew)
		if err := hold.Release(releaseCtx); err != nil {
			c.tuning.log.Error("dispatch ci intake: release the hold", "error", err)
		}
		cancel()
		if ctx.Err() != nil {
			return
		}
	}
}

const ciHeldWorkOutlived = "dispatch ci intake: held work still runs at the stop's budget; the stop goes on without it"

func (c *CIIntake) awaitHeldWork() {
	done := make(chan struct{})
	go func() {
		c.working.Wait()
		close(done)
	}()
	budget := time.NewTimer(c.tuning.stopBudget)
	defer budget.Stop()
	select {
	case <-done:
	case <-budget.C:
		c.tuning.log.Warn(ciHeldWorkOutlived, "held", c.heldCount(), "budget", c.tuning.stopBudget)
	}
}

func (c *CIIntake) bind(ctx context.Context) *duty.Hold {
	ticks := time.NewTicker(c.tuning.bindEvery)
	defer ticks.Stop()
	for {
		if hold := c.tryBind(ctx); hold != nil {
			return hold
		}
		select {
		case <-ctx.Done():
			return nil
		case <-ticks.C:
		}
	}
}

func (c *CIIntake) tryBind(ctx context.Context) *duty.Hold {
	bounded, cancel := context.WithTimeout(ctx, intakeHoldRenew)
	defer cancel()
	hold, err := duty.TryHold(bounded, c.leases, intakeHoldName(c.positionKey), c.holder, duty.HoldOptions{
		TTL: intakeHoldTTL, Renew: intakeHoldRenew, Margin: intakeHoldMargin, Logger: c.tuning.log, Clock: clock.Real(),
	})
	if err != nil || hold == nil {
		if err != nil && ctx.Err() == nil {
			c.tuning.log.Error("dispatch ci intake: take the hold", "error", err)
		}
		return nil
	}
	c.tuning.log.Info("dispatch ci intake: took the hold", "durable", c.durable)
	if !c.durableStands(ctx, hold) {
		c.releaseNow(hold)
		return nil
	}
	c.gone.Store(false)
	c.frontier = ciDeliveryFrontier{}
	if err := c.watch(ctx, c.seen); err != nil {
		c.tuning.log.Error("dispatch ci intake: the bind's watch", "error", err)
		c.releaseNow(hold)
		return nil
	}
	if c.replayer == nil {
		return hold
	}
	if err := cievents.RecordVersions(ctx, c.pool, c.registry); err != nil {
		c.tuning.log.Error("dispatch ci intake: record the projections' versions", "error", err)
		c.releaseNow(hold)
		return nil
	}
	if _, err := c.replayer.Due(ctx, c.pool, c.tuning.now()); err != nil {
		c.tuning.log.Error("dispatch ci intake: read whether a parked row is due", "error", err)
	}
	c.replaying = true
	c.metrics.bound.Set(1)
	c.openHeads.start(ctx, hold)
	return hold
}

func (c *CIIntake) durableStands(ctx context.Context, hold *duty.Hold) bool {
	for {
		err := c.ensureCIDurable(ctx)
		if err == nil {
			return true
		}
		if !errors.Is(err, errOldEnd) {
			c.tuning.log.Error("dispatch ci intake: bind the durable", "durable", c.durable, "error", err)
		}
		if !c.oldEnd.unsettled() {
			return false
		}
		select {
		case <-time.After(c.tuning.bindEvery):
		case <-hold.Lost():
			return false
		case <-ctx.Done():
			return false
		}
	}
}

func (c *CIIntake) ensureCIDurable(ctx context.Context) error {
	state, err := c.consumerInfo(ctx)
	if err != nil {
		return err
	}
	if c.stream != bus.Stream {
		bounded, cancel := context.WithTimeout(ctx, intakeHoldRenew)
		_, err = c.nats.CIStreamInfo(bounded, c.stream)
		cancel()
		if err != nil {
			return err
		}
		if !state.Exists {
			return errCIDurableGone
		}
		want := cievidence.CopiesSubjects
		if c.stream == cievidence.ReceiptsStream {
			want = cievidence.ReceiptsSubjects
		}
		return requireCIFilter(state.Config, want)
	}
	want := bus.DispatchCIDurableConfig()
	if c.durable == bus.DispatchCINotificationsDurable {
		want.Durable = c.durable
		want.FilterSubjects = nil
		want.DeliverPolicy = nats.DeliverAllPolicy
		want.FilterSubject = contracts.GithubCIRepairFilter()
	}
	if state.Exists {
		return c.bindCIDurableConfig(ctx, state, want)
	}
	stream, err := c.nats.NotificationStreamInfo(ctx)
	if err != nil {
		return err
	}
	position, err := readCIPosition(ctx, c.pool, c.positionKey, false)
	if err != nil {
		return err
	}
	if position.stored && position.epoch >= stream.Epoch {
		start, wentBack, err := c.settleEnd(ctx, position, stream)
		if err != nil {
			return err
		}
		if wentBack {
			if err := c.recordWentBack(ctx, position, start, stream); err != nil {
				return err
			}
		}
		want.DeliverPolicy = nats.DeliverByStartSequencePolicy
		want.OptStartSeq = max(start, stream.FirstSeq)
	}
	if hook := c.tuning.beforeCreate.Load(); hook != nil {
		if err := (*hook)(); err != nil {
			return err
		}
	}
	if err := c.nats.CreateCIDurable(ctx, want); err != nil {
		// Another creator can win even though we own this process's hold.
		if !errors.Is(err, bus.ErrDurableExists) {
			return err
		}
		state, err = c.consumerInfo(ctx)
		if err != nil {
			return fmt.Errorf("read durable after concurrent create: %w", err)
		}
		if !state.Exists {
			return errors.New("durable disappeared after concurrent create")
		}
		return c.bindCIDurableConfig(ctx, state, want)
	}
	return nil
}

func requireCIFilter(got nats.ConsumerConfig, want string) error {
	if got.FilterSubject == want && len(got.FilterSubjects) == 0 ||
		got.FilterSubject == "" && len(got.FilterSubjects) == 1 && got.FilterSubjects[0] == want {
		return nil
	}
	return fmt.Errorf("the CI durable has filters %q and %v, want only %q", got.FilterSubject, got.FilterSubjects, want)
}

func (c *CIIntake) bindCIDurableConfig(ctx context.Context, state bus.CIConsumerState, want nats.ConsumerConfig) error {
	got := state.Config
	if c.durable == bus.DispatchCINotificationsDurable {
		if err := requireCIFilter(got, want.FilterSubject); err != nil {
			return err
		}
	}
	if slices.Contains(want.FilterSubjects, contracts.GitHubCIReceiptFilter) && !slices.Contains(got.FilterSubjects, contracts.GitHubCIReceiptFilter) {
		old := slices.DeleteFunc(slices.Clone(want.FilterSubjects), func(s string) bool { return s == contracts.GitHubCIReceiptFilter })
		filters := slices.Clone(got.FilterSubjects)
		if got.FilterSubject != "" {
			filters = append(filters, got.FilterSubject)
		}
		slices.Sort(old)
		slices.Sort(filters)
		if !slices.Equal(old, filters) {
			return fmt.Errorf("the CI durable has unexpected filters and cannot safely add the receipt filter")
		}
		got.FilterSubject, got.FilterSubjects = "", want.FilterSubjects
		info, err := c.nats.UpdateCIDurable(ctx, got)
		if err != nil {
			return fmt.Errorf("add the receipt filter without replacing the CI durable: %w", err)
		}
		if info.Created.UnixMicro() != state.Created || info.AckFloor.Stream < state.AckFloorStreamSeq ||
			!slices.Contains(info.Config.FilterSubjects, contracts.GitHubCIReceiptFilter) {
			return fmt.Errorf("the receipt filter update did not preserve the CI durable and its position")
		}
		got = info.Config
	}
	if differences := bus.CIDurableDifferences(got, want); len(differences) != 0 {
		c.tuning.log.Warn("dispatch ci intake: durable differs from declaration", "durable", c.durable, "settings", differences)
	}
	return nil
}

func (c *CIIntake) releaseNow(hold *duty.Hold) {
	c.clearHolderGauges()
	ctx, cancel := context.WithTimeout(context.Background(), intakeHoldRenew)
	defer cancel()
	_ = hold.Release(ctx)
}

func (c *CIIntake) clearHolderGauges() {
	if c.replayer == nil {
		return
	}
	c.metrics.lag.Set(0)
	c.metrics.oldestPending.Set(0)
	c.metrics.bound.Set(0)
	c.metrics.unprovedOpen.clear(c.durable)
}

func (c *CIIntake) deliver(ctx context.Context, hold *duty.Hold) {
	delivering, stop := context.WithCancel(ctx)
	defer stop()
	go func() {
		select {
		case <-hold.Lost():
			c.tuning.log.Warn("dispatch ci intake: the hold is lost; it stops delivering", "durable", c.durable)
			stop()
		case <-delivering.Done():
		}
	}()
	var lastConsumerSeq uint64
	stale := false
	copyLane := c.positionKey == bus.DispatchCICopiesPosition
	for delivering.Err() == nil && !c.gone.Load() {
		from := c.seen
		var before int64
		if copyLane {
			var err error
			before, err = c.readCopyFetchEpoch(delivering)
			if err != nil {
				if delivering.Err() == nil {
					c.tuning.log.Error("dispatch ci intake: read the stream epoch before fetching copies", "error", err)
					c.pause(delivering)
				}
				return
			}
		}
		messages, err := c.nats.FetchCIFrom(delivering, c.stream, c.durable, ciFetchMax, c.tuning.fetchWait)
		if hook := c.tuning.afterFetch.Load(); hook != nil {
			(*hook)(delivering, len(messages), err)
		}
		var fetchedEpoch int64
		if copyLane && len(messages) > 0 {
			var recordErr error
			fetchedEpoch, recordErr = c.keepCopyFetches(delivering, before, messages)
			if recordErr != nil {
				c.tuning.log.Error("dispatch ci intake: record the fetched copies", "messages", len(messages), "error", recordErr)
				c.pause(delivering)
				return
			}
			if fetchedEpoch == 0 {
				c.handBack(messages)
				return
			}
		}
		sameFetchedStream := !copyLane || len(messages) == 0 || fetchedEpoch == from.of.epoch
		if delivering.Err() != nil {
			if sameFetchedStream {
				c.keepUnjudged(from, messages)
			}
			c.handBack(messages)
			return
		}
		failed := err != nil
		if failed {
			c.tuning.log.Error("dispatch ci intake: fetch", "durable", c.durable, "messages", len(messages), "error", err)
			stale = true
		}
		for _, msg := range messages {
			stale = stale || msg.ConsumerSeq <= lastConsumerSeq
		}
		checked := stale || len(messages) > 0
		if checked {
			epoch := c.epoch.Load()
			inHand := messages
			if !sameFetchedStream {
				inHand = nil
			}
			if err := c.watch(delivering, from, inHand...); err != nil {
				if delivering.Err() == nil {
					c.tuning.log.Error("dispatch ci intake: check the durable and the stream", "error", err)
				}
				c.handBack(messages)
				c.pause(delivering)
				return
			}
			stale = false
			if !sameFetchedStream || c.epoch.Load() != epoch || !c.attributed(from) {
				c.handBack(messages)
				messages = nil
				lastConsumerSeq = 0
			}
		}
		if len(messages) > 0 {
			c.handle(delivering, messages)
			lastConsumerSeq = messages[len(messages)-1].ConsumerSeq
		}
		if failed {
			c.pause(delivering)
		}
		if delivering.Err() == nil {
			if !checked {
				if err := c.watch(delivering, from); err != nil && delivering.Err() == nil {
					c.tuning.log.Error("dispatch ci intake: watch the stream", "error", err)
				}
			}
			c.checkParked(delivering, len(messages) > 0)
		}
		if c.replaying && delivering.Err() == nil && !c.tuning.now().Before(c.replayAfter) {
			c.replayBatch(delivering)
		}
		if hook := c.tuning.fetched.Load(); hook != nil {
			(*hook)(len(messages))
		}
		if failed {
			return
		}
	}
}

func (c *CIIntake) handBack(messages []bus.CIMessage) {
	for _, msg := range messages {
		_ = c.nak(msg)
	}
}

func (c *CIIntake) handBackOpen(messages []bus.CIMessage) {
	for _, msg := range messages {
		_ = c.nak(msg)
		c.open.settled(msg.StreamSeq, settledHandedBack)
	}
}

func (c *CIIntake) ack(msg bus.CIMessage, outcome eventline.AckOutcome) error {
	if err := msg.Ack(); err != nil {
		return err
	}
	c.writeAnswer(msg, outcome)
	return nil
}

func (c *CIIntake) nak(msg bus.CIMessage) error {
	if err := msg.Nak(); err != nil {
		return err
	}
	c.writeAnswer(msg, eventline.AckNak)
	return nil
}

func (c *CIIntake) nakWithDelay(msg bus.CIMessage, delay time.Duration) error {
	if err := msg.NakWithDelay(delay); err != nil {
		return err
	}
	c.writeAnswer(msg, eventline.AckNak)
	return nil
}

func (c *CIIntake) writeAnswer(msg bus.CIMessage, outcome eventline.AckOutcome) {
	metadata := &nats.MsgMetadata{
		Sequence:     nats.SequencePair{Consumer: msg.ConsumerSeq, Stream: msg.StreamSeq},
		NumDelivered: msg.NumDelivered,
	}
	eventline.NewDurableAck(c.durable, msg.Subject, metadata, outcome).Write()
}

func (c *CIIntake) pause(ctx context.Context) {
	c.backoff = retry.Backoff{Base: c.tuning.failureBackoff, Cap: ciFailureBackoffCap}.Next(c.backoff)
	_ = clock.Real().Sleep(ctx, c.backoff)
}

func (c *CIIntake) checkParked(ctx context.Context, starts bool) {
	if c.replayer == nil {
		return
	}
	due, err := c.replayer.Due(ctx, c.pool, c.tuning.now())
	if err != nil {
		if ctx.Err() == nil {
			c.tuning.log.Error("dispatch ci intake: read whether a parked row is due", "error", err)
		}
		return
	}
	if starts {
		c.replaying = c.replaying || due
	}
}

// replayBatch replays one batch of the due parked rows. A batch that fails, as one a row's lock
// conflict rolls back, is tried again after the next fetch that comes no sooner than
// replayRetryPause after the failure: a fetch that brings messages returns at once, so without the
// pause a row that conflicts on every try would roll a batch back after every fetch.
func (c *CIIntake) replayBatch(ctx context.Context) {
	outcome, err := c.replayer.Batch(ctx, c.pool, c.tuning.now())
	if err != nil {
		if ctx.Err() == nil {
			c.replayAfter = c.tuning.now().Add(c.tuning.replayRetryPause)
			c.tuning.log.Error("dispatch ci intake: replay parked rows", "error", err, "next_try_after", c.replayAfter)
		}
		return
	}
	c.replayAfter = time.Time{}
	if outcome.Rows < cievents.ReplayBatchSize {
		c.replaying = false
		c.checkParked(ctx, true)
	}
}

func (c *CIIntake) publishReplay(ctx context.Context, item contracts.Envelope) error {
	if hook := c.tuning.beforePublish.Load(); hook != nil {
		if err := (*hook)(); err != nil {
			return err
		}
	}
	_, err := c.nats.PublishStoredAck(ctx, item.Topic, item, item.SourceEventID)
	return err
}

func (c *CIIntake) handle(ctx context.Context, messages []bus.CIMessage) {
	epoch := c.epoch.Load()
	var batch, alone []bus.CIMessage
	newest, oldest := time.Time{}, time.Time{}
	var newestSeq uint64
	for _, msg := range messages {
		if c.isHeld(msg.StreamSeq) {
			continue
		}
		if msg.NumDelivered >= ciRepeatedDeliveries {
			alone = append(alone, msg)
		} else {
			batch = append(batch, msg)
		}
		newestSeq = max(newestSeq, msg.StreamSeq)
		if msg.Published.After(newest) {
			newest = msg.Published
		}
		if oldest.IsZero() || msg.Published.Before(oldest) {
			oldest = msg.Published
		}
	}
	if newestSeq == 0 {
		return
	}
	inFlight := make(map[uint64]time.Time, len(batch)+len(alone))
	for _, msg := range batch {
		inFlight[msg.StreamSeq] = msg.Published
	}
	for _, msg := range alone {
		inFlight[msg.StreamSeq] = msg.Published
	}
	c.open.fetched(inFlight)
	if err := c.recordFetch(ctx, epoch, newestSeq, newest, oldest); err != nil {
		c.tuning.log.Error("dispatch ci intake: record the fetch", "error", err)
		c.handBackOpen(batch)
		c.handBackOpen(alone)
		c.pause(ctx)
		return
	}
	if len(batch) > 0 {
		c.apply(ctx, epoch, batch, false)
	}
	for _, msg := range alone {
		c.apply(ctx, epoch, []bus.CIMessage{msg}, true)
	}
}

func (c *CIIntake) recordFetch(ctx context.Context, epoch int64, newestSeq uint64, newest, oldest time.Time) error {
	if hook := c.tuning.beforeFetchRecord.Load(); hook != nil {
		if err := (*hook)(); err != nil {
			return err
		}
	}
	if c.positionKey != bus.DispatchCICopiesPosition {
		return recordCIFetch(ctx, c.pool, c.positionKey, epoch, newestSeq, newest, oldest)
	}
	tx, err := c.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	writer := c.ciLaneWriter()
	if err := lockCopyWriter(ctx, tx, writer); err != nil {
		return err
	}
	if err := recordCIFetch(ctx, tx, c.positionKey, epoch, newestSeq, newest, oldest); err != nil {
		return err
	}
	if err := lockCIIntakeHold(ctx, tx, writer); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

func (c *CIIntake) apply(ctx context.Context, epoch int64, messages []bus.CIMessage, alone bool) {
	began := time.Now()
	raws := make([]cievents.Raw, len(messages))
	var newestSeq uint64
	var newest time.Time
	now := c.tuning.now()
	for i, msg := range messages {
		seq := msg.StreamSeq
		raws[i] = cievents.Raw{
			Stream: c.stream, Subject: msg.Subject, Data: msg.Data, StreamEpoch: epoch, StreamSeq: seq, PublishedAt: msg.Published,
			CanHold:          c.canHold,
			ParkLockConflict: alone && now.Sub(msg.Published) >= ciConflictParkAge,
			Hold: func(id, effect string, work func(cievents.HeldMessage)) {
				c.registerHold(seq, func(h cievents.HeldMessage) { work(c.claimSettled(h, id, effect)) })
			},
		}
		newestSeq = max(newestSeq, seq)
		if msg.Published.After(newest) {
			newest = msg.Published
		}
	}
	results, err := c.commit(ctx, epoch, raws, alone, newestSeq, newest)
	if err != nil {
		c.dropPending()
		if ctx.Err() == nil {
			c.tuning.log.Error("dispatch ci intake: a batch failed; it is handed back", "messages", len(messages), "error", err)
		}
		c.handBackOpen(messages)
		c.pause(ctx)
		return
	}
	c.backoff = 0
	c.metrics.applySeconds.Observe(time.Since(began).Seconds(), [2]string{"size", ciBatchSize(len(messages))})
	for i, result := range results {
		c.settle(messages[i], result, epoch)
	}
	c.recordWindow(ctx, results)
}

func (c *CIIntake) commit(ctx context.Context, epoch int64, raws []cievents.Raw, alone bool, newestSeq uint64, newest time.Time) ([]cievents.Result, error) {
	tx, err := c.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
	copyLane := c.positionKey == bus.DispatchCICopiesPosition
	if copyLane {
		if err := lockCopyWriter(ctx, tx, c.ciLaneWriter()); err != nil {
			return nil, err
		}
		if err := lockCopyPosition(ctx, tx, epoch); err != nil {
			return nil, err
		}
	}
	var results []cievents.Result
	if alone {
		result, err := cievents.ApplyAlone(ctx, tx, c.registry, raws[0])
		if err != nil {
			return nil, err
		}
		results = []cievents.Result{result}
	} else if results, err = cievents.ApplyBatch(ctx, tx, c.registry, raws); err != nil {
		return nil, err
	}
	var applied []cievents.Applied
	for _, result := range results {
		applied = append(applied, result.Applied...)
	}
	if copyLane {
		if err := clearCopyFetches(ctx, tx, epoch, raws, results); err != nil {
			return nil, err
		}
	}
	if err := cievents.MarkOwed(ctx, tx, applied); err != nil {
		return nil, err
	}
	if hook := c.tuning.beforeCommit.Load(); hook != nil {
		if err := (*hook)(); err != nil {
			return nil, err
		}
	}
	// Receipt readiness and the backfill's repair barrier need contiguous positions.
	// Their watchers record the broker's ACK floor after committed messages are acknowledged.
	if c.replayer != nil {
		if err := cievents.RecordApplied(ctx, tx, c.positionKey, epoch, newestSeq, newest); err != nil {
			return nil, err
		}
	}
	if c.stream == cievidence.ReceiptsStream {
		seqs := make([]int64, len(raws))
		for i, raw := range raws {
			seqs[i] = int64(raw.StreamSeq)
		}
		if _, err := tx.Exec(ctx, `insert into ci_receipt_commits (stream_epoch, seq) select $1, unnest($2::bigint[]) on conflict do nothing`,
			epoch, seqs); err != nil {
			return nil, err
		}
	}
	if copyLane {
		if err := lockCIIntakeHold(ctx, tx, c.ciLaneWriter()); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	c.window.Projections.committed(ciProjectionEvent, projectionCheckStatesOwed, oldestOwing(raws, results), time.Now())
	return results, nil
}

const ciRefused = "dispatch ci intake: refused a message outside the CI subjects"

const ciDuplicate = "dispatch ci intake: refused a copy of a message already applied"

func (c *CIIntake) settle(msg bus.CIMessage, result cievents.Result, epoch int64) {
	if result.Parked != "" {
		c.metrics.parked.Inc([2]string{"kind", result.Kind}, [2]string{"reason", result.Parked})
	}
	if result.Refused != "" {
		c.metrics.refused.Inc([2]string{"reason", result.Refused})
		if result.Refused == cievents.RefusedDuplicate {
			c.tuning.log.Warn(ciDuplicate, "reason", result.Refused, "stream_epoch", epoch, "stream_seq", msg.StreamSeq,
				"subject", msg.Subject)
		} else if result.Refused == cievents.RefusedReceipt {
			c.tuning.log.Error("dispatch ci intake: refused a CI receipt", "stream_epoch", epoch, "stream_seq", msg.StreamSeq,
				"subject", msg.Subject, "error", result.Err)
		} else {
			c.tuning.log.Error(ciRefused, "reason", result.Refused, "stream_epoch", epoch, "stream_seq", msg.StreamSeq,
				"subject", msg.Subject, "error", result.Err)
		}
	}
	if result.Replay && len(result.Applied) > 0 {
		c.metrics.replayed.Inc([2]string{"kind", result.Kind})
	}
	if len(result.Applied) > 0 && result.Outcome == cievents.Acknowledge {
		c.metrics.applied.Inc([2]string{"kind", result.Kind})
	}
	if result.Outcome == cievents.Acknowledge {
		cievents.CountRepairAnswer(c.metrics.repairAnswers, result)
	}
	switch result.Outcome {
	case cievents.Hold:
		c.open.settled(msg.StreamSeq, settledHeld)
		c.startHold(msg, result.Kind)
	case cievents.HandBackLater:
		c.forgetPending(msg.StreamSeq)
		_ = c.nakWithDelay(msg, c.tuning.retryLaterDelay)
		c.open.settled(msg.StreamSeq, settledHandedBack)
	default:
		c.forgetPending(msg.StreamSeq)
		_ = c.ack(msg, ciAckOutcome(result))
		c.open.settled(msg.StreamSeq, settledAcknowledged)
	}
}

func ciAckOutcome(result cievents.Result) eventline.AckOutcome {
	switch {
	case result.Parked == cievents.ParkedPoison, result.Parked == cievents.ParkedUndecodable,
		result.Refused == cievents.RefusedSubject, result.Refused == cievents.RefusedReceipt:
		return eventline.AckGiveUp
	}
	return eventline.AckAck
}

func (c *CIIntake) canHold() bool {
	c.heldMu.Lock()
	defer c.heldMu.Unlock()
	return len(c.held)+len(c.pending) < c.tuning.maxHeld
}

func (c *CIIntake) registerHold(seq uint64, work func(cievents.HeldMessage)) {
	c.heldMu.Lock()
	defer c.heldMu.Unlock()
	c.pending[seq] = append(c.pending[seq], work)
}

func (c *CIIntake) startHold(msg bus.CIMessage, kind string) {
	c.heldMu.Lock()
	works := c.pending[msg.StreamSeq]
	delete(c.pending, msg.StreamSeq)
	c.held[msg.StreamSeq] = true
	c.heldMu.Unlock()
	var ended sync.Once
	var counted sync.Once
	end := func() {
		ended.Do(func() {
			c.heldMu.Lock()
			delete(c.held, msg.StreamSeq)
			c.heldMu.Unlock()
		})
	}
	handle := cievents.HeldMessage{
		Ack: func() error {
			defer end()
			c.open.released(msg.StreamSeq, false)
			err := c.ack(msg, eventline.AckAck)
			if err == nil {
				counted.Do(func() { c.metrics.applied.Inc([2]string{"kind", kind}) })
			}
			return err
		},
		NakWithDelay: func(delay time.Duration) error {
			defer end()
			c.open.released(msg.StreamSeq, true)
			return c.nakWithDelay(msg, delay)
		},
		InProgress: msg.InProgress,
		StreamSeq:  msg.StreamSeq,
		StreamTime: msg.Published,
	}
	for _, work := range works {
		c.working.Go(func() { work(handle) })
	}
}

func (c *CIIntake) claimSettled(held cievents.HeldMessage, id, effect string) cievents.HeldMessage {
	ack, nak := held.Ack, held.NakWithDelay
	held.Ack = func() error {
		ctx, cancel := context.WithTimeout(context.Background(), intakeHoldRenew)
		defer cancel()
		if _, err := c.pool.Exec(ctx, `delete from ci_event_held where delivery_id = $1 and effect = $2`, id, effect); err != nil {
			return fmt.Errorf("dispatch ci intake: clear the pending claim of %s's %s before acknowledging it: %w", id, effect, err)
		}
		return ack()
	}
	held.NakWithDelay = func(delay time.Duration) error {
		ctx, cancel := context.WithTimeout(context.Background(), intakeHoldRenew)
		defer cancel()
		if _, err := c.pool.Exec(ctx, `with pending as (delete from ci_event_held where delivery_id = $1 and effect = $2)
			delete from applied_deliveries where delivery_id = $1 and effect = $2`, id, effect); err != nil {
			return fmt.Errorf("dispatch ci intake: drop the claim of %s's %s before handing it back: %w", id, effect, err)
		}
		return nak(delay)
	}
	return held
}

func (c *CIIntake) forgetPending(seq uint64) {
	c.heldMu.Lock()
	defer c.heldMu.Unlock()
	delete(c.pending, seq)
}

func (c *CIIntake) dropPending() {
	c.heldMu.Lock()
	defer c.heldMu.Unlock()
	clear(c.pending)
}

func (c *CIIntake) isHeld(seq uint64) bool {
	c.heldMu.Lock()
	defer c.heldMu.Unlock()
	return c.held[seq]
}

func (c *CIIntake) heldCount() int {
	c.heldMu.Lock()
	defer c.heldMu.Unlock()
	return len(c.held)
}

func (c *CIIntake) consumerInfo(ctx context.Context) (bus.CIConsumerState, error) {
	bounded, cancel := context.WithTimeout(ctx, intakeHoldRenew)
	defer cancel()
	return c.nats.CIConsumerInfoOn(bounded, c.stream, c.durable)
}
