package store

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgproto3"

	"github.com/sjawhar/envoy/internal/dispatch/longtx"
)

// transactionWatch finds the transactions of a server store's connections that may pass
// longtx.After and has the observer (transactionObserver) settle each from Postgres's own view.
//
// It follows each connection's protocol after decryption: BuildFrontend wraps the frontend's
// reader and writer, never the connection, so pgconn keeps its *tls.Conn and SCRAM channel
// binding. A candidate opens when the client writes a message that can start a transaction while
// none is open, and it closes when the server's ReadyForQuery says no transaction is open and no
// Sync or Query is still unanswered. The client's span is never a record: it bounds a
// transaction's length from above (the transaction starts after the client's write and ends
// before the client reads the answer), so a candidate that closes within longtx.After is known
// short and writes nothing. A candidate still open just before After asks the observer, which
// names each transaction by its backend session and virtual transaction id and writes a record
// only where Postgres's view proves one open past After. Evidence that settles neither side writes
// a coverage record (longtx.CoverageMessage).
//
// One state, one reusable timer and a fixed array of program counters belong to each connection,
// in its CustomData, so a short statement allocates nothing: the opening stack is symbolized only
// when a record is written. A call on a context withoutTransactionWatch has marked opens no
// candidate: the migration runner's, and the search index build's call that sends its concurrent
// statements. The shared pool's configuration holds the tracer, so each configuration copied from
// it, the separate pools', the observer's and the process registry's among them, keeps it.
type transactionWatch struct {
	// log is where records go; nil is slog.Default at each write, so a later SetDefault takes
	// effect. A test passes a logger of its own.
	log *slog.Logger
	// frontend is the configuration's own frontend builder, which the watch's wraps.
	frontend pgconn.BuildFrontendFunc
	observer *transactionObserver
	// process is this watch's random id, on every record it writes.
	process string
	// unresolved counts the candidates open and not exempt, which the stop record names.
	unresolved atomic.Int64
	// incomplete counts candidates whose latest observation failed or found a changing transaction.
	incomplete atomic.Int64
}

// newTransactionWatch is a watch writing to log (nil: slog.Default at each write) whose observer
// writes lifecycle records each coverage, none where coverage is zero.
func newTransactionWatch(log *slog.Logger, coverage time.Duration) *transactionWatch {
	var id [8]byte
	_, _ = rand.Read(id[:])
	watch := &transactionWatch{log: log, process: hex.EncodeToString(id[:])}
	watch.observer = newTransactionObserver(watch, coverage)
	return watch
}

// install puts the watch on config's tracer, beside what config already traces.
func (w *transactionWatch) install(config *pgx.ConnConfig) {
	w.frontend = config.BuildFrontend
	if config.Tracer == nil {
		config.Tracer = w
	} else {
		config.Tracer = multitracer.New(config.Tracer, w)
	}
}

type connectingWatchKey struct{}

// TraceConnectStart wraps the frontend of the configuration pgx owns for this connection
// (pgx.connect takes ownership of it before calling here), allocating the connection's state once.
// On the observer's own connection it also chains identify after the configuration's pgconn
// AfterConnect, so the connection reads its backend's start before anything watches it.
func (w *transactionWatch) TraceConnectStart(ctx context.Context, data pgx.TraceConnectStartData) context.Context {
	state := &watchedConn{watch: w, own: data.ConnConfig.RuntimeParams["application_name"] == observerApplicationName}
	data.ConnConfig.BuildFrontend = func(r io.Reader, out io.Writer) *pgproto3.Frontend {
		return w.frontend(&protocolReader{Reader: r, conn: state}, &protocolWriter{Writer: out, conn: state, headerFilled: 1})
	}
	if state.own {
		next := data.ConnConfig.AfterConnect
		data.ConnConfig.AfterConnect = func(ctx context.Context, pg *pgconn.PgConn) error {
			if next != nil {
				if err := next(ctx, pg); err != nil {
					return err
				}
			}
			return state.identify(ctx, pg)
		}
	}
	return context.WithValue(ctx, connectingWatchKey{}, state)
}

// identify reads the backend start of pg, the observer's own connection, as it connects
// (observerIdentity), within observerReadTimeout. TraceConnectEnd has not yet marked the
// connection connected, so the read opens no candidate. A connection whose start it cannot read
// fails to connect: a backend of no known start could not be told apart from a later one that
// takes its pid, so a retired candidate on it could never be proven gone (retire).
func (c *watchedConn) identify(ctx context.Context, pg *pgconn.PgConn) error {
	ctx, cancel := context.WithTimeout(ctx, observerReadTimeout)
	defer cancel()
	results, err := pg.Exec(ctx, observerIdentity).ReadAll()
	if err == nil && (len(results) != 1 || len(results[0].Rows) != 1 || len(results[0].Rows[0]) != 1) {
		err = errors.New("the read answered no single value")
	}
	var micros int64
	if err == nil {
		micros, err = strconv.ParseInt(string(results[0].Rows[0][0]), 10, 64)
	}
	if err != nil {
		return fmt.Errorf("read the transaction observer's own backend start: %w", err)
	}
	c.mu.Lock()
	c.backendStart = time.UnixMicro(micros)
	c.mu.Unlock()
	return nil
}

