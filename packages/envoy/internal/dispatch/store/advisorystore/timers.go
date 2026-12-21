package advisorystore

import (
	"context"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/metrics"
)

// The timers of each lock that the server's Go code takes, in this process, each labelled by the
// lock's row name alone (lock, observe): waitMetric is the time of the lock statement; holdMetric
// runs from the grant to the end of its transaction, to the rollback of the savepoint it was taken
// under, to the unlock of a session lock, or to the close of its connection; and cancelledMetric
// counts the batched takes whose batch their context cancelled. stateKey is where a traced
// connection keeps the holds it has not ended (tracked).
//
// A take that goes out alone - a try, or a statement of the caller's that embeds a take (Embed) -
// is timed by the client, from its send to its answer, also when its context ends. A polled try is
// timed from its first try to its grant, and one that answers false records nothing. A take in a
// batch (Batch.Send), where every take that waits goes, is timed on the server's clock, since pgx
// sends a batch as one pipeline and Postgres sends its answers only at its end. Each part of a
// batch that holds a take starts with the server's clock, T0, against S, the client's clock at the
// start of the write carrying T0's statement, and a server time T is the client time S + (T - T0).
// The opening query's rewriter arms the connection's clock for this part, after deallocation and
// before preparation or execution (clockArm.RewriteQuery). The frontend writer supplies S above
// TLS: the first flush after the latest frontend response read, after any preparation answers.
// QueryExecModeExec bypasses that writer through pgconn.ExecBatch, so its first transport write
// that can carry T0 supplies S instead: beneath Go's TLS client, the first application data record,
// and beneath TLS 1.3 the first record longer than the client's control records (writeClock). Later
// writes and TLS records leave the selected start alone. A part with no clock, or no eligible write
// for its own capture, logs an error even without installed metrics, and times nothing: its takes
// observe no wait and no hold, while the connection's holds, the skip rule and the recorder, which
// need no S, keep working.
// A take's start is the clock that the lift just before a take that waits answers, or the clock
// read just before a take that does not; its grant is the clock its own statement answers after it
// took its lock, the last row's for a statement of several rows. Its wait runs from its start to
// its grant, and its hold starts at its grant, also where a later statement of the batch fails. A
// take whose statement fails - a statement_timeout, a lock_timeout, a cancel the server answers -
// waits from its start to its failure's arrival, and starts no hold. A batched take that answers no
// row answers no clock and observes nothing, as a batched owner try that took no key does. A batched
// take whose part its context cancelled before the take answered reads no answer, since pgx closes
// the connection: it observes no wait, starts no hold and adds no take to the recorder. It counts
// one cancellation for each row of it with an unheld key where the tracer saw its part go out
// (TraceBatchStart); a part the tracer never saw go out - its context ended before it had a
// connection, or it went on a connection without the tracer's mark - counts nothing, since nothing
// shows that its take waited. A batched take behind a statement of its part that failed never ran,
// and records nothing.
//
// On a traced connection, a transaction-scope take skips each key whose transaction lock the
// connection already holds in the same mode, or exclusive when the take is shared, where a try
// counts as exclusive. A skipped key observes no wait, starts no hold, counts no cancellation and
// is not among the recorder line's takes, although the line's held classes still list the earlier
// hold. Each row of the statement with an unheld key observes one wait, except where a batched
// owner try answers no row, or a select that answers its grants (answersGrants) answers none, which
// observes none (a try that answers false keeps its wait); it starts one hold for its unheld keys
// and adds one take to the recorder line only when the statement succeeded and, for a try, the key
// was granted. A statement whose every key is held writes no recorder line. An exclusive take under
// a shared hold is a new grant, timed, held and recorded.
const (
	waitMetric      = "envoy_dispatch_advisory_lock_wait_seconds"
	holdMetric      = "envoy_dispatch_advisory_lock_hold_seconds"
	cancelledMetric = "envoy_dispatch_advisory_lock_cancelled_total"
	stateKey        = "dispatch.advisory.holds"
)

