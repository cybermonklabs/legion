package store

import (
	"bytes"
	"cmp"
	"context"
	"crypto/rand"
	"encoding/binary"
	"encoding/hex"
	"io"
	"log/slog"
	"maps"
	"net"
	"path/filepath"
	"regexp"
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

type transactionWatch struct {
	log            *slog.Logger
	frontend       pgconn.BuildFrontendFunc
	afterConnect   pgconn.AfterConnectFunc
	dial           pgconn.DialFunc
	observer       *transactionObserver
	process        string
	unresolved     atomic.Int64
	incomplete     candidateNames
	evidenceAfter  time.Duration
	spansAfter     time.Duration
	spanRoundTrips int64
	spans          candidateNames
	spanSeq        atomic.Uint64
}

func newTransactionWatch(log *slog.Logger, coverage time.Duration) *transactionWatch {
	var id [8]byte
	_, _ = rand.Read(id[:])
	watch := &transactionWatch{log: log, process: hex.EncodeToString(id[:])}
	watch.observer = newTransactionObserver(watch, coverage)
	return watch
}

type candidateNames struct {
	mu    sync.Mutex
	names map[*watchedConn]string
}

// Load is how many candidates the set holds.
func (s *candidateNames) Load() int64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return int64(len(s.names))
}

func (s *candidateNames) name(c *watchedConn, name string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.names == nil {
		s.names = map[*watchedConn]string{}
	}
	s.names[c] = name
}

func (s *candidateNames) drop(c *watchedConn) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.names, c)
}

func (s *candidateNames) named() (int64, string) {
	s.mu.Lock()
	names := slices.Sorted(maps.Values(s.names))
	s.mu.Unlock()
	return int64(len(names)), strings.Join(names, "; ")
}

func (w *transactionWatch) install(config *pgx.ConnConfig) {
	w.frontend, w.afterConnect, w.dial = config.BuildFrontend, config.AfterConnect, config.DialFunc
	if config.Tracer == nil {
		config.Tracer = w
	} else {
		config.Tracer = multitracer.New(config.Tracer, w)
	}
	if w.spansAfter > 0 {
		onPgError := config.OnPgError
		config.OnPgError = func(pg *pgconn.PgConn, pgErr *pgconn.PgError) bool {
			if onPgError == nil || onPgError(pg, pgErr) {
				return true
			}
			if state, _ := pg.CustomData()[transactionWatchKey].(*watchedConn); state != nil {
				state.failed(pgErr)
			}
			return false
		}
	}
}

type connectingWatchKey struct{}

// TraceConnectStart wraps the frontend of the configuration pgx owns for this connection
// (pgx.connect takes ownership of it before calling here), allocating the connection's state once.
// On the observer's own connection, and on every connection while the span threshold is set, it
// also chains identify after the configuration's pgconn AfterConnect, so the connection reads its
// backend's start before the pool hands it out. While the span threshold is set it also wraps the
// connection's dialer, so the connection counts its round trips on the wire (wireConn).
func (w *transactionWatch) TraceConnectStart(ctx context.Context, data pgx.TraceConnectStartData) context.Context {
	state := &watchedConn{watch: w, own: data.ConnConfig.RuntimeParams["application_name"] == observerApplicationName,
		whole: data.ConnConfig.DefaultQueryExecMode != pgx.QueryExecModeExec}
	data.ConnConfig.BuildFrontend = func(r io.Reader, out io.Writer) *pgproto3.Frontend {
		return w.frontend(&protocolReader{Reader: r, conn: state}, &protocolWriter{Writer: out, conn: state, headerFilled: 1})
	}
	if state.own || w.spansAfter > 0 {
		next := w.afterConnect
		data.ConnConfig.AfterConnect = func(ctx context.Context, pg *pgconn.PgConn) error {
			if next != nil {
				if err := next(ctx, pg); err != nil {
					return err
				}
			}
			return state.identify(ctx, pg)
		}
	}
	if w.spansAfter > 0 {
		dial := w.dial
		data.ConnConfig.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
			conn, err := dial(ctx, network, addr)
			if err != nil || state.connected.Load() {
				return conn, err
			}
			return &wireConn{Conn: conn, trips: &state.trips}, nil
		}
	}
	return context.WithValue(ctx, connectingWatchKey{}, state)
}