// TraceConnectEnd records the connected backend's pid and starts watching its protocol. Writes
// and reads before it (the startup, authentication and the connection's own validation) open no
// candidate.
func (w *transactionWatch) TraceConnectEnd(ctx context.Context, data pgx.TraceConnectEndData) {
	if data.Err != nil || data.Conn == nil {
		return
	}
	state := ctx.Value(connectingWatchKey{}).(*watchedConn)
	pg := data.Conn.PgConn()
	state.pid = pg.PID()
	state.application = pg.ParameterStatus("application_name")
	state.pending.Store(0)
	pg.CustomData()[transactionWatchKey] = state
	state.connected.Store(true)
}

type unwatchedKey struct{}

// withoutTransactionWatch marks ctx so that no call on it, or on a context derived from it, opens
// a candidate: it marks the work the transaction log leaves out, which may run past longtx.After
// and bounds its own lock waits rather than its whole run.
//   - The migration runner's (Store.migrateSet), its lock watch's included: each migration bounds
//     its own statements and lock waits.
//   - A concurrent index build, outside the transactions the log covers as autovacuum and the
//     migration runner are: the search index build's call that sends its CREATE INDEX
//     CONCURRENTLY and the DROP INDEX CONCURRENTLY of its leftover (buildOutlivingContext), its
//     lock watch's readings included. It bounds each lock wait by pgmigrate.IndexBuildLockTimeout
//     and runs for minutes at production's volume.
//
// traced reads the mark at each call, so a later call on an unmarked context, on the same
// connection, is watched again, as the rest of the search index build is.
func withoutTransactionWatch(ctx context.Context) context.Context {
	return context.WithValue(ctx, unwatchedKey{}, true)
}

const transactionWatchKey = "dispatch.store.transactionWatch"

// traced records, before a traced call writes anything, whether its context carries
// withoutTransactionWatch's mark, the connection's application_name, which a candidate the call
// opens takes, and when the call began: work it starts before its first write, such as a copy's
// rows, belongs to the candidate too.
func (w *transactionWatch) traced(ctx context.Context, conn *pgx.Conn) {
	pg := conn.PgConn()
	state, _ := pg.CustomData()[transactionWatchKey].(*watchedConn)
	if state == nil {
		return
	}
	state.exempt.Store(ctx.Value(unwatchedKey{}) != nil)
	state.application = pg.ParameterStatus("application_name")
	state.calledAt = time.Now()
}

// untraced is a traced call's end. A call that leaves the observer's own connection closed retires
// it (watchedConn.retire): pgx sends nothing on it again, and a FATAL answer closes it with no
// Terminate for terminating to see.
func (w *transactionWatch) untraced(conn *pgx.Conn) {
	if state, _ := conn.PgConn().CustomData()[transactionWatchKey].(*watchedConn); state != nil {
		state.calledAt = time.Time{}
		if state.own && conn.IsClosed() {
			state.retire()
		}
	}
}

func (w *transactionWatch) TraceQueryStart(ctx context.Context, conn *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	w.traced(ctx, conn)
	return ctx
}

func (w *transactionWatch) TraceQueryEnd(_ context.Context, conn *pgx.Conn, _ pgx.TraceQueryEndData) {
	w.untraced(conn)
}

func (w *transactionWatch) TraceBatchStart(ctx context.Context, conn *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	w.traced(ctx, conn)
	return ctx
}

func (w *transactionWatch) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (w *transactionWatch) TraceBatchEnd(_ context.Context, conn *pgx.Conn, _ pgx.TraceBatchEndData) {
	w.untraced(conn)
}

func (w *transactionWatch) TraceCopyFromStart(ctx context.Context, conn *pgx.Conn, _ pgx.TraceCopyFromStartData) context.Context {
	w.traced(ctx, conn)
	return ctx
}

func (w *transactionWatch) TraceCopyFromEnd(_ context.Context, conn *pgx.Conn, _ pgx.TraceCopyFromEndData) {
	w.untraced(conn)
}

func (w *transactionWatch) logger() *slog.Logger {
	if w.log != nil {
		return w.log
	}
	return slog.Default()
}