// buckets are both timers' bounds, in seconds, from 1 ms to an hour, with 20 ms and 50 ms among
// them.
var buckets = []float64{0.001, 0.002, 0.005, 0.01, 0.02, 0.05, 0.1, 0.2, 0.5, 1, 2, 5, 10, 30, 60, 300, 1800, 3600}

type lockMetrics struct {
	wait, hold *metrics.Histogram
	cancelled  *metrics.Counter
}

var activeMetrics atomic.Pointer[lockMetrics]

// Instrument registers the lock timers and the count of cancelled takes. Call it with the server's
// registry before opening its store so that startup takes (including migrations) are timed too.
func Instrument(m *metrics.Registry) {
	activeMetrics.Store(&lockMetrics{
		wait:      m.NewHistogram(waitMetric, "Time to take a Dispatch advisory lock.", buckets),
		hold:      m.NewHistogram(holdMetric, "Time a Dispatch advisory lock was held.", buckets),
		cancelled: m.NewCounter(cancelledMetric, "Batched takes of a Dispatch advisory lock whose batch their context cancelled before they answered."),
	})
}

func observe(h *metrics.Histogram, row *Row, elapsed time.Duration) {
	// The server's clock can step back, and a grant converted from it can fall after the client's end.
	h.Observe(max(elapsed, 0).Seconds(), [2]string{"lock", row.Name})
}

type attemptKey struct{}

// attempt is one statement of a take as it goes out. A take that goes out alone keeps started,
// the client's clock at its send; a batched take keeps sent, its part, and serverStart and
// serverGrant, the server's clock at its start and at its grant.
type attempt struct {
	take                     Take
	metrics                  *lockMetrics
	started                  time.Time
	pollStarted              time.Time
	sent                     *sentPart
	serverStart, serverGrant time.Time
	traced                   bool
	done                     bool
	granted                  bool
	refused                  bool // a try of several keys answered the key it was refused
	ownerGrant               string
	ownerGrants              map[string]struct{}
	site                     string // the take's call site, while the recorder runs
}

func newAttempt(t Take) *attempt {
	a := &attempt{take: t, metrics: activeMetrics.Load()}
	if recording() {
		a.site = callSite()
	}
	return a
}

func (a *attempt) context(ctx context.Context) context.Context {
	if a.metrics != nil {
		a.started = time.Now()
	}
	return context.WithValue(ctx, attemptKey{}, a)
}

// untraced ends the attempt at its answer, where err is its statement's failure, on a connection
// without the tracer's mark, where no tracer ends it.
func (a *attempt) untraced(err error) {
	if !a.traced && a.metrics != nil && (a.sent != nil || !a.started.IsZero()) {
		a.finish(context.Background(), nil, nil, time.Now(), err, false)
	}
}

// abandon ends an attempt whose statement never answered, as one behind a statement of its batch
// that failed: it timed no wait and took nothing, so nothing later may finish it.
func (a *attempt) abandon() {
	a.done = true
}

// cancel ends a batched take whose part its context cancelled before the take answered: pgx closes
// the connection, so neither the take's clock nor its answer arrives, and the take observes no
// wait, starts no hold and adds no take to the recorder. Where the tracer saw the part go out
// (TraceBatchStart marked its takes traced), it counts one cancellation for each row of the take
// with a key that state, the connection's holds, does not hold (Take.unheld). A part the tracer
// never saw go out - its context ended before it had a connection, or it went on a connection
// without the tracer's mark - counts nothing: nothing shows that its take waited.
func (a *attempt) cancel(state *connection) {
	if a.done {
		return
	}
	a.done = true
	if a.metrics == nil || !a.traced {
		return
	}
	var counted uint8
	for idx, id := range a.take.unheld(state) {
		if counted&(1<<idx) == 0 {
			a.metrics.cancelled.Inc([2]string{"lock", id.row.Name})
			counted |= 1 << idx
		}
	}
}

