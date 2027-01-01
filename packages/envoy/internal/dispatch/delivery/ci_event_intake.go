package delivery

import (
	"context"
	"errors"
	"fmt"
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
	return startDedicatedCIIntake(ctx, func(stream string) *ciIntakeTuning {
		tuning := newCIIntakeTuning()
		if stream == cievidence.ReceiptsStream {
			tuning.fetchWait = cievents.ReceiptFetchWait
		}
		return tuning
	}, connect, pool, leases, met, window)
}

func startDedicatedCIIntake(ctx context.Context, tuning func(stream string) *ciIntakeTuning, connect func(name string) (*bus.Client, error), pool *store.Pool, leases DurableLeases, met *metrics.Registry, window CIWindow) (stop func(), err error) {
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
		intake := newCILane(tuning(lane.stream), client, pool, leases, registry, lane.stream, lane.durable, lane.positionKey)
		if lane.stream != cievidence.ReceiptsStream {
			intake.window = window
		}
		intakes = append(intakes, intake)
	}
	copies := intakes[0]
	meters := registerCIIntakeMetrics(met, copies.replayer.Attempts)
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
	open        ciOpenMessages
	openHeads   openHeadMarks
	oldEnd      oldEnd
}

func newCILane(tuning *ciIntakeTuning, client *bus.Client, pool *store.Pool, leases DurableLeases, registry *cievents.Registry, stream, durable, positionKey string) *CIIntake {
	intake := &CIIntake{
		tuning: tuning, nats: client, pool: pool, leases: leases, registry: registry, holder: uuid.New(),
		stream: stream, durable: durable, positionKey: positionKey,
		openHeads: openHeadMarks{pool: pool, log: tuning.log.With("durable", durable), intake: "dispatch ci intake"},
	}
	if durable == bus.DispatchCIDurable {
		intake.replayer = cievents.NewReplayer(registry)
	}
	return intake
}

func ciIntakeWindowFailures(met *metrics.Registry) *metrics.Counter {
	return met.NewCounter("envoy_dispatch_ci_intake_window_failures_total",
		"Heads whose merge window view the CI intake could not record after a committed batch; the window's reconcile reads each again")
}

