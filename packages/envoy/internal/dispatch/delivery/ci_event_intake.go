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

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/cievents"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

// Dispatch's CI intake is the one writer of its CI record. It reads the notification stream
// through its own durable in batches of up to ciFetchMax messages. Each batch is committed before
// its messages are acknowledged. One process holds the intake lease at a time.
// The holder replays the parked messages of the kinds this build handles at
// each bind and after each fetch that brought a message (cievents.Replayer), and checks the stream
// for gaps at each bind and after each fetch, one that brings no message too; no timer runs either.

// ciIntakeConnectionName is the name of the CI intake's own NATS connection.
const ciIntakeConnectionName = "dispatch-ci-intake"

// ciIntakeDurable is Dispatch's durable on the notification stream.
const ciIntakeDurable = bus.DispatchCIDurable

// ReserveCIIntakeLeases reserves the two connections of the lease pool the CI intake can be inside
// at the same moment: its hold's statements on its own goroutine (duty.TryHold, Release) and the
// hold's renewal goroutine. It takes no consumer lease: it never deletes or updates the durable.
// The server reserves them whether or not NATS is configured, as it reserves every caller.
func ReserveCIIntakeLeases(callers *store.LeaseCallers) (DurableLeases, error) {
	return callers.ForAll(intakeHoldName(ciIntakeDurable), intakeHoldName(ciIntakeDurable)+" renewal")
}

// StartCIIntake runs the CI intake until ctx ends, on a NATS client of its own that connect opens
// under ciIntakeConnectionName, applying by the build's registry (cievents.Default) and counting on
// registry, and recording the merge window's view of each window head a batch changed by window
// (CIWindow.RecordHead). Its stop, called once ctx has ended, waits for the intake to wait for its
// held work (up to its stop budget) and release its hold, and closes its client.
func StartCIIntake(ctx context.Context, connect func(name string) (*bus.Client, error), pool *store.Pool, leases DurableLeases, registry *metrics.Registry, window CIWindow) (stop func(), err error) {
	client, err := connect(ciIntakeConnectionName)
	if err != nil {
		return nil, fmt.Errorf("connect the CI intake: %w", err)
	}
	intake := newCIIntake(newCIIntakeTuning(), client, pool, leases, cievents.Default(), registry)
	intake.window = window
	var running sync.WaitGroup
	running.Go(func() { intake.Run(ctx) })
	return sync.OnceFunc(func() {
		running.Wait()
		client.Close()
	}), nil
}

// CIIntake is one process's CI-lane intake.
type CIIntake struct {
	tuning   *ciIntakeTuning
	nats     *bus.Client
	pool     *store.Pool
	leases   DurableLeases
	registry *cievents.Registry
	replayer *cievents.Replayer
	metrics  *ciIntakeMetrics
	holder   uuid.UUID
	durable  string
	// window is the merge window's settings the intake records the window's view of a head by
	// after each committed batch (recordWindow), none until StartCIIntake sets them; windowFailures
	// counts the heads it could not record.
	window         CIWindow
	windowFailures *metrics.Counter

	// epoch is the stream's epoch as the last bind or watch read it, which each fetched message is
	// stored with.
	epoch atomic.Int64
	// gone is set by a watch that finds the durable absent, which ends the delivery until the next
	// bind finds it again.
	gone atomic.Bool
	// replaying is set at each bind and by a due check after a fetch, while parked rows remain.
	replaying bool
	// backoff is the wait after the last batch handed back whole, 0 after a batch that committed.
	backoff time.Duration
	// working counts the held work the intake started and that has not returned (awaitHeldWork).
	working sync.WaitGroup
	// open tracks messages not yet settled so a watch can tell whether the intake is quiet.
	open ciOpenMessages

	heldMu sync.Mutex
	// held are the stream sequences of the messages a handler holds; pending the work of the holds
	// the batch in flight registered, which starts only once the batch commits.
	held    map[uint64]bool
	pending map[uint64][]func(cievents.HeldMessage)
}

func newCIIntake(tuning *ciIntakeTuning, client *bus.Client, pool *store.Pool, leases DurableLeases, registry *cievents.Registry, met *metrics.Registry) *CIIntake {
	if met == nil {
		met = metrics.New()
	}
	intake := &CIIntake{
		tuning: tuning, nats: client, pool: pool, leases: leases, registry: registry, holder: uuid.New(),
		durable: ciIntakeDurable, held: map[uint64]bool{}, pending: map[uint64][]func(cievents.HeldMessage){},
	}
	intake.replayer = cievents.NewReplayer(registry, intake.publishReplay)
	intake.metrics = registerCIIntakeMetrics(met, intake.heldCount, intake.replayer.Attempts)
	intake.windowFailures = met.NewCounter("envoy_dispatch_ci_intake_window_failures_total",
		"Heads whose merge window view the CI intake could not record after a committed batch; the window's reconcile reads each again")
	return intake
}