// rows wraps rows, those of the take's own statement, where the registry reads them (takeRows): a
// batched take's, whose clock it reads; a timed take's on a connection without the tracer's mark,
// whose end ends it (attempt.untraced); and a traced try's, whose answer tells the tracker whether
// it took its key.
func (a *attempt) rows(rows pgx.Rows) pgx.Rows {
	if a.sent != nil || (!a.traced && a.metrics != nil) || (a.traced && a.take.statement.Mode == Tried) {
		return &takeRows{Rows: rows, a: a}
	}
	return rows
}

// members yields the Go identities for the keys this statement names. We use the exact input
// (not a client-computed PostgreSQL hash) to recognize re-takes; different inputs that collide
// in the database remain different entities here. Owner rows share a statement but not a label.
func (t *Take) members(yield func(int, lockID) bool) {
	if t.keys == nil && !t.owners {
		yield(0, lockID{row: t.row, key: t.key})
		return
	}
	for _, key := range t.keys {
		idx, row := 0, t.row
		if t.owners {
			row = ownerOf(key)
			switch row {
			case &OwnerArtifact:
				idx = 1
			case &OwnerProject:
				idx = 2
			}
		}
		if !yield(idx, lockID{row: row, key: key}) {
			return
		}
	}
}

// unheld yields the members of the take (members) that the skip rule (the const block) does not
// skip, each in the mode its hold is kept in, a try's as exclusive: on a traced connection, whose
// holds state keeps, a transaction-scope key the connection already holds in that mode, or
// exclusive when the take is shared, is skipped. A nil state skips nothing.
func (t *Take) unheld(state *connection) func(yield func(int, lockID) bool) {
	mode := t.statement.Mode
	if mode == Tried {
		mode = Exclusive
	}
	return func(yield func(int, lockID) bool) {
		for idx, id := range t.members {
			id.mode = mode
			if state != nil && t.statement.Scope == Transaction && state.holdsTransaction(id) {
				continue
			}
			if !yield(idx, id) {
				return
			}
		}
	}
}

// finish ends the attempt at its statement's answer, at, where err is the statement's failure,
// while the connection still belongs to this operation. A batched take whose part its context
// ended is cancelled (cancel). The order recorder sees the held rows here before any new grant
// enters the tracker; the call site it names was captured in newAttempt (which runs at a direct
// take or at queue time).
func (a *attempt) finish(ctx context.Context, conn *pgx.Conn, state *connection, at time.Time, err error, inBatch bool) {
	if a.sent != nil && a.sent.ended(err) {
		a.cancel(state)
		return
	}
	if a.done {
		return
	}
	a.done = true
	ok := err == nil
	t := &a.take
	if !a.pollStarted.IsZero() && !a.granted {
		return
	}
	// waitStart is when the take's wait began, and waitEnd when it ended: at its grant, where its
	// hold starts, or at its failure's arrival. timers is nil where nothing is timed: where the
	// registry is not instrumented, or a batched take's part has no S (sentPart.readS).
	waitStart, waitEnd, timers := a.started, at, a.metrics
	if !a.pollStarted.IsZero() {
		waitStart = a.pollStarted
	}
	if p := a.sent; p != nil {
		if a.serverStart.IsZero() || p.t0.IsZero() || (ok && a.serverGrant.IsZero()) {
			return
		}
		if p.at.IsZero() {
			timers = nil
		} else {
			waitStart = p.client(a.serverStart)
			if ok {
				waitEnd = p.client(a.serverGrant)
			}
		}
	}
	var waits uint8
	var holds [3]*hold
	rec := state != nil && recording()
	var held, takes []Taken
	if rec {
		held = state.heldClasses()
	}
	for idx, id := range t.unheld(state) {
		row, key := id.row, id.key
		if timers != nil && waits&(1<<idx) == 0 {
			observe(timers.wait, row, waitEnd.Sub(waitStart))
			waits |= 1 << idx
		}
		if state == nil || !ok || !a.hasGrant(key) {
			continue
		}
		if holds[idx] == nil {
			h := &hold{row: row, started: waitEnd}
			if timers != nil {
				h.metric = timers.hold
			}
			if rec {
				h.class, h.site = classOf(ctx, row, key), a.site
				takes = append(takes, Taken{h.class, h.site})
			}
			holds[idx] = h
		}
		h := holds[idx]
		switch {
		case t.statement.Scope == Session:
			state.addSession(conn, id, h)
		case inBatch || conn.PgConn().TxStatus() != 'I':
			if state.tx == nil {
				state.tx = make(map[lockID]txHold)
			}
			state.tx[id] = txHold{h, len(state.savepoints)}
		default:
			// ReadyForQuery says the statement's implicit transaction has already ended.
			h.end(at)
		}
	}
	if len(takes) != 0 {
		write(Record{Takes: takes, Held: held, Tried: t.statement.Mode == Tried})
	}
}