// The timing of a candidate's observations.
const (
	// firstLook is how long after a candidate opens the observer first reads its backend: early
	// enough that a read finding the transaction gone proves it ended within longtx.After.
	firstLook = longtx.After - 500*time.Millisecond
	// beforeLook is how long after a transaction's earliest start (tracked.startLo) the observer
	// reads it once more while it is not proven long and that moment is still ahead: a read that
	// finds it gone then still proves it short, which no read past longtx.After can. It is a
	// deadline, never evidence: a read answered late is judged by its own times.
	beforeLook = longtx.After - 50*time.Millisecond
	// unconfirmedLook is the longest between two reads of a transaction not yet proven long, and
	// confirmedLook of one proven long, so an end the client cannot see is bounded closely: a
	// server sends no answer of a message or a pipeline before its last, so the client sees no end
	// inside one.
	unconfirmedLook = time.Second
	confirmedLook   = 500 * time.Millisecond
	// thresholdMargin is how far past the moment a transaction's proven age would reach
	// longtx.After the read that may first prove it long is due, and markMargin the same for each
	// later mark, so the read's own time is past the mark.
	thresholdMargin = time.Millisecond
	markMargin      = 20 * time.Millisecond
	// retryLook is how soon a failed read is tried again, and unsettledLook how soon a read that
	// found a backend's transaction changing.
	retryLook     = 250 * time.Millisecond
	unsettledLook = 50 * time.Millisecond
	// closeLook is how soon a closed connection's backend is read again while it is still
	// there, for its first closeLooks reads.
	closeLook  = 20 * time.Millisecond
	closeLooks = 25
	// unsettledReads is how many reads in a row that find a backend's transaction changing write
	// a coverage record.
	unsettledReads = 3
)

// The command tags whose CommandComplete the reader tells apart.
const (
	tagCommit   = 1
	tagRollback = 2
)

// pathDepth is how many frames a candidate keeps of the stack that opened it, and pathFrames how
// many of those outside the plumbing a record names.
const (
	pathFrames = 4
	pathDepth  = 32
)

// watchedConn is one connection's state. The writer and the reader run on the connection's
// caller (pgconn serializes them), the timer and the observer on goroutines of their own: what
// those share is under mu, and the protocol counts the writer and reader keep are atomic.
type watchedConn struct {
	watch *transactionWatch
	pid   uint32
	// own is whether this is the observer's own connection, whose open read it never asks itself
	// to observe: only once pgx has closed the connection (retire) does a read on a replacement
	// connection settle it.
	own       bool
	connected atomic.Bool
	// pending counts the Sync, Query and FunctionCall messages written that no ReadyForQuery has
	// answered yet.
	pending atomic.Int32
	// active is whether a candidate is open, so the writer opens one without the lock.
	active atomic.Bool
	// multi is whether a Query of more than one statement is unanswered: its transactions after
	// the first carry the xact_start of the message, which then bounds their start from below only.
	multi atomic.Bool
	// exempt is whether the latest traced call's context carried withoutTransactionWatch's mark.
	exempt atomic.Bool
	// errored, lastTag and lastReady are what the reader saw since the last boundary: an
	// ErrorResponse, the last COMMIT or ROLLBACK, and the last ReadyForQuery's status. quiet is
	// whether nothing but a ReadyForQuery has come since a COMMIT's answer, so no statement ran
	// after it.
	errored   atomic.Bool
	lastTag   atomic.Uint32
	lastReady atomic.Uint32
	quiet     atomic.Bool
	// tags counts the COMMIT and ROLLBACK answers since the last ReadyForQuery.
	tags atomic.Int32
	// application is the connection's application_name, and calledAt the start of the traced
	// call in progress (zero between calls): both are written and read on the caller alone.
	application string
	calledAt    time.Time

	mu    sync.Mutex
	cand  candidate
	timer *time.Timer
	// queued is whether a read is queued for the candidate queuedFor.
	queued    bool
	queuedFor uint64
	// backendStart is the backend's start: on the observer's own connection read as it connects
	// (identify), on any other from the first read that finds the backend.
	backendStart time.Time
	seq          uint64
	// retired is whether pgx has closed this, the observer's own, connection (retire).
	retired bool
}

// candidate is the client's work from a write that can open a transaction to the ReadyForQuery
// that says none is open.
type candidate struct {
	open        bool
	exempt      bool
	seq         uint64
	application string
	depth       int
	pcs         [pathDepth]uintptr
	path        string
	// epoch is the earliest any transaction not yet seen can have started, on the client's clock.
	epoch time.Time
	// due is when the next read of the backend is due.
	due     time.Time
	tracked tracked
	// closing is set once the client wrote Terminate; closeOutcome is how the server ends the
	// transaction it holds then, and closeReads how many reads followed.
	closing      bool
	closeOutcome string
	closeReads   int
	unsettled    int
	incomplete   bool
	// endedSince counts the transactions the candidate saw end since the last ReadyForQuery.
	endedSince int
	// failed, stopped and ownRead are whether the candidate wrote that coverage record already.
	// failed resets when a read settles the incomplete episode.
	failed, stopped, ownRead bool
}

