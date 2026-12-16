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

// observerPoolSize bounds the pool the transaction observer reads Postgres's view of the server's
// backends through (transactionObserver): one connection, since one goroutine makes every read,
// each read asks about every backend in question at once, and reads start at most once each
// observerBatchInterval. A connection that fails is replaced in the same pool, and the replacement
// makes the reads that settle the failed one's open read (watchedConn.retire). It is taken from
// the shared pool's count (sharedPoolSize), so a process opens no more connections than before it,
// and like the health probe's it is the same whatever a test process's budget.
const observerPoolSize = 1

// observerBatchInterval is the least time from the start of one of the observer's reads to the
// start of the next, so its one connection starts at most 100 reads a second whatever the number
// of candidates: requests made meanwhile wait, and go in the next read together.
const observerBatchInterval = 10 * time.Millisecond

// observerApplicationName is how the observer's connection names itself in pg_stat_activity, and
// how the watch tells it apart: the observer never asks to read a backend through that backend's
// own connection.
const observerApplicationName = "dispatch-transaction-observer"

// observerStatementTimeout is the statement_timeout of the observer's connection, which the
// server enforces whatever the client does. Each read is one implicit transaction of three
// statements sent at once with no wait between them, and the timeout bounds each statement alone:
// it is no bound on the read's whole transaction, nor on a backend blocked writing to a stalled
// client. observerReadTimeout is the client's own deadline on one read.
const (
	observerStatementTimeout = time.Second
	observerReadTimeout      = 2 * time.Second
)

// observerTimeout is observerStatementTimeout as the server reads a setting, in milliseconds.
var observerTimeout = strconv.FormatInt(observerStatementTimeout.Milliseconds(), 10)

// configureObserver gives the observer's pool its own bounds: statement_timeout and lock_timeout
// at the server, and no ping before a read, since a read is one round trip and a connection that
// broke fails it as a ping would.
func configureObserver(config *pgxpool.Config) {
	config.ConnConfig.RuntimeParams["statement_timeout"] = observerTimeout
	config.ConnConfig.RuntimeParams["lock_timeout"] = observerTimeout
	config.ShouldPing = func(context.Context, pgxpool.ShouldPingParams) bool { return false }
}

// The three statements of one read, sent as one batch and so one implicit transaction. The
// activity snapshot is taken at the transaction's first read of pg_stat_get_activity, the second
// statement, between the two reads of the virtual transaction ids' own locks: a backend whose id
// is the same in both held that one transaction throughout, so the snapshot's xact_start is that
// transaction's. Each statement's statement_timestamp bounds the snapshot on the database's
// clock: the second's from below, the third's from above, which it answers in a row of its own
// even where it finds no lock. The snapshot's state, state_change and backend_xid tell an idle
// backend apart (backendView.idleSince). pg_stat_get_activity shows a role its own backends' rows
// in full without pg_read_all_stats, and the server's connections all log in as one role.
const (
	observerLocks       = `select pid, virtualxid from pg_locks where locktype = 'virtualxid' and mode = 'ExclusiveLock' and granted and pid = any($1)`
	observerActivity    = `select statement_timestamp(), pid, backend_start, xact_start, state, state_change, backend_xid is not null from pg_stat_get_activity(null) where pid = any($1)`
	observerLocksBehind = `select statement_timestamp(), l.pid, l.virtualxid from (values (true)) one left join pg_locks l on l.locktype = 'virtualxid' and l.mode = 'ExclusiveLock' and l.granted and l.pid = any($1)`
)

// observerIdentity reads the start of the backend it runs on, in microseconds since the Unix
// epoch, as the transaction fixtures and longtx.TxID count it. The observer's own connection reads
// it once as it connects (watchedConn.identify), so a read on a replacement connection can tell
// whether that backend is gone, and so does every connection while the span threshold is set.
const observerIdentity = `select (extract(epoch from backend_start) * 1000000)::bigint from pg_stat_get_activity(pg_backend_pid())`

// errObserverStopped is a read asked for once the observer has stopped.
var errObserverStopped = errors.New("the transaction observer has stopped")