func (a *attempt) hasGrant(key string) bool {
	if a.take.statement.Mode != Tried || a.take.answersGrants {
		return true
	}
	if a.take.firstRefused {
		return !a.refused
	}
	if !a.take.owners {
		return a.granted
	}
	if a.ownerGrants == nil {
		return a.ownerGrant == key
	}
	_, ok := a.ownerGrants[key]
	return ok
}

type lockID struct {
	row  *Row
	key  string
	mode Mode
}

type hold struct {
	row     *Row
	started time.Time
	metric  *metrics.Histogram
	ended   atomic.Bool // the test-hook connection's cleanup can end it from another goroutine
	// class and site are the lock-order recorder's (Taken), set only while it runs.
	class, site string
}

func (h *hold) end(at time.Time) {
	if h.metric != nil && h.ended.CompareAndSwap(false, true) {
		observe(h.metric, h.row, at.Sub(h.started))
	}
}

type txHold struct {
	*hold
	depth int
}

type sessionHold struct {
	*hold
	count int
}

type connection struct {
	tx         map[lockID]txHold
	session    map[lockID]sessionHold
	savepoints []string
	querySQL   string
	batch      *pgx.Batch
	batchIndex int
}

func (s *connection) holdsTransaction(id lockID) bool {
	_, held := s.tx[id]
	if !held && id.mode == Shared {
		id.mode = Exclusive
		_, held = s.tx[id]
	}
	return held
}

func (s *connection) addSession(conn *pgx.Conn, id lockID, h *hold) {
	if s.session == nil {
		s.session = make(map[lockID]sessionHold)
	}
	old := s.session[id]
	if old.count == 0 {
		old.hold = h
		if id.row == &TestHook && h.metric != nil {
			// pglisten owns the listener after dial. pgx closes CleanupDone even when the
			// socket fails and no caller has a chance to report a close explicitly.
			done := conn.PgConn().CleanupDone()
			go func() { <-done; h.end(time.Now()) }()
		}
	}
	old.count++
	s.session[id] = old
}

func (s *connection) unlock(u Unlock, at time.Time) {
	id := lockID{row: u.row, key: u.key, mode: Exclusive}
	old, ok := s.session[id]
	if !ok {
		return
	}
	old.count--
	if old.count == 0 {
		old.end(at)
		delete(s.session, id)
	} else {
		s.session[id] = old
	}
}

func (s *connection) endTx(at time.Time) {
	for _, h := range s.tx {
		h.end(at)
	}
	clear(s.tx)
	clear(s.savepoints)
	s.savepoints = s.savepoints[:0]
}

func (s *connection) close(at time.Time) {
	s.endTx(at)
	for _, h := range s.session {
		h.end(at)
	}
	clear(s.session)
}

// ReportClosed ends the holds of a connection the caller just closed, including one discarded
// because its unlock failed. Call while still owning the connection, before returning it to any
// pool. Calling it after pgx has already closed the connection is safe.
func ReportClosed(conn *pgx.Conn) {
	if s, _ := conn.PgConn().CustomData()[stateKey].(*connection); s != nil {
		s.close(time.Now())
	}
}