// Run binds the durable and delivers from it while this process holds its hold, until ctx ends: it
// tries every bindEvery, waiting for a durable the hub does not hold yet, and stands by while
// another process holds the hold. Once ctx ends it waits, up to the stop's budget, for the held
// work it started, under the hold, before it releases it (awaitHeldWork).
func (c *CIIntake) Run(ctx context.Context) {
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
		// Whoever holds the durable next works the messages this process left open, and reports
		// the lag: this process's gauges read 0 once it stops delivering.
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

// ciHeldWorkOutlived is the WARN of a stop whose held work still runs at its budget.
const ciHeldWorkOutlived = "dispatch ci intake: held work still runs at the stop's budget; the stop goes on without it"

// awaitHeldWork waits for every held work the intake started to return, up to the stop's budget
// (stopBudget), so the work a stop finds running finishes before the process closes the pool it
// writes through; work that outlives the budget is left to run, and said at WARN.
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

// bind waits until the durable is on the hub and this process holds its hold, then makes the bind's
// watch, its projection versions and its replay's start, and answers the hold; nil once ctx ends.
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

// tryBind is one try of bind.
func (c *CIIntake) tryBind(ctx context.Context) *duty.Hold {
	// Take the hold before creating the durable so only its holder chooses the start.
	bounded, cancel := context.WithTimeout(ctx, intakeHoldRenew)
	defer cancel()
	hold, err := duty.TryHold(bounded, c.leases, intakeHoldName(c.durable), c.holder, duty.HoldOptions{
		TTL: intakeHoldTTL, Renew: intakeHoldRenew, Margin: intakeHoldMargin, Logger: c.tuning.log, Clock: clock.Real(),
	})
	if err != nil || hold == nil {
		if err != nil && ctx.Err() == nil {
			c.tuning.log.Error("dispatch ci intake: take the hold", "error", err)
		}
		return nil
	}
	c.tuning.log.Info("dispatch ci intake: took the hold", "durable", c.durable)
	if err := c.ensureCIDurable(ctx); err != nil {
		c.tuning.log.Error("dispatch ci intake: bind the durable", "durable", c.durable, "error", err)
		c.releaseNow(hold)
		return nil
	}
	// The holder before has stopped applying, and a build before this one writes the record with no
	// mark of its own: once the durable is bound, and before this process applies a message, mark
	// every issue with an open head, so the settler reads those heads again. A bind that fails
	// before here marks nothing, so a retry every bindEvery through a NATS outage writes no mark.
	marking, cancelMark := context.WithTimeout(ctx, takeOverCallTimeout)
	err = cievents.MarkOpenHeadsOwed(marking, c.pool)
	cancelMark()
	if err != nil {
		c.tuning.log.Error("dispatch ci intake: mark the open heads owed", "error", err)
		c.releaseNow(hold)
		return nil
	}
	c.gone.Store(false)
	if err := c.watch(ctx); err != nil {
		c.tuning.log.Error("dispatch ci intake: the bind's watch", "error", err)
		c.releaseNow(hold)
		return nil
	}
	if err := cievents.Rederive(ctx, c.pool, c.registry); err != nil {
		c.tuning.log.Error("dispatch ci intake: rederive the projections", "error", err)
		c.releaseNow(hold)
		return nil
	}
	if _, err := c.replayer.Due(ctx, c.pool, c.tuning.now()); err != nil {
		c.tuning.log.Error("dispatch ci intake: read whether a parked row is due", "error", err)
	}
	c.replaying = true
	c.metrics.bound.Set(1)
	return hold
}

// A missing consumer resumes at the fetched position, or starts with new messages on first bind.
func (c *CIIntake) ensureCIDurable(ctx context.Context) error {
	state, err := c.consumerInfo(ctx)
	if err != nil {
		return err
	}
	want := bus.DispatchCIDurableConfig()
	if state.Exists {
		return c.bindCIDurableConfig(ctx, state, want)
	}
	stream, err := c.nats.NotificationStreamInfo(ctx)
	if err != nil {
		return err
	}
	position, err := readCIPosition(ctx, c.pool, c.durable, false)
	if err != nil {
		return err
	}
	if position.stored && position.epoch == stream.Epoch && stream.LastSeq >= position.fetchedSeq {
		want.DeliverPolicy = nats.DeliverByStartSequencePolicy
		want.OptStartSeq = max(position.fetchedSeq+1, stream.FirstSeq)
	}
	if hook := c.tuning.beforeCreate.Load(); hook != nil {
		if err := (*hook)(); err != nil {
			return err
		}
	}
	if err := c.nats.CreateCIDurable(ctx, want); err != nil {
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

func (c *CIIntake) bindCIDurableConfig(ctx context.Context, state bus.CIConsumerState, want nats.ConsumerConfig) error {
	got := state.Config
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
		// Only extend the filters. Recreating the durable could leave a delivered raw copy behind.
		got.FilterSubject, got.FilterSubjects = "", want.FilterSubjects
		info, err := c.nats.JS().UpdateConsumer(bus.Stream, &got, nats.Context(ctx))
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

// releaseNow releases hold within intakeHoldRenew.
func (c *CIIntake) releaseNow(hold *duty.Hold) {
	c.clearHolderGauges()
	ctx, cancel := context.WithTimeout(context.Background(), intakeHoldRenew)
	defer cancel()
	_ = hold.Release(ctx)
}

// clearHolderGauges sets the gauges only the hold's holder reads to 0, so a process that no longer
// holds the hold reports no lag: the alerts take the largest value across Dispatch's processes.
func (c *CIIntake) clearHolderGauges() {
	c.metrics.lag.Set(0)
	c.metrics.oldestPending.Set(0)
	c.metrics.bound.Set(0)
}

// deliver fetches, applies and acknowledges batches, with one parked batch after each fetch while
// parked rows remain, until ctx ends, the hold is lost, or a check finds the durable gone. Each
// fetch, whether it brought a message or waited out fetchWait with none, is the event the gap and
// lag check and the parked rows' due check run on: no timer runs them, and an idle intake checks
// once a fetch wait.
//
// A fetch that failed, or a batch whose delivery sequence on the durable went back (the durable
// was created again), first sends the intake to the check, which reads the durable and the stream,
// and so the epoch, before anything is applied or fetched again: a durable gone ends the delivery
// and the next bind creates it again at its position (ensureCIDurable); the messages a failed
// fetch brought from a stream since created again are handed back, since the new stream holds
// none of them. Messages a failed fetch brought from the stream that is still there are applied
// as any batch is.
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
		messages, err := c.nats.FetchCI(delivering, c.durable, ciFetchMax, c.tuning.fetchWait)
		if delivering.Err() != nil {
			handBack(messages)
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
		// The existing watch must observe the locked checkpoint before this
		// fetch can commit past the broker's first retained sequence.
		checked := stale || len(messages) > 0
		if checked {
			epoch := c.epoch.Load()
			if err := c.watch(delivering); err != nil {
				if delivering.Err() == nil {
					c.tuning.log.Error("dispatch ci intake: check the durable and the stream", "error", err)
				}
				handBack(messages)
				c.pause(delivering)
				return
			}
			stale = false
			if c.epoch.Load() != epoch {
				handBack(messages)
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
				if err := c.watch(delivering); err != nil && delivering.Err() == nil {
					c.tuning.log.Error("dispatch ci intake: watch the stream", "error", err)
				}
			}
			c.checkParked(delivering, len(messages) > 0)
		}
		if c.replaying && delivering.Err() == nil {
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

// handBack hands messages back for the durable to deliver again at once, where it still holds them.
func handBack(messages []bus.CIMessage) {
	for _, msg := range messages {
		_ = msg.Nak()
	}
}

// pause waits the current backoff after a failure, doubling it for the next.
func (c *CIIntake) pause(ctx context.Context) {
	c.backoff = min(max(c.backoff*2, c.tuning.failureBackoff), ciFailureBackoffCap)
	select {
	case <-ctx.Done():
	case <-time.After(c.backoff):
	}
}

// checkParked asks whether a parked row of a handled kind is due (one index-only query), which sets
// the retry gauge; where starts, as after a fetch that brought a message, a due row starts a replay
// that runs one batch after each fetch until none remains. A fetch that brought none starts no
// replay, so no idle fetch replays on a timer's beat.
func (c *CIIntake) checkParked(ctx context.Context, starts bool) {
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

// replayBatch replays one parked batch and keeps the replay going while rows remain due.
func (c *CIIntake) replayBatch(ctx context.Context) {
	outcome, err := c.replayer.Batch(ctx, c.pool, c.tuning.now())
	if err != nil {
		if ctx.Err() == nil {
			c.tuning.log.Error("dispatch ci intake: replay parked rows", "error", err)
		}
		return
	}
	if outcome.Rows < cievents.ReplayBatchSize {
		c.replaying = false
		c.checkParked(ctx, true)
	}
}

// publishReplay publishes a replay message on the CI lane and returns once the stream acknowledged
// it (cievents.Replayer's publish): a duplicate is one the stream holds already.
func (c *CIIntake) publishReplay(ctx context.Context, item contracts.Envelope) error {
	if hook := c.tuning.beforePublish.Load(); hook != nil {
		if err := (*hook)(); err != nil {
			return err
		}
	}
	_, err := c.nats.PublishStoredAck(ctx, item.Topic, item, item.SourceEventID)
	return err
}

// handle applies one fetch's messages: a copy of a message a handler holds is skipped (no handler,
// no acknowledgement); a message delivered ciRepeatedDeliveries times is applied alone after the
// batch (cievents.ApplyAlone); the rest in one transaction. Each message is acknowledged after its
// commit, except a held one, and one handed back later.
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
	if err := recordCIFetch(ctx, c.pool, c.durable, epoch, newestSeq, newest, oldest); err != nil {
		c.tuning.log.Error("dispatch ci intake: record the fetch", "error", err)
		for _, msg := range batch {
			_ = msg.Nak()
			c.open.settled(msg.StreamSeq, settledHandedBack)
		}
		for _, msg := range alone {
			_ = msg.Nak()
			c.open.settled(msg.StreamSeq, settledHandedBack)
		}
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

// apply applies messages in one transaction, alone where it applies one message delivered
// ciRepeatedDeliveries times, then acts on each message's outcome after the commit; a batch that
// fails is handed back whole.
func (c *CIIntake) apply(ctx context.Context, epoch int64, messages []bus.CIMessage, alone bool) {
	began := time.Now()
	raws := make([]cievents.Raw, len(messages))
	var newestSeq uint64
	var newest time.Time
	for i, msg := range messages {
		seq := msg.StreamSeq
		raws[i] = cievents.Raw{
			Subject: msg.Subject, Data: msg.Data, StreamEpoch: epoch, StreamSeq: seq, PublishedAt: msg.Published,
			CanHold: c.canHold,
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
		for _, msg := range messages {
			_ = msg.Nak()
			c.open.settled(msg.StreamSeq, settledHandedBack)
		}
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

// commit applies raws in one transaction, marks owed the check states of the issues at each head the
// batch changed (cievents.MarkOwed, check_states_owe_commit), writes the position by greatest, and
// commits: the marks commit with the change they mark, and a batch rolled back marks nothing.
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
	if hook := c.tuning.beforeCommit.Load(); hook != nil {
		if err := (*hook)(); err != nil {
			return nil, err
		}
	}
	if err := cievents.RecordApplied(ctx, tx, c.durable, epoch, newestSeq, newest); err != nil {
		return nil, err
	}
	return results, tx.Commit(ctx)
}

// ciRefused is the ERROR line of a message refused for its subject.
const ciRefused = "dispatch ci intake: refused a message outside the CI subjects"

// ciDuplicate is the WARN line of a message the intake refused because its dedupe key is applied.
const ciDuplicate = "dispatch ci intake: refused a copy of a message already applied"

// settle acts on one committed message's outcome: an acknowledgement, a hold's start, or a hand-back
// with the RetryLater delay; and counts it. A refused message is acknowledged, counted and logged
// with its stream epoch and sequence: at ERROR, but a duplicate at WARN, since a GitHub redelivery
// past the stream's duplicate window and a lost acknowledgement also leave one (D6).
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
	// A replay message counts once a handler applied it: a copy whose claims were all taken before
	// applied nothing.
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
		_ = msg.NakWithDelay(c.tuning.retryLaterDelay)
		c.open.settled(msg.StreamSeq, settledHandedBack)
	default:
		c.forgetPending(msg.StreamSeq)
		_ = msg.Ack()
		c.open.settled(msg.StreamSeq, settledAcknowledged)
	}
}

// canHold is a live message's CanHold: fewer than maxHeld messages held, counting the holds granted
// in the batch in flight (pending), so one batch never takes the held set past MaxHeld.
func (c *CIIntake) canHold() bool {
	c.heldMu.Lock()
	defer c.heldMu.Unlock()
	return len(c.held)+len(c.pending) < c.tuning.maxHeld
}

// registerHold keeps work for the message at seq, to start once its batch commits.
func (c *CIIntake) registerHold(seq uint64, work func(cievents.HeldMessage)) {
	c.heldMu.Lock()
	defer c.heldMu.Unlock()
	c.pending[seq] = append(c.pending[seq], work)
}

// startHold moves msg's registered work to the held set and starts it with the message's handle;
// its Ack or NakWithDelay ends the hold.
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
			err := msg.Ack()
			if err == nil {
				counted.Do(func() { c.metrics.applied.Inc([2]string{"kind", kind}) })
			}
			return err
		},
		NakWithDelay: func(delay time.Duration) error {
			defer end()
			c.open.released(msg.StreamSeq, true)
			return msg.NakWithDelay(delay)
		},
		InProgress: msg.InProgress,
		StreamSeq:  msg.StreamSeq,
		StreamTime: msg.Published,
	}
	for _, work := range works {
		c.working.Go(func() { work(handle) })
	}
}

// claimSettled is held's handle for the work of the handler whose effect claimed the message id and
// holds it. Its Ack first clears the claim's pending row (ci_event_held), so a copy delivered later
// is the duplicate it now is. Its NakWithDelay first deletes the claim and its pending row in one
// statement, so the copy the server delivers again is worked again, not found claimed and
// acknowledged unread. A write that fails settles nothing and answers its error: the work still
// holds the message and may settle it again.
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

// forgetPending drops the work a message's handlers registered, for a message that is not held.
func (c *CIIntake) forgetPending(seq uint64) {
	c.heldMu.Lock()
	defer c.heldMu.Unlock()
	delete(c.pending, seq)
}

// dropPending drops the work of every hold of a batch that did not commit: it never starts.
func (c *CIIntake) dropPending() {
	c.heldMu.Lock()
	defer c.heldMu.Unlock()
	clear(c.pending)
}

// isHeld reports whether a handler holds the message at seq.
func (c *CIIntake) isHeld(seq uint64) bool {
	c.heldMu.Lock()
	defer c.heldMu.Unlock()
	return c.held[seq]
}

// heldCount is how many messages are held, the held gauge.
func (c *CIIntake) heldCount() int {
	c.heldMu.Lock()
	defer c.heldMu.Unlock()
	return len(c.held)
}

// consumerInfo reads the durable within intakeHoldRenew.
func (c *CIIntake) consumerInfo(ctx context.Context) (bus.CIConsumerState, error) {
	bounded, cancel := context.WithTimeout(ctx, intakeHoldRenew)
	defer cancel()
	return c.nats.CIConsumerInfo(bounded, c.durable)
}

// ciStreamReads are the hub reads a watch makes: *bus.Client's.
type ciStreamReads interface {
	NotificationStreamInfo(ctx context.Context) (bus.NotificationStreamState, error)
	CIConsumerInfo(ctx context.Context, durable string) (bus.CIConsumerState, error)
	FirstStoredAfter(ctx context.Context, seq uint64, filters []string) (time.Time, bool, error)
}

// readCIStream reads the stream, durable's state and, unless nothing is pending or unsettled
// (quiet reports the intake's own messages settled), the publish time of the oldest message above
// the durable's acknowledgement floor; then the stream's clock again (ruleNow), which the time rule
// measures the stored oldest message by. A message that expires after the first read and before
// the oldest read is gone from both reads, so only a clock read after them shows it MaxAge old.
// Everything else takes the first clock read (now): a quiet check's stamp must not pass a copy
// published after the durable read.
func readCIStream(ctx context.Context, hub ciStreamReads, durable string, quiet func() bool) (ciStreamReading, bus.CIConsumerState, error) {
	stream, err := hub.NotificationStreamInfo(ctx)
	if err != nil {
		return ciStreamReading{}, bus.CIConsumerState{}, fmt.Errorf("read the stream: %w", err)
	}
	consumer, err := hub.CIConsumerInfo(ctx, durable)
	if err != nil {
		return ciStreamReading{}, consumer, fmt.Errorf("read the durable: %w", err)
	}
	if !consumer.Exists {
		return ciStreamReading{}, consumer, errCIDurableGone
	}
	isQuiet := consumer.NumPending == 0 && consumer.NumAckPending == 0 && quiet()
	var oldest time.Time
	var found bool
	if !isQuiet {
		oldest, found, err = hub.FirstStoredAfter(ctx, consumer.AckFloorStreamSeq, contracts.DispatchCIFilterSubjects())
		if err != nil {
			return ciStreamReading{}, consumer, fmt.Errorf("read oldest pending message: %w", err)
		}
	}
	after, err := hub.NotificationStreamInfo(ctx)
	if err != nil {
		return ciStreamReading{}, consumer, fmt.Errorf("read the stream's clock: %w", err)
	}
	if after.Epoch != 0 && after.Epoch != stream.Epoch {
		return ciStreamReading{}, consumer, fmt.Errorf("the notification stream changed during its position watch")
	}
	return ciStreamReading{
		firstSeq: stream.FirstSeq, lastSeq: stream.LastSeq, firstTime: stream.FirstTime, lastTime: stream.LastTime,
		epoch: stream.Epoch, delivered: consumer.DeliveredStreamSeq, consumerCreated: consumer.Created,
		now: stream.Now, ruleNow: after.Now, maxAge: stream.MaxAge, quiet: isQuiet, oldest: oldest, oldestFound: found,
	}, consumer, nil
}

// watch reads the stream and durable with the stored position locked and records gaps before
// advancing the oldest-uncommitted time.
func (c *CIIntake) watch(ctx context.Context) error {
	defer func() {
		if hook := c.tuning.watched.Load(); hook != nil {
			(*hook)()
		}
	}()
	var consumer bus.CIConsumerState
	var checked ciStreamReading
	read := func(ctx context.Context) (ciStreamReading, error) {
		bounded, cancel := context.WithTimeout(ctx, intakeHoldRenew)
		defer cancel()
		var err error
		checked, consumer, err = readCIStream(bounded, c.nats, c.durable, c.open.quiet)
		return checked, err
	}
	finding, recorded, err := watchCIPosition(ctx, c.pool, c.durable, read, time.Now())
	if errors.Is(err, errCIDurableGone) {
		c.gone.Store(true)
		return err
	}
	if err != nil {
		return fmt.Errorf("watch the position: %w", err)
	}
	c.epoch.Store(finding.position.epoch)
	if finding.recreated {
		// The messages left open belong to the stream that is gone.
		c.open.clear()
	}
	if finding.recoveryUnknown == cievents.CIReceiptWindowIncomplete {
		cievents.LogCIReceiptWindowIncomplete(c.tuning.log, checked.epoch, finding.recoveryFirstSeq, checked.firstSeq-1)
	} else if finding.recoveryUnknown != "" {
		c.tuning.log.Warn("dispatch ci loss recovery: unknown", "reason", finding.recoveryUnknown,
			"durable", c.durable, "stream_epoch", checked.epoch, "first_retained_seq", checked.firstSeq)
	}
	if !finding.coverageUnknownSince.IsZero() {
		c.tuning.log.Error(ciGapsLost, "durable", c.durable, "reason", cievents.CIReceiptWindowIncomplete,
			"stream_epoch", checked.epoch, "coverage_unknown_since", finding.coverageUnknownSince,
			"receipt_cutoff", checked.ruleNow.Add(-contracts.GitHubCIReceiptTTL))
	}
	if len(finding.gaps) > 0 && consumer.NumPending == 0 && consumer.NumAckPending == 0 {
		c.open.forgetLostHandbacks()
	}
	for _, gap := range recorded {
		c.metrics.gapMessages.Add(int64(gap.count))
		c.tuning.log.Error(ciGapsLost, "durable", c.durable, "stream_epoch", gap.epoch, "reason", gap.reason,
			"first_seq", gap.firstSeq, "last_seq", gap.lastSeq, "messages", gap.count,
			"gap_from", gap.from, "gap_to", gap.to)
		if c.durable == bus.DispatchCIDurable && gap.epoch == checked.epoch && gap.lastSeq >= checked.firstSeq {
			c.tuning.log.Warn("dispatch ci loss recovery: unknown", "reason", "interior_gap_unproved",
				"stream_epoch", checked.epoch, "first_seq", gap.firstSeq, "last_seq", gap.lastSeq)
		}
	}
	c.metrics.lag.Set(int64(consumer.NumPending))
	oldest := int64(0)
	if !checked.quiet && !finding.position.behindSince.IsZero() {
		oldest = max(0, int64(checked.now.Sub(finding.position.behindSince)/time.Second))
	}
	c.metrics.oldestPending.Set(oldest)
	return nil
}