// tracked is the transaction an observation found on the candidate's backend.
type tracked struct {
	valid bool
	vxid  string
	// xactStart is pg_stat_activity's xact_start, on the database's clock. trusted is whether it
	// is the transaction's start; otherwise it bounds the start from below only.
	xactStart time.Time
	trusted   bool
	// firstUpper is the database's time no earlier than the first read that found it, and
	// lastLower the database's time no later than the latest.
	firstUpper, lastLower time.Time
	// startLo is the earliest it can have started on the client's clock: the candidate's epoch
	// when it was found, since its xact_start is on the database's clock. lastSeen is the client's
	// time no later than the latest read that found it open.
	startLo, lastSeen time.Time
	confirmed         bool
	// marks is how many longtx.After its records have proven.
	marks int64
}

func (t *tracked) id(pid uint32, backendStart time.Time) string {
	return longtx.TxID(int(pid), backendStart, t.vxid)
}

// lengthMin is the least Postgres's view proves the transaction lasted.
func (t *tracked) lengthMin() time.Duration {
	start := t.firstUpper
	if t.trusted {
		start = t.xactStart
	}
	return max(t.lastLower.Sub(start), 0)
}

// begin opens a candidate before the message that can open a transaction is written.
func (c *watchedConn) begin() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.cand.open {
		return
	}
	epoch := c.calledAt
	if epoch.IsZero() {
		epoch = time.Now()
	}
	c.seq++
	c.cand = candidate{open: true, exempt: c.exempt.Load(), seq: c.seq, application: c.application, epoch: epoch}
	c.cand.depth = runtime.Callers(4, c.cand.pcs[:])
	c.errored.Store(false)
	c.lastTag.Store(0)
	c.quiet.Store(false)
	c.active.Store(true)
	if c.cand.exempt {
		return
	}
	c.watch.unresolved.Add(1)
	c.schedule(epoch.Add(firstLook))
}

// schedule arms the timer for the next read at due. The caller holds mu.
func (c *watchedConn) schedule(due time.Time) {
	c.cand.due = due
	wait := time.Until(due)
	if c.timer == nil {
		c.timer = time.AfterFunc(wait, c.fire)
	} else {
		c.timer.Reset(wait)
	}
}

// finish closes the candidate. The caller holds mu.
func (c *watchedConn) finish() {
	if !c.cand.open {
		return
	}
	if c.timer != nil {
		c.timer.Stop()
	}
	c.setIncomplete(false)
	if !c.cand.exempt {
		c.watch.unresolved.Add(-1)
	}
	c.cand.open = false
	c.active.Store(false)
	c.exempt.Store(false)
}

// fire is the timer: a read of the backend is due.
func (c *watchedConn) fire() {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if !c.cand.open || c.cand.exempt || now.Before(c.cand.due) {
		return
	}
	if c.own {
		// The observer cannot read its own backend while that read is the one in question, so a
		// read still open at firstLook is a coverage fault, never a pass: the candidate stays
		// incomplete until it ends. A retired connection's candidate writes it too, once overdue,
		// and goes on asking for the read a replacement connection makes.
		if !c.cand.ownRead && !now.Before(c.cand.epoch.Add(firstLook)) {
			c.setIncomplete(true)
			c.cand.ownRead = true
			c.coverage(longtx.ReasonOwnRead, c.cand.epoch, -1, -1, nil)
		}
		if !c.retired {
			return
		}
	}
	c.request()
}

// request queues a read of the backend. The caller holds mu.
func (c *watchedConn) request() {
	if c.queued {
		return
	}
	if !c.watch.observer.request(c) {
		if !c.cand.stopped {
			c.cand.stopped = true
			c.coverage(longtx.ReasonStopped, c.cand.epoch, -1, -1, nil)
		}
		return
	}
	c.queued, c.queuedFor = true, c.cand.seq
}

// ready is a ReadyForQuery with status, read at at.
func (c *watchedConn) ready(status byte, at time.Time) {
	left := c.pending.Add(-1)
	if left < 0 {
		c.pending.Store(0)
		left = 0
	}
	if left == 0 {
		c.multi.Store(false)
	}
	c.lastReady.Store(uint32(status))
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.cand.open {
		c.answered()
		return
	}
	if status != 'I' {
		if status == 'E' && c.cand.tracked.valid && !c.cand.exempt && !c.own {
			// A failed block: the top-level transaction ended, or only a savepoint's did.
			c.request()
		}
		c.answered()
		return
	}
	// No transaction is open on the server: every one the candidate ran has ended. The last one's
	// outcome is read from the answers since the previous ReadyForQuery, which all come now: each
	// COMMIT or ROLLBACK answered belongs to a transaction in the order they ran, and each one the
	// observer saw end came before the last. A COMMIT or ROLLBACK answered right before this one
	// ended the last transaction, when no more answers came than transactions the observer saw end
	// before it, plus that one; with no answer of its own, the last transaction ran with no BEGIN,
	// and Postgres committed it unless an error came. Any other count leaves the outcome unknown.
	if !c.cand.exempt && !c.own {
		answers, ended := int(c.tags.Load()), c.cand.endedSince
		outcome := longtx.Unknown
		switch {
		case answers > ended+1:
		case c.quiet.Load():
			outcome = longtx.Commit
			if c.lastTag.Load() == tagRollback {
				outcome = longtx.Rollback
			}
		case answers > ended:
		case c.errored.Load():
			outcome = longtx.Rollback
		default:
			outcome = longtx.Commit
		}
		c.ended(at, outcome, longtx.SeenReady, false)
	}
	c.errored.Store(false)
	c.answered()
	if left == 0 {
		c.finish()
	}
}