// TraceConnectEnd records the connected backend's pid and starts watching its protocol, where
// identify has not already, as it does while the span threshold is set. Writes and reads before
// that (the startup, authentication and the connection's own validation) open no candidate.
func (w *transactionWatch) TraceConnectEnd(ctx context.Context, data pgx.TraceConnectEndData) {
	if data.Err != nil || data.Conn == nil {
		return
	}
	state := ctx.Value(connectingWatchKey{}).(*watchedConn)
	pg := data.Conn.PgConn()
	if !state.connected.Load() {
		state.connect(pg)
	}
	pg.CustomData()[transactionWatchKey] = state
}

type unwatchedKey struct{}

func withoutTransactionWatch(ctx context.Context) context.Context {
	return context.WithValue(ctx, unwatchedKey{}, true)
}

// HNSWFreezeApplicationName is the application_name of the HNSW freeze's connection
// (internal/dispatch/hnswfreeze), which the freeze takes from here, and HNSWFreezeVacuum the start
// of the statement it sends for each heap, before the heap's quoted name, which the freeze spells
// itself: a freeze changed to send another statement is watched (hnswFreezeVacuum).
const (
	HNSWFreezeApplicationName = "dispatch-hnsw-freeze"
	HNSWFreezeVacuum          = "VACUUM (FREEZE, INDEX_CLEANUP OFF, VERBOSE) "
)

var hnswFreezeStatement = regexp.MustCompile(`^` + regexp.QuoteMeta(HNSWFreezeVacuum) + `"(?:[^"\x00]|"")+"\."(?:[^"\x00]|"")+"$`)

func hnswFreezeVacuum(application, sql string) bool {
	return application == HNSWFreezeApplicationName && hnswFreezeStatement.MatchString(sql)
}

var (
	textTreeDropStatement   = regexp.MustCompile(`^drop table "public"\."text_trees_(?:legacy|v[0-9]+)"$`)
	textTreeDetachStatement = regexp.MustCompile(`^alter table public\.text_trees detach partition "public"\."text_trees_(?:legacy|v[0-9]+)" (?:concurrently|finalize)$`)
)

type detachedDropKey struct{}

func withDetachedTextTreeDrop(ctx context.Context) context.Context {
	return context.WithValue(ctx, detachedDropKey{}, true)
}

func textTreeRetentionMaintenance(ctx context.Context, application, sql string) bool {
	if application != TextTreeRetentionApplicationName {
		return false
	}
	return textTreeDetachStatement.MatchString(sql) || (ctx.Value(detachedDropKey{}) != nil && textTreeDropStatement.MatchString(sql))
}

const transactionWatchKey = "dispatch.store.transactionWatch"

func (w *transactionWatch) traced(ctx context.Context, conn *pgx.Conn, sql string) {
	pg := conn.PgConn()
	state, _ := pg.CustomData()[transactionWatchKey].(*watchedConn)
	if state == nil {
		return
	}
	state.application = pg.ParameterStatus("application_name")
	state.exempt.Store(ctx.Value(unwatchedKey{}) != nil || hnswFreezeVacuum(state.application, sql) ||
		textTreeRetentionMaintenance(ctx, state.application, sql))
	state.calledAt = time.Now()
}

func (w *transactionWatch) untraced(ctx context.Context, conn *pgx.Conn, err error) {
	state, _ := conn.PgConn().CustomData()[transactionWatchKey].(*watchedConn)
	if state == nil {
		return
	}
	state.calledAt = time.Time{}
	state.exempt.Store(false)
	if (state.own || w.spansAfter > 0) && conn.IsClosed() {
		state.lost(ctx, err)
		if state.own {
			state.retire()
		}
	}
}

func (w *transactionWatch) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	w.traced(ctx, conn, data.SQL)
	return ctx
}

func (w *transactionWatch) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	w.untraced(ctx, conn, data.Err)
}

func (w *transactionWatch) TraceBatchStart(ctx context.Context, conn *pgx.Conn, _ pgx.TraceBatchStartData) context.Context {
	w.traced(ctx, conn, "")
	return ctx
}