// The command tag identifies transaction control without parsing ordinary statements. A batch's
// TxStatus is the last ReadyForQuery, which can predate the entire batch; use command tags in
// result order and reconcile the status once the batch has drained.
func (s *connection) command(sql, tag string) {
	switch tag {
	case "SAVEPOINT":
		_, name := control(sql)
		s.savepoints = append(s.savepoints, name)
	case "COMMIT":
		s.endTransaction()
	case "ROLLBACK", "RELEASE":
		to, name := control(sql)
		if tag == "ROLLBACK" && !to {
			s.endTransaction()
			return
		}
		var at time.Time
		if tag == "ROLLBACK" && len(s.tx) != 0 {
			at = time.Now()
		}
		for i := len(s.savepoints) - 1; i >= 0; i-- {
			if s.savepoints[i] != name {
				continue
			}
			for key, h := range s.tx {
				if h.depth <= i {
					continue
				}
				if tag == "ROLLBACK" {
					h.end(at)
					delete(s.tx, key)
				} else {
					h.depth = i
					s.tx[key] = h
				}
			}
			if tag == "ROLLBACK" {
				i++
			} // the rolled-back savepoint remains available
			clear(s.savepoints[i:])
			s.savepoints = s.savepoints[:i]
			break
		}
	}
}

func (s *connection) endTransaction() {
	var at time.Time
	if len(s.tx) != 0 {
		at = time.Now()
	}
	s.endTx(at)
}

func control(sql string) (rollbackTo bool, name string) {
	var word string
	word, sql, _ = nextControlWord(sql)
	switch word {
	case "rollback":
		word, sql, _ = nextControlWord(sql)
		if word == "work" || word == "transaction" {
			word, sql, _ = nextControlWord(sql)
		}
		if word != "to" {
			return false, ""
		}
		rollbackTo = true
		fallthrough
	case "release":
		word, rest, quoted := nextControlWord(sql)
		if !quoted && word == "savepoint" {
			word, _, _ = nextControlWord(rest)
		}
		return rollbackTo, word
	case "savepoint":
		word, _, _ := nextControlWord(sql)
		return false, word
	}
	return false, ""
}

func nextControlWord(sql string) (word, rest string, quoted bool) {
	for {
		sql = strings.TrimLeft(sql, " \t\r\n\f\v")
		switch {
		case strings.HasPrefix(sql, "--"):
			i := strings.IndexAny(sql, "\r\n")
			if i < 0 {
				return "", "", false
			}
			sql = sql[i:]
		case strings.HasPrefix(sql, "/*"):
			sql = afterBlockComment(sql)
		default:
			if strings.HasPrefix(sql, `"`) {
				for i := 1; i < len(sql); i++ {
					if sql[i] != '"' {
						continue
					}
					if i+1 < len(sql) && sql[i+1] == '"' {
						i++
						continue
					}
					return strings.ReplaceAll(sql[1:i], `""`, `"`), sql[i+1:], true
				}
				return "", "", false
			}
			i := strings.IndexAny(sql, " \t\r\n\f\v;/*-")
			if i < 0 {
				return strings.ToLower(sql), "", false
			}
			return strings.ToLower(sql[:i]), sql[i:], false
		}
	}
}

func afterBlockComment(sql string) string {
	for i, depth := 2, 1; i+1 < len(sql); i++ {
		switch sql[i : i+2] {
		case "/*":
			depth++
			i++
		case "*/":
			depth--
			if depth == 0 {
				return sql[i+2:]
			}
			i++
		}
	}
	return ""
}

// TracePool installs TraceConn on every connection of config's pool, and ReportClosed as its
// BeforeClose, so a connection the pool destroys in the middle of a transaction ends its holds:
// pgx closes a connection whose rollback or commit failed, no tracer callback runs after that, and
// pgxpool calls BeforeClose for every connection it destroys.
func TracePool(config *pgxpool.Config) {
	TraceConn(config.ConnConfig)
	config.BeforeClose = ReportClosed
}