// answered starts the count of answers and observed ends of the next group of messages, which the
// next ReadyForQuery ends. The caller holds mu.
func (c *watchedConn) answered() {
	c.lastTag.Store(0)
	c.quiet.Store(false)
	c.tags.Store(0)
	c.cand.endedSince = 0
}

// tag is a CommandComplete of COMMIT or ROLLBACK. It ends nothing by itself: a pipeline's or a
// multi-statement message's answers all come at its end, and ROLLBACK also answers a rollback to a
// savepoint, which leaves the transaction open. An error before it belongs to the transaction it
// ended.
func (c *watchedConn) tag(tag uint32) {
	c.lastTag.Store(tag)
	c.tags.Add(1)
	c.errored.Store(false)
	c.quiet.Store(true)
}

// terminating is the client writing Terminate.
func (c *watchedConn) terminating() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.cand.open || c.cand.exempt || c.cand.closing {
		return
	}
	c.cand.closing = true
	c.cand.closeOutcome = longtx.Unknown
	if ready := byte(c.lastReady.Load()); c.pending.Load() == 0 && (ready == 'T' || ready == 'E') {
		// An open or failed block with nothing in flight: Postgres rolls it back.
		c.cand.closeOutcome = longtx.Rollback
	}
	if c.own {
		c.retireLocked()
		return
	}
	c.schedule(time.Now())
	c.request()
}

// retire is the end of the observer's own connection on the client's side: pgx has closed it and
// sends nothing on it again. Its backend may still be running what it was sent, or still be
// leaving, so an open candidate stays open and incomplete and asks for a read, which the observer
// makes on a replacement connection and which ends the candidate only once the backend it names
// is gone (observed). The own-read and failed coverage records it wrote stay. A later call does
// nothing.
func (c *watchedConn) retire() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.retireLocked()
}

// retireLocked is retire with mu held.
func (c *watchedConn) retireLocked() {
	if c.retired {
		return
	}
	c.retired = true
	if !c.cand.open || c.cand.exempt {
		return
	}
	c.setIncomplete(true)
	c.schedule(time.Now())
	c.request()
}

// ended is evidence at at that every transaction the candidate ran so far has ended: the tracked
// one ends with outcome found by seen, and one never seen is short only if the epoch says so.
// The caller holds mu.
func (c *watchedConn) ended(at time.Time, outcome, seen string, closed bool) {
	if c.cand.tracked.valid {
		next := c.cand.tracked.lastSeen
		c.endTracked(at, outcome, seen, closed)
		c.cand.epoch = maxTime(c.cand.epoch, next)
		c.cand.endedSince++
		return
	}
	if length := at.Sub(c.cand.epoch); length > longtx.After {
		c.coverage(longtx.ReasonUnresolved, c.cand.epoch, 0, length, nil)
	}
}

// endTracked writes the tracked transaction's end at the latest at: its end record where it was
// proven long, nothing where it is known short, and a coverage record where neither holds. The
// caller holds mu.
func (c *watchedConn) endTracked(at time.Time, outcome, seen string, closed bool) {
	t := &c.cand.tracked
	least := t.lengthMin()
	most := max(at.Sub(t.startLo), least)
	switch {
	case t.confirmed:
		c.writeEnd(least, most, outcome, seen, closed)
	case most > longtx.After:
		c.coverage(longtx.ReasonUnresolved, t.startLo, least, most, nil)
	}
	t.valid = false
}

// setIncomplete counts the candidate from its first failed or unsettled read until a read settles
// it or it ends. The caller holds mu.
func (c *watchedConn) setIncomplete(incomplete bool) {
	if c.cand.incomplete == incomplete {
		return
	}
	c.cand.incomplete = incomplete
	if incomplete {
		c.watch.incomplete.Add(1)
	} else {
		c.watch.incomplete.Add(-1)
		c.cand.failed = false
		c.cand.unsettled = 0
	}
}