func (w *transactionWatch) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (w *transactionWatch) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	w.untraced(ctx, conn, data.Err)
}

func (w *transactionWatch) TraceCopyFromStart(ctx context.Context, conn *pgx.Conn, _ pgx.TraceCopyFromStartData) context.Context {
	w.traced(ctx, conn, "")
	return ctx
}

func (w *transactionWatch) TraceCopyFromEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceCopyFromEndData) {
	w.untraced(ctx, conn, data.Err)
}

func (w *transactionWatch) logger() *slog.Logger {
	if w.log != nil {
		return w.log
	}
	return slog.Default()
}

const (
	firstLook       = longtx.After - 500*time.Millisecond
	beforeLook      = longtx.After - 50*time.Millisecond
	unconfirmedLook = time.Second
	confirmedLook   = 500 * time.Millisecond
	thresholdMargin = time.Millisecond
	markMargin      = 20 * time.Millisecond
	retryLook       = 250 * time.Millisecond
	unsettledLook   = 50 * time.Millisecond
	closeLook       = 20 * time.Millisecond
	closeLooks      = 25
	unsettledReads  = 3
	syncRoom        = 8
)

const evidenceBefore = longtx.After - beforeLook

const (
	tagCommit   = 1
	tagRollback = 2
)

const (
	pathFrames = 4
	pathDepth  = 32
)

type watchedConn struct {
	watch       *transactionWatch
	pid         uint32
	own         bool
	connected   atomic.Bool
	pending     atomic.Int32
	trips       atomic.Int64
	active      atomic.Bool
	multi       atomic.Bool
	exempt      atomic.Bool
	errored     atomic.Bool
	lastTag     atomic.Uint32
	lastReady   atomic.Uint32
	quiet       atomic.Bool
	tags        atomic.Int32
	application string
	calledAt    time.Time

	mu                            sync.Mutex
	cand                          candidate
	timer                         *time.Timer
	queued                        bool
	queuedFor                     uint64
	evidenceTimer                 *time.Timer
	evidenceQueued                bool
	evidenceQueuedFor             uint64
	spanTimer                     *time.Timer
	backendStart                  time.Time
	seq                           uint64
	evidenceBackend               time.Time
	retired                       bool
	settledStart                  time.Time
	whole                         bool
	groupStart                    time.Time
	syncs                         [syncRoom]time.Time
	syncHead, syncLen, unanswered int
	answeredStart                 time.Time
	idleSeen                      bool
	idleAfter                     time.Time
}

type candidate struct {
	open                     bool
	exempt                   bool
	seq                      uint64
	application              string
	depth                    int
	pcs                      [pathDepth]uintptr
	path                     string
	epoch                    time.Time
	due                      time.Time
	tracked                  tracked
	closing                  bool
	closeOutcome             string
	closeReads               int
	unsettled                int
	incomplete               bool
	endedSince               int
	failed, stopped, ownRead bool
	evidence                 tracked
	evidenceDue              time.Time
	evidenceEpoch            time.Time
	evidenced                string
	spanStart                time.Time
	tripsAt                  int64
	spanID                   string
	spanEnded                bool
}

type tracked struct {
	valid                 bool
	vxid                  string
	xactStart             time.Time
	trusted               bool
	firstUpper, lastLower time.Time
	startLo, lastSeen     time.Time
	confirmed             bool
	marks                 int64
}

func (t *tracked) id(pid uint32, backendStart time.Time) string {
	return longtx.TxID(int(pid), backendStart, t.vxid)
}

func (t *tracked) lengthMin() time.Duration {
	start := t.firstUpper
	if t.trusted {
		start = t.xactStart
	}
	return max(t.lastLower.Sub(start), 0)
}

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
	c.cand.tripsAt = c.trips.Load()
	if c.watch.spansAfter > 0 {
		c.cand.spanStart = epoch
		c.scheduleSpan()
	}
	if c.cand.exempt {
		return
	}
	c.watch.unresolved.Add(1)
	c.schedule(epoch.Add(firstLook))
	if c.watch.evidenceAfter > 0 && !c.own {
		c.scheduleEvidence(epoch, 0)
	}
}