// Run binds the durable and delivers from it while this process holds its hold, until ctx ends: it
// tries every bindEvery, waiting for a durable the hub does not hold yet, and stands by while
// another process holds the hold. It returns once the marking its bind started has ended
// (openHeadMarks), so no marking outlives the caller's pool.
func (c *CIIntake) Run(ctx context.Context) {
	defer c.openHeads.running.Wait()
	for {
		hold := c.bind(ctx)
		if hold == nil {
			return
		}
		c.deliver(ctx, hold)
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
	if _, err := c.watch(ctx); err != nil {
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
		if !errors.Is(err, bus.ErrOldStreamEnd) {
			c.tuning.log.Error("dispatch ci intake: bind the durable", "durable", c.durable, "error", err)
		}
		if !c.oldEnd.Unsettled() {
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
		_, err = c.dedicatedStreamInfo(bounded)
		cancel()
		if err != nil {
			return err
		}
		if !state.Exists {
			return errCIDurableGone
		}
		if c.stream == cievidence.ReceiptsStream {
			if !state.IsReceiptConsumer() {
				return errCIReceiptConsumer
			}
			return nil
		}
		return requireCIFilter(state.Config, cievidence.CopiesSubjects)
	}
	want := bus.DispatchCIDurableConfig()
	want.Durable = c.durable
	want.FilterSubjects = nil
	want.DeliverPolicy = nats.DeliverAllPolicy
	want.FilterSubject = contracts.GithubCIRepairFilter()
	if state.Exists {
		return c.bindCIDurableConfig(state, want)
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
	if err := c.tuning.runBeforeCreate(); err != nil {
		return err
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
		return c.bindCIDurableConfig(state, want)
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

func (c *CIIntake) bindCIDurableConfig(state bus.CIConsumerState, want nats.ConsumerConfig) error {
	if err := requireCIFilter(state.Config, want.FilterSubject); err != nil {
		return err
	}
	if differences := bus.CIDurableDifferences(state.Config, want); len(differences) != 0 {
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
	c.metrics.lag.set(bus.CIConsumerState{})
	c.metrics.oldestPending.Set(0)
	c.metrics.bound.Set(0)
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
	for delivering.Err() == nil && !c.gone.Load() {
		var sentAt time.Time
		if c.stream == cievidence.ReceiptsStream {
			if err := c.pool.QueryRow(delivering, `select clock_timestamp()`).Scan(&sentAt); err != nil && delivering.Err() == nil {
				c.tuning.log.Error("dispatch ci intake: read the receipt fetch's start time", "error", err)
			}
		}
		messages, empty, err := c.nats.FetchCIWithEmptyReply(delivering, c.stream, c.durable, ciFetchMax, c.tuning.fetchWait)
		c.tuning.runAfterFetch(delivering, len(messages), err)
		if delivering.Err() != nil {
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
		var observed ciStreamReading
		if checked {
			epoch := c.epoch.Load()
			var watchErr error
			observed, watchErr = c.watch(delivering, messages...)
			if watchErr != nil {
				if delivering.Err() == nil {
					c.tuning.log.Error("dispatch ci intake: check the durable and the stream", "error", watchErr)
				}
				c.handBack(messages)
				c.pause(delivering)
				return
			}
			stale = false
			if c.epoch.Load() != epoch {
				c.handBack(messages)
				messages = nil
				lastConsumerSeq = 0
			}
		}
		applied := true
		if len(messages) > 0 {
			applied = c.handle(delivering, messages)
			lastConsumerSeq = messages[len(messages)-1].ConsumerSeq
		}
		if failed {
			c.pause(delivering)
		}
		if delivering.Err() == nil {
			if !checked {
				var watchErr error
				observed, watchErr = c.watch(delivering)
				if watchErr != nil && delivering.Err() == nil {
					c.tuning.log.Error("dispatch ci intake: watch the stream", "error", watchErr)
				}
			}
			if !sentAt.IsZero() {
				c.recordReceiptFetch(delivering, observed, sentAt, empty, applied && !failed, messages)
			}
			c.checkParked(delivering, len(messages) > 0)
		}
		if c.replaying && delivering.Err() == nil && !c.tuning.now().Before(c.replayAfter) {
			c.replayBatch(delivering)
		}
		c.tuning.runAfterBatch(len(messages))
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

func (c *CIIntake) handle(ctx context.Context, messages []bus.CIMessage) bool {
	epoch := c.epoch.Load()
	var batch, alone []bus.CIMessage
	newest, oldest := time.Time{}, time.Time{}
	var newestSeq uint64
	for _, msg := range messages {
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
		return false
	}
	applied := true
	if len(batch) > 0 {
		applied = c.apply(ctx, epoch, batch, false) && applied
	}
	for _, msg := range alone {
		applied = c.apply(ctx, epoch, []bus.CIMessage{msg}, true) && applied
	}
	return applied
}

func (c *CIIntake) recordFetch(ctx context.Context, epoch int64, newestSeq uint64, newest, oldest time.Time) error {
	if err := c.tuning.runBeforeFetchRecord(); err != nil {
		return err
	}
	return recordCIFetch(ctx, c.pool, c.positionKey, epoch, newestSeq, newest, oldest)
}

func (c *CIIntake) apply(ctx context.Context, epoch int64, messages []bus.CIMessage, alone bool) bool {
	began := time.Now()
	raws := make([]cievents.Raw, len(messages))
	var newestSeq uint64
	var newest time.Time
	now := c.tuning.now()
	for i, msg := range messages {
		raws[i] = cievents.Raw{
			Stream: c.stream, Subject: msg.Subject, Data: msg.Data, StreamEpoch: epoch, StreamSeq: msg.StreamSeq, PublishedAt: msg.Published,
			ParkLockConflict: alone && now.Sub(msg.Published) >= ciConflictParkAge,
		}
		newestSeq = max(newestSeq, msg.StreamSeq)
		if msg.Published.After(newest) {
			newest = msg.Published
		}
	}
	results, err := c.commit(ctx, epoch, raws, alone, newestSeq, newest)
	if err != nil {
		if ctx.Err() == nil {
			c.tuning.log.Error("dispatch ci intake: a batch failed; it is handed back", "messages", len(messages), "error", err)
		}
		c.handBackOpen(messages)
		c.pause(ctx)
		return false
	}
	c.backoff = 0
	c.metrics.applySeconds.Observe(time.Since(began).Seconds(), [2]string{"size", ciBatchSize(len(messages))})
	applied := true
	for i, result := range results {
		c.settle(messages[i], result, epoch)
		applied = applied && result.Outcome == cievents.Acknowledge
	}
	c.recordWindow(ctx, results)
	return applied
}

func (c *CIIntake) commit(ctx context.Context, epoch int64, raws []cievents.Raw, alone bool, newestSeq uint64, newest time.Time) ([]cievents.Result, error) {
	tx, err := c.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()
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
	if err := cievents.MarkOwed(ctx, tx, applied); err != nil {
		return nil, err
	}
	if err := c.tuning.runBeforeCommit(); err != nil {
		return nil, err
	}
	// Receipt readiness and the backfill's repair barrier need contiguous positions.
	// Their watchers record the broker's ACK floor after committed messages are acknowledged.
	if c.replayer != nil {
		acknowledged, open := c.open.afterBatch(raws, results)
		if err := cievents.RecordApplied(ctx, tx, c.positionKey, epoch, newestSeq, newest, acknowledged, open); err != nil {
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
	case cievents.HandBackLater:
		_ = c.nakWithDelay(msg, c.tuning.retryLaterDelay)
		c.open.settled(msg.StreamSeq, settledHandedBack)
	default:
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

func (c *CIIntake) consumerInfo(ctx context.Context) (bus.CIConsumerState, error) {
	bounded, cancel := context.WithTimeout(ctx, intakeHoldRenew)
	defer cancel()
	return c.nats.CIConsumerInfoOn(bounded, c.stream, c.durable)
}