// observed is the observer's read of the backend: sent and answered are the client's times
// around it.
func (c *watchedConn) observed(view backendView, sent, answered time.Time, readErr error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	stale := c.queuedFor != c.cand.seq
	c.queued = false
	if !c.cand.open || c.cand.exempt || stale {
		return
	}
	if readErr != nil {
		c.setIncomplete(true)
		if !c.cand.failed {
			c.cand.failed = true
			c.coverage(longtx.ReasonFailed, c.cand.epoch, -1, -1, readErr)
		}
		c.schedule(answered.Add(retryLook))
		return
	}
	if c.retired {
		// A read on a replacement of the observer's own connection, which only the end of the
		// old backend settles: its pid gone, or held by a backend of another start. That backend
		// still there settles nothing, even idle: what the closed client sent may still wait
		// unread in its socket.
		if view.found && (c.backendStart.IsZero() || view.backendStart.Equal(c.backendStart)) {
			c.schedule(answered.Add(retryLook))
			return
		}
		outcome := longtx.Unknown
		if c.cand.closing {
			outcome = c.cand.closeOutcome
		}
		c.ended(answered, outcome, longtx.SeenClosed, true)
		c.finish()
		return
	}
	if view.found && c.backendStart.IsZero() {
		c.backendStart = view.backendStart
	}
	switch {
	case !view.found || !view.backendStart.Equal(c.backendStart):
		// The backend is gone: its connection closed, and Postgres ended what it held.
		c.setIncomplete(false)
		outcome := longtx.Unknown
		if c.cand.closing {
			outcome = c.cand.closeOutcome
		}
		c.ended(answered, outcome, longtx.SeenClosed, true)
		c.finish()
		return
	case view.xactStart.IsZero():
		// No transaction at the read: the tracked one, and any before, ended before it.
		c.setIncomplete(false)
		outcome, seen := longtx.Unknown, longtx.SeenObserved
		if c.cand.closing {
			outcome, seen = c.cand.closeOutcome, longtx.SeenClosed
		} else if c.errored.Load() && byte(c.lastReady.Load()) == 'E' {
			// A failed block whose transaction the read no longer finds: it was aborted.
			outcome = longtx.Rollback
		}
		c.ended(answered, outcome, seen, c.cand.closing)
		if c.cand.closing {
			c.finish()
			return
		}
		c.cand.epoch = sent
		c.cand.unsettled = 0
		c.schedule(sent.Add(firstLook))
		return
	case view.vxid == "":
		// The transaction changed between the read's two looks at its lock.
		c.setIncomplete(true)
		c.cand.unsettled++
		if c.cand.unsettled == unsettledReads {
			c.coverage(longtx.ReasonUnsettled, c.cand.epoch, -1, -1, nil)
		}
		c.schedule(answered.Add(unsettledLook))
		return
	}
	c.setIncomplete(false)
	t := &c.cand.tracked
	if !t.valid || t.vxid != view.vxid {
		if t.valid {
			// The tracked transaction ended before this one was found.
			c.ended(answered, longtx.Unknown, longtx.SeenObserved, false)
		}
		trusted := !c.multi.Load()
		*t = tracked{valid: true, vxid: view.vxid, xactStart: view.xactStart, trusted: trusted,
			firstUpper: view.upper, lastLower: view.lower, lastSeen: sent, startLo: c.cand.epoch}
		// A transaction may have run and ended unseen before this one started.
		before := answered
		if trusted {
			before = answered.Add(view.xactStart.Sub(view.lower))
		}
		if gap := before.Sub(c.cand.epoch); gap > longtx.After {
			c.coverage(longtx.ReasonUnseen, c.cand.epoch, 0, gap, nil)
		}
	} else {
		t.lastLower, t.lastSeen = view.lower, sent
	}
	least := t.lengthMin()
	switch {
	case !t.confirmed && least > longtx.After:
		t.confirmed = true
		t.marks = int64(least / longtx.After)
		c.writeOpen(least)
	case t.confirmed && least >= time.Duration(t.marks+1)*longtx.After:
		t.marks = int64(least / longtx.After)
		c.writeOpen(least)
	}
	margin, look := thresholdMargin, unconfirmedLook
	if t.confirmed {
		margin, look = markMargin, confirmedLook
	}
	due := answered.Add(time.Duration(t.marks+1)*longtx.After - least + margin)
	due = minTime(due, answered.Add(look))
	if before := t.startLo.Add(beforeLook); !t.confirmed && before.After(answered) {
		// The look just before longtx.After, while it is still ahead: a read answered past it
		// schedules none, so a late read makes no catch-up read.
		due = minTime(due, before)
	}
	if c.cand.closing {
		c.cand.closeReads++
		look := retryLook
		if c.cand.closeReads <= closeLooks {
			look = closeLook
		}
		due = minTime(due, answered.Add(look))
	}
	c.schedule(due)
}