func (c *watchedConn) schedule(due time.Time) {
	c.cand.due = due
	wait := time.Until(due)
	if c.timer == nil {
		c.timer = time.AfterFunc(wait, c.fire)
	} else {
		c.timer.Reset(wait)
	}
}

func (c *watchedConn) finish() {
	if !c.cand.open {
		return
	}
	if c.timer != nil {
		c.timer.Stop()
	}
	if c.evidenceTimer != nil {
		c.evidenceTimer.Stop()
	}
	if c.spanTimer != nil {
		c.spanTimer.Stop()
	}
	c.settle()
	if !c.cand.exempt {
		c.watch.unresolved.Add(-1)
	}
	c.cand.open = false
	c.active.Store(false)
}

func (c *watchedConn) fire() {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if !c.cand.open || c.cand.exempt || now.Before(c.cand.due) {
		return
	}
	if c.own {
		if !c.cand.ownRead && !now.Before(c.cand.epoch.Add(firstLook)) {
			c.setIncomplete(longtx.ReasonOwnRead, backendView{})
			c.cand.ownRead = true
			c.coverage(longtx.ReasonOwnRead, c.cand.epoch, -1, -1, nil)
		}
		if !c.retired {
			return
		}
	}
	c.request()
}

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
	c.answer(status)
	if !c.cand.open {
		c.answered()
		return
	}
	if status != 'I' {
		if status == 'E' && c.cand.tracked.valid && !c.cand.exempt && !c.own {
			c.request()
		}
		c.answered()
		return
	}
	if (!c.cand.exempt && !c.own) || c.watch.spansAfter > 0 {
		outcome := c.readyOutcome()
		if !c.cand.exempt && !c.own {
			c.ended(at, outcome, longtx.SeenReady, false, time.Time{})
		}
		if left == 0 {
			c.endSpan(at, outcome, "")
		}
	}
	c.errored.Store(false)
	c.answered()
	if left == 0 {
		c.finish()
	}
}

func (c *watchedConn) readyOutcome() string {
	answers, ended := int(c.tags.Load()), c.cand.endedSince
	switch {
	case answers > ended+1:
	case c.quiet.Load():
		if c.lastTag.Load() == tagRollback {
			return longtx.Rollback
		}
		return longtx.Commit
	case answers > ended:
	case c.errored.Load():
		return longtx.Rollback
	default:
		return longtx.Commit
	}
	return longtx.Unknown
}

func (c *watchedConn) answered() {
	c.lastTag.Store(0)
	c.quiet.Store(false)
	c.tags.Store(0)
	c.cand.endedSince = 0
}

func (c *watchedConn) tag(tag uint32) {
	c.lastTag.Store(tag)
	c.tags.Add(1)
	c.errored.Store(false)
	c.quiet.Store(true)
}

func (c *watchedConn) terminating() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.endSpan(time.Now(), longtx.SpanClosed, "")
	if !c.cand.open || c.cand.exempt || c.cand.closing {
		return
	}
	c.cand.closing = true
	c.cand.closeOutcome = longtx.Unknown
	if ready := byte(c.lastReady.Load()); c.pending.Load() == 0 && (ready == 'T' || ready == 'E') {
		c.cand.closeOutcome = longtx.Rollback
	}
	if c.own {
		c.retireLocked()
		return
	}
	c.schedule(time.Now())
	c.request()
}

func (c *watchedConn) retire() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.retireLocked()
}

func (c *watchedConn) retireLocked() {
	if c.retired {
		return
	}
	c.retired = true
	if !c.cand.open || c.cand.exempt {
		return
	}
	c.setIncomplete(longtx.ReasonOwnRead, backendView{})
	c.schedule(time.Now())
	c.request()
}

func (c *watchedConn) ended(at time.Time, outcome, seen string, closed bool, idle time.Time) {
	if c.cand.tracked.valid {
		next := c.cand.tracked.lastSeen
		c.endTracked(at, outcome, seen, closed, idle)
		c.cand.epoch = maxTime(c.cand.epoch, next)
		c.cand.endedSince++
		return
	}
	if length := at.Sub(c.cand.epoch); length > longtx.After {
		c.coverage(longtx.ReasonUnresolved, c.cand.epoch, 0, length, nil)
	}
}

