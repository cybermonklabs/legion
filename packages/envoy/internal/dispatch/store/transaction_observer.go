package store

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/longtx"
)

const observerPoolSize = 1

const observerBatchInterval = 10 * time.Millisecond

const observerApplicationName = "dispatch-transaction-observer"

const (
	observerStatementTimeout = time.Second
	observerReadTimeout      = 2 * time.Second
)

var observerTimeout = strconv.FormatInt(observerStatementTimeout.Milliseconds(), 10)

func configureObserver(config *pgxpool.Config) {
	config.ConnConfig.RuntimeParams["statement_timeout"] = observerTimeout
	config.ConnConfig.RuntimeParams["lock_timeout"] = observerTimeout
	config.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { return false }
}

const (
	observerLocks       = `select pid, virtualxid from pg_locks where locktype = 'virtualxid' and mode = 'ExclusiveLock' and granted and pid = any($1)`
	observerActivity    = `select statement_timestamp(), pid, backend_start, xact_start, state, state_change, backend_xid is not null from pg_stat_get_activity(null) where pid = any($1)`
	observerLocksBehind = `select statement_timestamp(), l.pid, l.virtualxid from (values (true)) one left join pg_locks l on l.locktype = 'virtualxid' and l.mode = 'ExclusiveLock' and l.granted and l.pid = any($1)`
)

const observerIdentity = `select (extract(epoch from backend_start) * 1000000)::bigint from pg_stat_get_activity(pg_backend_pid())`

var errObserverStopped = errors.New("the transaction observer has stopped")

type transactionObserver struct {
	watch    *transactionWatch
	coverage time.Duration

	mu       sync.Mutex
	queue    []*watchedConn
	pool     *pgxpool.Pool
	started  bool
	stopped  bool
	evidence []*watchedConn
	last     time.Time

	wake chan struct{}
	quit chan struct{}
	done chan struct{}

	observations atomic.Int64
	failures     atomic.Int64

	readBackends func(ctx context.Context, pids []int32) (map[uint32]backendView, error)
}

func newTransactionObserver(watch *transactionWatch, coverage time.Duration) *transactionObserver {
	o := &transactionObserver{watch: watch, coverage: coverage,
		wake: make(chan struct{}, 1), quit: make(chan struct{}), done: make(chan struct{})}
	o.readBackends = o.read
	return o
}

func (o *transactionObserver) start(pool *pgxpool.Pool) {
	o.mu.Lock()
	o.pool, o.started = pool, true
	o.mu.Unlock()
	o.lifecycle(longtx.StartedMessage, slog.Int64(longtx.IntervalKey, o.coverage.Milliseconds()))
	go o.run()
}

func (o *transactionObserver) request(c *watchedConn) bool {
	return o.enqueue(&o.queue, c)
}

func (o *transactionObserver) requestEvidence(c *watchedConn) bool {
	return o.enqueue(&o.evidence, c)
}

func (o *transactionObserver) enqueue(queue *[]*watchedConn, c *watchedConn) bool {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.stopped {
		return false
	}
	*queue = append(*queue, c)
	select {
	case o.wake <- struct{}{}:
	default:
	}
	return true
}

func (o *transactionObserver) run() {
	defer close(o.done)
	started := time.Now()
	warm, cancel := context.WithTimeout(context.Background(), observerReadTimeout)
	_, _ = o.readBackends(warm, []int32{})
	cancel()
	var tick <-chan time.Time
	if o.coverage > 0 {
		ticker := time.NewTicker(o.coverage)
		defer ticker.Stop()
		tick = ticker.C
	}
	timer := time.NewTimer(observerBatchInterval)
	timer.Stop()
	defer timer.Stop()
	var armed <-chan time.Time
	for {
		select {
		case <-o.quit:
			return
		default:
		}
		select {
		case <-o.quit:
			return
		case <-tick:
			o.lifecycle(longtx.CoveredMessage)
			continue
		case <-o.wake:
			if armed != nil {
				continue
			}
			if wait := time.Until(started.Add(observerBatchInterval)); wait > 0 {
				timer.Reset(wait)
				armed = timer.C
				continue
			}
		case <-armed:
			armed = nil
		}
		o.mu.Lock()
		batch, evidence := o.queue, o.evidence
		o.queue, o.evidence = nil, nil
		o.mu.Unlock()
		if len(batch) > 0 || len(evidence) > 0 {
			started = time.Now()
			o.observe(batch, evidence)
		}
	}
}

func (o *transactionObserver) observe(batch, evidence []*watchedConn) {
	pids := make([]int32, 0, len(batch)+len(evidence))
	for _, c := range batch {
		pids = append(pids, int32(c.pid))
	}
	for _, c := range evidence {
		pids = append(pids, int32(c.pid))
	}
	ctx, cancel := context.WithTimeout(context.Background(), observerReadTimeout)
	sent := time.Now()
	views, err := o.readBackends(ctx, pids)
	answered := time.Now()
	cancel()
	o.observations.Add(1)
	for _, c := range batch {
		c.observed(views[c.pid], sent, answered, err)
	}
	for _, c := range evidence {
		c.evidenceObserved(views[c.pid], sent, answered, err)
	}
}