// writeOpen writes the tracked transaction's long-transaction record at age. The caller holds mu.
func (c *watchedConn) writeOpen(age time.Duration) {
	attrs := c.transactionAttrs(longtx.AgeKey, age.Milliseconds())
	c.watch.logger().LogAttrs(context.Background(), slog.LevelWarn, longtx.OpenMessage, attrs...)
}

// writeEnd writes the tracked transaction's end record. The caller holds mu.
func (c *watchedConn) writeEnd(least, most time.Duration, outcome, seen string, closed bool) {
	attrs := c.transactionAttrs(longtx.LengthMinKey, least.Milliseconds())
	attrs = append(attrs, slog.Int64(longtx.LengthKey, most.Milliseconds()),
		slog.String(longtx.EndKey, outcome), slog.String(longtx.SeenKey, seen))
	if closed {
		attrs = append(attrs, slog.Bool(longtx.ClosedKey, true))
	}
	c.watch.logger().LogAttrs(context.Background(), slog.LevelWarn, longtx.EndMessage, attrs...)
}

// transactionAttrs is what every record of the tracked transaction carries, then key=value.
func (c *watchedConn) transactionAttrs(key string, value int64) []slog.Attr {
	t := &c.cand.tracked
	return []slog.Attr{
		slog.String(longtx.ProcessKey, c.watch.process),
		slog.String(longtx.TxKey, t.id(c.pid, c.backendStart)),
		slog.String(longtx.PathKey, c.path()),
		slog.Int(longtx.PIDKey, int(c.pid)),
		slog.String(longtx.BackendStartKey, stamp(c.backendStart)),
		slog.String(longtx.VXIDKey, t.vxid),
		slog.String(longtx.XactStartKey, stamp(t.xactStart)),
		slog.String(longtx.EarliestStartKey, stamp(t.startLo)),
		slog.String(longtx.ApplicationKey, c.cand.application),
		slog.Int64(key, value),
	}
}

// coverage writes a coverage record of reason for the time from from, with the bounds of the
// length in question where they are known (negative where not) and the read's error where one
// failed. The caller holds mu.
func (c *watchedConn) coverage(reason string, from time.Time, least, most time.Duration, readErr error) {
	attrs := []slog.Attr{
		slog.String(longtx.ProcessKey, c.watch.process),
		slog.String(longtx.ReasonKey, reason),
		slog.String(longtx.FromKey, stamp(from)),
		slog.String(longtx.PathKey, c.path()),
		slog.Int(longtx.PIDKey, int(c.pid)),
		slog.String(longtx.ApplicationKey, c.cand.application),
	}
	if t := &c.cand.tracked; t.valid {
		attrs = append(attrs, slog.String(longtx.TxKey, t.id(c.pid, c.backendStart)), slog.String(longtx.VXIDKey, t.vxid))
	}
	if least >= 0 {
		attrs = append(attrs, slog.Int64(longtx.LengthMinKey, least.Milliseconds()))
	}
	if most >= 0 {
		attrs = append(attrs, slog.Int64(longtx.LengthKey, most.Milliseconds()))
	}
	if readErr != nil {
		attrs = append(attrs, slog.String(longtx.ErrorKey, readErr.Error()))
	}
	c.watch.observer.failures.Add(1)
	c.watch.logger().LogAttrs(context.Background(), slog.LevelWarn, longtx.CoverageMessage, attrs...)
}

// stamp is t as a record writes it, empty for the zero time.
func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339Nano)
}