func (c *watchedConn) endTracked(at time.Time, outcome, seen string, closed bool, idle time.Time) {
	t := &c.cand.tracked
	least := t.lengthMin()
	most := max(at.Sub(t.startLo), least)
	switch {
	case t.confirmed:
		c.writeEnd(least, most, outcome, seen, closed)
	case most <= longtx.After:
	case idle.IsZero():
		c.coverage(longtx.ReasonUnresolved, t.startLo, least, most, nil)
	case idle.Sub(t.xactStart) <= longtx.After:
		c.writeShort(least, idle)
	default:
		c.coverage(longtx.ReasonUnresolved, t.startLo, least, most, nil,
			append([]slog.Attr{slog.String(longtx.XactStartKey, stamp(t.xactStart))}, c.idleBound(idle)...)...)
	}
	t.valid = false
}

func (c *watchedConn) setIncomplete(reason string, view backendView) {
	c.cand.incomplete = true
	c.watch.incomplete.name(c, c.incompleteName(reason, view))
}

func (c *watchedConn) settle() {
	c.cand.unsettled = 0
	if c.cand.incomplete {
		c.cand.incomplete = false
		c.cand.failed = false
		c.watch.incomplete.drop(c)
	}
}

func (c *watchedConn) incompleteName(reason string, view backendView) string {
	earliest := c.cand.epoch
	if c.cand.tracked.valid {
		earliest = c.cand.tracked.startLo
	}
	return "pid=" + strconv.FormatUint(uint64(c.pid), 10) + " backend_start=" + cmp.Or(stamp(c.backendStart), "-") +
		" looks=" + cmp.Or(view.before, "-") + "," + cmp.Or(view.after, "-") +
		" earliest_start=" + stamp(earliest) + " reason=" + reason
}

func (c *watchedConn) heldAtMost(view backendView, answered time.Time, identified bool) (time.Duration, bool) {
	var held time.Duration
	bounded := false
	if !view.upper.IsZero() {
		start := c.settledStart
		if start.IsZero() {
			start = c.backendStart
		}
		held, bounded = view.upper.Sub(start), true
	}
	if identified && c.whole && view.pid == c.pid && !c.idleAfter.IsZero() {
		if sinceSent := answered.Sub(c.idleAfter); !bounded || sinceSent < held {
			held, bounded = sinceSent, true
		}
	}
	return held, bounded
}

func (c *watchedConn) sent(begins, ends bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if begins {
		c.groupStart = time.Now()
		if c.idleSeen && c.idleAfter.IsZero() {
			c.idleAfter = c.groupStart
		}
	}
	if ends {
		if c.syncLen == c.unanswered && c.syncLen < len(c.syncs) {
			c.syncs[(c.syncHead+c.syncLen)%len(c.syncs)] = c.groupStart
			c.syncLen++
		}
		c.unanswered++
		c.groupStart = time.Time{}
	}
}

func (c *watchedConn) answer(status byte) {
	if c.unanswered == 0 {
		c.whole = false
	} else {
		c.unanswered--
		if c.syncLen > 0 {
			c.answeredStart = c.syncs[c.syncHead]
			c.syncHead = (c.syncHead + 1) % len(c.syncs)
			c.syncLen--
		}
	}
	if status != 'I' {
		return
	}
	c.idleSeen = true
	switch {
	case c.syncLen > 0:
		c.idleAfter = c.syncs[c.syncHead]
	case c.unanswered > 0:
		c.idleAfter = c.answeredStart
	default:
		c.idleAfter = c.groupStart
	}
}