// TraceConn installs the registry's tracer and write clock together on every connection config
// opens. The tracer tracks holds through transaction and savepoint boundaries; the clock captures
// each batched part's first execution write (sentPart). Frontend captures start above TLS; direct
// pgconn.ExecBatch captures start at the first transport write that can carry T0 (writeClock). The
// opening T0 query's rewriter arms each part's capture even without the tracer, without recording
// a substitute time.
// Install it on every Dispatch connection configuration, a pool's through TracePool:
// store.PoolConfig uses TracePool, while store.ConnConfig and store.Connect call TraceConn.
// It preserves the config's dial and AfterNetConnect, calling each first, and builds each frontend
// with its existing BuildFrontend. A later AfterNetConnect that hides the carrier, a dial that
// wraps it beneath TLS, or a replacement BuildFrontend can lose the clock while keeping the tracer:
// batched parts then log an error and are not timed (sentPart.readS).
func TraceConn(config *pgx.ConnConfig) {
	config.Tracer = tracer{}
	installWriteClock(config)
}

type tracer struct{}

func tracked(conn *pgx.Conn) *connection {
	data := conn.PgConn().CustomData()
	s, _ := data[stateKey].(*connection)
	if s == nil {
		s = &connection{}
		data[stateKey] = s
	}
	return s
}

func (tracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	tracked(conn).querySQL = data.SQL
	if a, _ := ctx.Value(attemptKey{}).(*attempt); a != nil && a.take.statement.sql == data.SQL {
		a.traced = true
		if a.metrics != nil {
			a.started = time.Now()
		}
	}
	return ctx
}

func (tracer) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	s := tracked(conn)
	if a, _ := ctx.Value(attemptKey{}).(*attempt); a != nil && a.take.statement.sql == s.querySQL {
		a.finish(ctx, conn, s, time.Now(), data.Err, false)
	}
	if data.Err == nil {
		s.command(s.querySQL, data.CommandTag.String())
		if len(s.session) != 0 {
			if result, ok := ctx.Value(unlockKey{}).(unlockResult); ok && s.querySQL == result.unlock.row.unlockSQL && *result.freed {
				s.unlock(result.unlock, time.Now())
			}
		}
	}
	s.querySQL = ""
	s.reconcile(conn)
}

// TraceBatchStart marks the takes of a part that Batch.Send sent as traced, and starts the
// connection's reading of the part's queries (TraceBatchQuery). It sets no S: pgx calls it before
// deallocation and preparation. The opening T0 query's rewriter later arms this part's write
// capture; the part reads S from that capture at its first answer (sentPart.readS).
func (tracer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	s := tracked(conn)
	if p, _ := ctx.Value(batchKey{}).(*sentPart); p != nil {
		s.batch = data.Batch
		s.batchIndex = 0
		for _, a := range p.attempts {
			a.traced = true
		}
	}
	return ctx
}

func (tracer) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	s := tracked(conn)
	if s.batch != nil && s.batchIndex < s.batch.Len() {
		q := s.batch.QueuedQueries[s.batchIndex]
		s.batchIndex++
		if a := ctx.Value(batchKey{}).(*sentPart).takes[q]; a != nil {
			a.finish(ctx, conn, s, time.Now(), data.Err, true)
		}
	}
	if data.Err == nil {
		s.command(data.SQL, data.CommandTag.String())
	}
}

func (tracer) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	s := tracked(conn)
	if p, _ := ctx.Value(batchKey{}).(*sentPart); p != nil && s.batch != nil {
		// A take that has not answered by the part's end never will: a statement before it failed,
		// or the part's context ended. Its end reads the holds of the connection before reconcile
		// ends them.
		p.end(s, data.Err)
	}
	s.batch = nil
	s.reconcile(conn)
}

func (s *connection) reconcile(conn *pgx.Conn) {
	if conn.IsClosed() {
		s.close(time.Now())
	} else if conn.PgConn().TxStatus() == 'I' && (len(s.tx) != 0 || len(s.savepoints) != 0) {
		s.endTransaction()
	}
}