func maxTime(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func minTime(a, b time.Time) time.Time {
	if a.Before(b) {
		return a
	}
	return b
}

// storePlumbing is the store's files whose frames a path skips: they open and run a caller's
// transaction, so the caller's own frame comes first.
var storePlumbing = []string{"pool.go", "pool_cut.go", "hold.go", "session_lock.go", "request_time.go", "large_arguments.go", "transaction_watch.go", "transaction_observer.go"}

const (
	storePackage  = "github.com/sjawhar/envoy/internal/dispatch/store."
	modulePrefix  = "github.com/sjawhar/envoy/internal/"
	pgxPackage    = "github.com/jackc/pgx/"
	runtimePrefix = "runtime."
)

// path is the candidate's opening code path, symbolized once. The caller holds mu.
func (c *watchedConn) path() string {
	if c.cand.path != "" {
		return c.cand.path
	}
	var path strings.Builder
	named := 0
	frames := runtime.CallersFrames(c.cand.pcs[:c.cand.depth])
	for named < pathFrames {
		frame, more := frames.Next()
		if !plumbing(frame) {
			if named > 0 {
				path.WriteString(" < ")
			}
			path.WriteString(strings.TrimPrefix(frame.Function, modulePrefix))
			if named == 0 {
				path.WriteString(" " + filepath.Base(frame.File) + ":" + strconv.Itoa(frame.Line))
			}
			named++
		}
		if !more {
			break
		}
	}
	c.cand.path = path.String()
	return c.cand.path
}

func plumbing(frame runtime.Frame) bool {
	switch {
	case strings.HasPrefix(frame.Function, runtimePrefix), strings.HasPrefix(frame.Function, pgxPackage):
		return true
	case strings.HasPrefix(frame.Function, storePackage):
		return slices.Contains(storePlumbing, filepath.Base(frame.File))
	}
	return false
}

// protocolReader reads the server's messages after decryption, skipping each body by its length
// and keeping only what ReadyForQuery, a CommandComplete of COMMIT or ROLLBACK and ErrorResponse
// say.
type protocolReader struct {
	io.Reader
	conn         *watchedConn
	header       [5]byte
	headerFilled int
	body         int
	kind         byte
	tag          [9]byte
	tagFilled    int
}

func (r *protocolReader) Read(b []byte) (int, error) {
	n, err := r.Reader.Read(b)
	if n > 0 && r.conn.connected.Load() {
		r.scan(b[:n])
	}
	return n, err
}

func (r *protocolReader) scan(b []byte) {
	for len(b) > 0 {
		if r.body > 0 {
			take := min(r.body, len(b))
			switch r.kind {
			case 'Z':
				r.conn.ready(b[0], time.Now())
			case 'C':
				r.tagFilled += copy(r.tag[min(r.tagFilled, len(r.tag)):], b[:take])
			}
			r.body -= take
			b = b[take:]
			if r.body == 0 && r.kind == 'C' {
				r.completed()
			}
			continue
		}
		filled := copy(r.header[r.headerFilled:], b)
		r.headerFilled += filled
		b = b[filled:]
		if r.headerFilled < len(r.header) {
			return
		}
		r.headerFilled = 0
		r.kind = r.header[0]
		switch r.kind {
		case 'Z', 'N', 'S', 'A':
		default:
			r.conn.quiet.Store(false)
		}
		r.body = max(int(binary.BigEndian.Uint32(r.header[1:]))-4, 0)
		r.tagFilled = 0
		if r.kind == 'E' {
			r.conn.errored.Store(true)
		}
	}
}

// completed reads the command tag of the CommandComplete just read whole.
func (r *protocolReader) completed() {
	tag := r.tag[:min(r.tagFilled, len(r.tag))]
	switch {
	case bytes.Equal(tag, []byte("COMMIT\x00")):
		r.conn.tag(tagCommit)
	case bytes.Equal(tag, []byte("ROLLBACK\x00")):
		r.conn.tag(tagRollback)
	}
}

// protocolWriter reads the client's messages before they are written, so a candidate opens, and
// an unanswered Sync is counted, before the server can answer.
type protocolWriter struct {
	io.Writer
	conn         *watchedConn
	header       [5]byte
	headerFilled int
	body         int
	kind         byte
	// semicolon is whether the Query being written holds a ";" with nothing after it yet but
	// white space.
	semicolon bool
}

func (w *protocolWriter) Write(b []byte) (int, error) {
	w.scan(b)
	return w.Writer.Write(b)
}

func (w *protocolWriter) scan(b []byte) {
	for len(b) > 0 {
		if w.body > 0 {
			take := min(w.body, len(b))
			if w.kind == 'Q' && w.conn.connected.Load() {
				w.statements(b[:take])
			}
			w.body -= take
			b = b[take:]
			continue
		}
		filled := copy(w.header[w.headerFilled:], b)
		w.headerFilled += filled
		b = b[filled:]
		if w.headerFilled < len(w.header) {
			return
		}
		w.headerFilled = 0
		w.kind = w.header[0]
		w.body = max(int(binary.BigEndian.Uint32(w.header[1:]))-4, 0)
		w.semicolon = false
		if w.conn.connected.Load() {
			w.message()
		}
	}
}

// message is the header of a message about to be written.
func (w *protocolWriter) message() {
	c := w.conn
	switch w.kind {
	case 'Q', 'S', 'F':
		c.pending.Add(1)
	case 'X':
		c.terminating()
		return
	}
	switch w.kind {
	case 'Q', 'P', 'B', 'E', 'D', 'F':
		if !c.active.Load() {
			c.begin()
		}
	}
}

// statements marks a Query that holds more than one statement: a ";" followed by anything but
// white space and the closing NUL. A ";" inside a literal marks it too, which only loosens a
// bound.
func (w *protocolWriter) statements(body []byte) {
	if w.conn.multi.Load() {
		return
	}
	for _, b := range body {
		switch b {
		case ';':
			w.semicolon = true
		case ' ', '\t', '\r', '\n', 0:
		default:
			if w.semicolon {
				w.conn.multi.Store(true)
				return
			}
		}
	}
}