// transactionObserver reads Postgres's view of the backends whose candidates ask (watchedConn),
// on a connection of its own, and writes the serving process's lifecycle records: one when it
// starts, one each coverage while it runs, each naming the moment of the record before it, and
// one when it stops, which counts the candidates still unclassified. Its own reads go through the
// watch like every other statement, bounded by observerStatementTimeout at the server.
type transactionObserver struct {
	watch *transactionWatch
	// coverage is the interval of the lifecycle records; zero writes none.
	coverage time.Duration

	mu      sync.Mutex
	queue   []*watchedConn
	pool    *pgxpool.Pool
	started bool
	stopped bool
	// evidence is each connection whose candidate asks for an evidence look
	// (watchedConn.fireEvidence), read in the same reads as queue.
	evidence []*watchedConn
	// last is the time of the latest lifecycle record.
	last time.Time

	wake chan struct{}
	quit chan struct{}
	done chan struct{}

	// observations counts the reads, and failures the coverage records, since the latest
	// lifecycle record.
	observations atomic.Int64
	failures     atomic.Int64

	// readBackends reads the backends pids name: read, on the pool; a test hands it a reader of
	// its own.
	readBackends func(ctx context.Context, pids []int32) (map[uint32]backendView, error)
}

func newTransactionObserver(watch *transactionWatch, coverage time.Duration) *transactionObserver {
	o := &transactionObserver{watch: watch, coverage: coverage,
		wake: make(chan struct{}, 1), quit: make(chan struct{}), done: make(chan struct{})}
	o.readBackends = o.read
	return o
}

// start runs the observer on pool, its own.
func (o *transactionObserver) start(pool *pgxpool.Pool) {
	o.mu.Lock()
	o.pool, o.started = pool, true
	o.mu.Unlock()
	o.lifecycle(longtx.StartedMessage, slog.Int64(longtx.IntervalKey, o.coverage.Milliseconds()))
	go o.run()
}

// request queues a read of c's backend, and answers false once the observer has stopped. A
// request made before start waits for it.
func (o *transactionObserver) request(c *watchedConn) bool {
	return o.enqueue(&o.queue, c)
}

// requestEvidence queues an evidence look at c's backend as request queues a read, in the same
// reads.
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
	// One read of no backend first, so the connection is dialled and the three statements are
	// prepared before a candidate's first read waits on either. A read that fails here is tried
	// again by the first candidate's.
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
	// A read starts no sooner than observerBatchInterval after the one before it started: a
	// request made sooner arms timer, and every request made until it fires goes in that read. A
	// read that took longer lets the next start at once, and only that one, so no missed interval
	// is made up. With nothing queued no read starts.
	timer := time.NewTimer(observerBatchInterval)
	timer.Stop()
	defer timer.Stop()
	var armed <-chan time.Time
	for {
		// A stop comes before any more work, so it waits at most for the read in progress.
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

// observe reads the backends of batch and of evidence once, and hands each in batch its view and
// each in evidence its evidence look's.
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

// backendView is one backend as a read found it.
type backendView struct {
	found        bool
	pid          uint32
	backendStart time.Time
	// xactStart is zero where no transaction was open.
	xactStart time.Time
	// idleSince is the backend's state_change where the snapshot found it idle, with no
	// transaction and no transaction id: no transaction it ran before the read ended after it.
	// Zero otherwise.
	idleSince time.Time
	// vxid is the open transaction's virtual transaction id, empty where the two looks at its
	// lock differ or found none; before and after are what the first and the second look found,
	// empty for none.
	vxid, before, after string
	// lower and upper bound the snapshot on the database's clock.
	lower, upper time.Time
}

// read reads the backends pids name.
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

// eachRow reads the next result of results row by row into scans, calling fn after each.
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

// lifecycle writes a lifecycle record with message and attrs, when the observer writes them: a
// covered or a stopped record names the moment of the record before it, to the millisecond a text
// log keeps, the reads and coverage records since, and the candidates whose evidence is
// incomplete, each by its name (watchedConn.incompleteName) where there are any.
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

// stop ends the observer once every connection it watches has closed, as Pool.Close calls it:
// each read still queued is a coverage record, each evidence look still queued is dropped with
// no record, and the stop record counts the candidates left unclassified and, while the span
// threshold is set, names each span that wrote its open record and no end record. It closes no
// pool: Pool.Close closes the observer's after it.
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

// unobserved is a read queued for c that the observer stopped before making.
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