func (c *watchedConn) observed(view backendView, sent, answered time.Time, readErr error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	stale := c.queuedFor != c.cand.seq
	c.queued = false
	if !c.cand.open || c.cand.exempt || stale {
		return
	}
	if c.watch.evidenceAfter > 0 {
		defer c.evidenceRead(view, sent, answered, readErr)
	}
	if readErr != nil {
		c.setIncomplete(longtx.ReasonFailed, backendView{})
		if !c.cand.failed {
			c.cand.failed = true
			c.coverage(longtx.ReasonFailed, c.cand.epoch, -1, -1, readErr)
		}
		c.schedule(answered.Add(retryLook))
		return
	}
	if c.retired {
		if view.found && (c.backendStart.IsZero() || view.backendStart.Equal(c.backendStart)) {
			c.schedule(answered.Add(retryLook))
			return
		}
		c.endSpan(answered, longtx.SpanTransportError, spanBackendGone)
		outcome := longtx.Unknown
		if c.cand.closing {
			outcome = c.cand.closeOutcome
		}
		c.ended(answered, outcome, longtx.SeenClosed, true, time.Time{})
		c.finish()
		return
	}
	identified := !c.backendStart.IsZero()
	if view.found && !identified {
		c.backendStart = view.backendStart
	}
	switch {
	case !view.found || !view.backendStart.Equal(c.backendStart):
		c.settle()
		c.endSpan(answered, longtx.SpanTransportError, spanBackendGone)
		outcome := longtx.Unknown
		if c.cand.closing {
			outcome = c.cand.closeOutcome
		}
		c.ended(answered, outcome, longtx.SeenClosed, true, time.Time{})
		c.finish()
		return
	case view.xactStart.IsZero():
		c.settle()
		c.settledStart = view.lower
		outcome, seen := longtx.Unknown, longtx.SeenObserved
		if c.cand.closing {
			outcome, seen = c.cand.closeOutcome, longtx.SeenClosed
		} else if c.errored.Load() && byte(c.lastReady.Load()) == 'E' {
			outcome = longtx.Rollback
		}
		c.ended(answered, outcome, seen, c.cand.closing, view.idleSince)
		if c.cand.closing {
			c.finish()
			return
		}
		c.cand.epoch = sent
		c.schedule(sent.Add(firstLook))
		return
	case view.vxid == "":
		c.cand.unsettled++
		if c.cand.unsettled == unsettledReads {
			c.coverage(longtx.ReasonUnsettled, c.cand.epoch, -1, -1, nil)
		}
		if held, bounded := c.heldAtMost(view, answered, identified); !bounded || held >= longtx.After {
			c.setIncomplete(longtx.ReasonUnsettled, view)
		}
		c.schedule(answered.Add(unsettledLook))
		return
	}
	c.settle()
	c.settledStart = view.xactStart
	t := &c.cand.tracked
	if !t.valid || t.vxid != view.vxid {
		if t.valid {
			c.ended(answered, longtx.Unknown, longtx.SeenObserved, false, time.Time{})
		}
		trusted := !c.multi.Load()
		*t = tracked{valid: true, vxid: view.vxid, xactStart: view.xactStart, trusted: trusted,
			firstUpper: view.upper, lastLower: view.lower, lastSeen: sent, startLo: c.cand.epoch}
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

func (c *watchedConn) writeOpen(age time.Duration) {
	attrs := c.transactionAttrs(&c.cand.tracked, c.backendStart, longtx.AgeKey, age.Milliseconds())
	c.watch.logger().LogAttrs(context.Background(), slog.LevelWarn, longtx.OpenMessage, attrs...)
}

func (c *watchedConn) writeEnd(least, most time.Duration, outcome, seen string, closed bool) {
	attrs := c.transactionAttrs(&c.cand.tracked, c.backendStart, longtx.LengthMinKey, least.Milliseconds())
	attrs = append(attrs, slog.Int64(longtx.LengthKey, most.Milliseconds()),
		slog.String(longtx.EndKey, outcome), slog.String(longtx.SeenKey, seen))
	if closed {
		attrs = append(attrs, slog.Bool(longtx.ClosedKey, true))
	}
	c.watch.logger().LogAttrs(context.Background(), slog.LevelWarn, longtx.EndMessage, attrs...)
}

func (c *watchedConn) transactionAttrs(t *tracked, backendStart time.Time, key string, value int64) []slog.Attr {
	return []slog.Attr{
		slog.String(longtx.ProcessKey, c.watch.process),
		slog.String(longtx.TxKey, t.id(c.pid, backendStart)),
		slog.String(longtx.PathKey, c.path()),
		slog.Int(longtx.PIDKey, int(c.pid)),
		slog.String(longtx.BackendStartKey, stamp(backendStart)),
		slog.String(longtx.VXIDKey, t.vxid),
		slog.String(longtx.XactStartKey, stamp(t.xactStart)),
		slog.String(longtx.EarliestStartKey, stamp(t.startLo)),
		slog.String(longtx.ApplicationKey, c.cand.application),
		slog.Int64(key, value),
	}
}

func (c *watchedConn) coverage(reason string, from time.Time, least, most time.Duration, readErr error, evidence ...slog.Attr) {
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
	attrs = append(attrs, evidence...)
	if readErr != nil {
		attrs = append(attrs, slog.String(longtx.ErrorKey, readErr.Error()))
	}
	c.watch.observer.failures.Add(1)
	c.watch.logger().LogAttrs(context.Background(), slog.LevelWarn, longtx.CoverageMessage, attrs...)
}

func (c *watchedConn) writeShort(least time.Duration, idle time.Time) {
	attrs := append(c.transactionAttrs(&c.cand.tracked, c.backendStart, longtx.LengthMinKey, least.Milliseconds()), c.idleBound(idle)...)
	c.watch.logger().LogAttrs(context.Background(), slog.LevelInfo, longtx.ShortMessage, attrs...)
}

func (c *watchedConn) idleBound(idle time.Time) []slog.Attr {
	bound := idle.Sub(c.cand.tracked.xactStart)
	return []slog.Attr{slog.String(longtx.StateChangeKey, stamp(idle)),
		slog.Int64(longtx.BoundKey, int64((bound+time.Millisecond-1)/time.Millisecond))}
}

func (c *watchedConn) fireEvidence() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.cand.open || c.cand.evidenceDue.IsZero() || time.Now().Before(c.cand.evidenceDue) || c.evidenceQueued ||
		(c.queued && c.queuedFor == c.cand.seq) {
		return
	}
	if c.watch.observer.requestEvidence(c) {
		c.evidenceQueued, c.evidenceQueuedFor = true, c.cand.seq
	}
}

func (c *watchedConn) evidenceObserved(view backendView, sent, answered time.Time, readErr error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	stale := c.evidenceQueuedFor != c.cand.seq
	c.evidenceQueued = false
	if stale {
		return
	}
	c.evidenceRead(view, sent, answered, readErr)
}

func (c *watchedConn) evidenceRead(view backendView, sent, answered time.Time, readErr error) {
	if !c.cand.open || c.cand.exempt || c.own {
		return
	}
	e := &c.cand.evidence
	backendStart := c.backendStart
	if backendStart.IsZero() {
		backendStart = c.evidenceBackend
	}
	var retry time.Duration
	switch {
	case readErr != nil:
		retry = retryLook
	case !view.found || (!backendStart.IsZero() && !view.backendStart.Equal(backendStart)):
		e.valid = false
		c.stopEvidence()
		return
	case view.xactStart.IsZero():
		e.valid = false
		c.cand.evidenceEpoch = maxTime(c.cand.evidenceEpoch, sent)
	case view.vxid == "":
		retry = unsettledLook
	default:
		if backendStart.IsZero() {
			backendStart = view.backendStart
			c.evidenceBackend = backendStart
		}
		if !e.valid || e.vxid != view.vxid {
			startLo := maxTime(c.cand.epoch, c.cand.evidenceEpoch)
			if e.valid {
				startLo = maxTime(startLo, e.lastSeen)
			}
			*e = tracked{valid: true, vxid: view.vxid, xactStart: view.xactStart, trusted: !c.multi.Load(),
				firstUpper: view.upper, lastLower: view.lower, lastSeen: sent, startLo: startLo}
		} else {
			e.lastLower, e.lastSeen = view.lower, sent
		}
		if age := e.lengthMin(); age >= c.watch.evidenceAfter && e.vxid != c.cand.evidenced {
			c.cand.evidenced = e.vxid
			c.writeEvidence(backendStart, age)
		}
	}
	c.scheduleEvidence(answered, retry)
}

func (c *watchedConn) scheduleEvidence(answered time.Time, retry time.Duration) {
	e := &c.cand.evidence
	threshold := c.watch.evidenceAfter
	var due time.Time
	switch {
	case retry > 0:
		due = answered.Add(retry)
	case !e.valid:
		due = maxTime(c.cand.epoch, c.cand.evidenceEpoch).Add(threshold - evidenceBefore)
	case e.vxid != c.cand.evidenced:
		due = minTime(answered.Add(threshold-e.lengthMin()+thresholdMargin), answered.Add(unconfirmedLook))
		if before := e.startLo.Add(threshold - evidenceBefore); before.After(answered) {
			due = minTime(due, before)
		}
	}
	if due.IsZero() || !due.Before(c.cand.due.Add(-observerBatchInterval)) {
		c.stopEvidence()
		return
	}
	c.cand.evidenceDue = due
	wait := time.Until(due)
	if c.evidenceTimer == nil {
		c.evidenceTimer = time.AfterFunc(wait, c.fireEvidence)
	} else {
		c.evidenceTimer.Reset(wait)
	}
}

func (c *watchedConn) stopEvidence() {
	c.cand.evidenceDue = time.Time{}
	if c.evidenceTimer != nil {
		c.evidenceTimer.Stop()
	}
}

func (c *watchedConn) writeEvidence(backendStart time.Time, age time.Duration) {
	attrs := append(c.transactionAttrs(&c.cand.evidence, backendStart, longtx.AgeKey, age.Milliseconds()),
		slog.Int64(longtx.ThresholdKey, c.watch.evidenceAfter.Milliseconds()),
		slog.String(longtx.InitiatingPathKey, c.initiatingPath()))
	c.watch.logger().LogAttrs(context.Background(), slog.LevelInfo, longtx.EvidenceMessage, attrs...)
}

func (c *watchedConn) initiatingPath() string {
	if path := c.framesFrom(plumbing); path != "" {
		return path
	}
	return c.framesFrom(watchFrame)
}

func (c *watchedConn) framesFrom(skip func(runtime.Frame) bool) string {
	var path strings.Builder
	frames := runtime.CallersFrames(c.cand.pcs[:c.cand.depth])
	opened := false
	for more := c.cand.depth > 0; more; {
		var frame runtime.Frame
		frame, more = frames.Next()
		if !opened && skip(frame) {
			continue
		}
		if opened {
			path.WriteString(" < ")
		}
		opened = true
		path.WriteString(strings.TrimPrefix(frame.Function, modulePrefix))
	}
	return path.String()
}

func watchFrame(frame runtime.Frame) bool {
	return strings.HasPrefix(frame.Function, storePackage) && filepath.Base(frame.File) == "transaction_watch.go"
}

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

var storePlumbing = []string{"pool.go", "pool_cut.go", "failover.go", "hold.go", "session_lock.go", "request_time.go", "large_arguments.go", "transaction_watch.go", "transaction_observer.go"}

const (
	storePackage  = "github.com/sjawhar/envoy/internal/dispatch/store."
	modulePrefix  = "github.com/sjawhar/envoy/internal/"
	pgxPackage    = "github.com/jackc/pgx/"
	runtimePrefix = "runtime."
)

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
	if err != nil {
		r.conn.failed(err)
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

func (r *protocolReader) completed() {
	tag := r.tag[:min(r.tagFilled, len(r.tag))]
	switch {
	case bytes.Equal(tag, []byte("COMMIT\x00")):
		r.conn.tag(tagCommit)
	case bytes.Equal(tag, []byte("ROLLBACK\x00")):
		r.conn.tag(tagRollback)
	}
}

type protocolWriter struct {
	io.Writer
	conn         *watchedConn
	header       [5]byte
	headerFilled int
	body         int
	kind         byte
	semicolon    bool
	grouped      bool
}

func (w *protocolWriter) Write(b []byte) (int, error) {
	w.scan(b)
	n, err := w.Writer.Write(b)
	if err != nil {
		w.conn.failed(err)
	}
	return n, err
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
	ends := w.kind == 'Q' || w.kind == 'S' || w.kind == 'F'
	if !w.grouped || ends {
		c.sent(!w.grouped, ends)
		w.grouped = !ends
	}
}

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