type backendView struct {
	found               bool
	pid                 uint32
	backendStart        time.Time
	xactStart           time.Time
	idleSince           time.Time
	vxid, before, after string
	lower, upper        time.Time
}

func (o *transactionObserver) read(ctx context.Context, pids []int32) (map[uint32]backendView, error) {
	batch := &pgx.Batch{}
	batch.Queue(observerLocks, pids)
	batch.Queue(observerActivity, pids)
	batch.Queue(observerLocksBehind, pids)
	results := o.pool.SendBatch(ctx, batch)
	defer results.Close()
	var pid int32
	var vxid string
	before := map[uint32]string{}
	if err := eachRow(results, []any{&pid, &vxid}, func() { before[uint32(pid)] = vxid }); err != nil {
		return nil, err
	}
	views := map[uint32]backendView{}
	var lower, upper time.Time
	var backendStart, xactStart, stateChange pgtype.Timestamptz
	var state pgtype.Text
	var holdsXid bool
	if err := eachRow(results, []any{&lower, &pid, &backendStart, &xactStart, &state, &stateChange, &holdsXid}, func() {
		view := backendView{found: backendStart.Valid, pid: uint32(pid), backendStart: backendStart.Time}
		switch {
		case xactStart.Valid:
			view.xactStart = xactStart.Time
		case state.String == "idle" && stateChange.Valid && !holdsXid:
			view.idleSince = stateChange.Time
		}
		views[uint32(pid)] = view
	}); err != nil {
		return nil, err
	}
	after := map[uint32]string{}
	var lockPID pgtype.Int4
	var lockVXID pgtype.Text
	if err := eachRow(results, []any{&upper, &lockPID, &lockVXID}, func() {
		if lockPID.Valid {
			after[uint32(lockPID.Int32)] = lockVXID.String
		}
	}); err != nil {
		return nil, err
	}
	if err := results.Close(); err != nil {
		return nil, err
	}
	for pid, view := range views {
		view.lower, view.upper = lower, upper
		view.before, view.after = before[pid], after[pid]
		if view.before != "" && view.before == view.after {
			view.vxid = view.before
		}
		views[pid] = view
	}
	return views, nil
}

func eachRow(results pgx.BatchResults, scans []any, fn func()) error {
	rows, err := results.Query()
	if err != nil {
		return err
	}
	_, err = pgx.ForEachRow(rows, scans, func() error {
		fn()
		return nil
	})
	return err
}

func (o *transactionObserver) lifecycle(message string, attrs ...slog.Attr) {
	if o.coverage <= 0 {
		return
	}
	at := time.Now()
	o.mu.Lock()
	previous := o.last
	o.last = at
	o.mu.Unlock()
	head := []slog.Attr{slog.String(longtx.ProcessKey, o.watch.process)}
	if message != longtx.StartedMessage {
		incomplete, names := o.watch.incomplete.named()
		head = append(head,
			slog.String(longtx.FromKey, stamp(previous.Truncate(time.Millisecond))),
			slog.Int64(longtx.ObservationsKey, o.observations.Swap(0)),
			slog.Int64(longtx.FailuresKey, o.failures.Swap(0)),
			slog.Int64(longtx.IncompleteKey, incomplete))
		if names != "" {
			head = append(head, slog.String(longtx.CandidatesKey, names))
		}
	}
	logger := o.watch.logger()
	ctx := context.Background()
	if !logger.Enabled(ctx, slog.LevelInfo) {
		return
	}
	record := slog.NewRecord(at, slog.LevelInfo, message, 0)
	record.AddAttrs(append(head, attrs...)...)
	_ = logger.Handler().Handle(ctx, record)
}

func (o *transactionObserver) stop() {
	o.mu.Lock()
	if o.stopped {
		o.mu.Unlock()
		return
	}
	o.stopped = true
	queued := o.queue
	o.queue, o.evidence = nil, nil
	started := o.started
	o.mu.Unlock()
	if started {
		close(o.quit)
		<-o.done
	}
	for _, c := range queued {
		c.unobserved()
	}
	attrs := []slog.Attr{slog.Int64(longtx.UnresolvedKey, o.watch.unresolved.Load())}
	if o.watch.spansAfter > 0 {
		open, ids := o.watch.spans.named()
		attrs = append(attrs, slog.Int64(longtx.OpenSpansKey, open), slog.String(longtx.OpenSpanIDsKey, ids))
	}
	o.lifecycle(longtx.StoppedMessage, attrs...)
}

func (c *watchedConn) unobserved() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.queued = false
	if !c.cand.open || c.cand.exempt || c.cand.stopped {
		return
	}
	c.cand.stopped = true
	c.coverage(longtx.ReasonStopped, c.cand.epoch, -1, -1, errObserverStopped)
}
