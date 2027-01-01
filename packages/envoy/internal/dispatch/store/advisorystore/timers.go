package advisorystore

import (
	"context"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/internal/metrics"
)

// The timers of each lock that the server's Go code takes, in this process, each labelled lock by
// the lock's row name alone (observe): waitMetric is the time of the lock statement; holdMetric
// runs from the grant to the end of its transaction, to the rollback of the savepoint it was taken
// under, to the unlock of a session lock, or to the close of its connection.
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
// registry before opening its store so that startup takes are timed too.
func Instrument(m *metrics.Registry) {
	activeMetrics.Store(&lockMetrics{
		wait:      m.NewHistogram(waitMetric, "Time to take a Dispatch advisory lock.", buckets),
		hold:      m.NewHistogram(holdMetric, "Time a Dispatch advisory lock was held.", buckets),
		cancelled: m.NewCounter(cancelledMetric, "Batched takes of a Dispatch advisory lock whose batch their context cancelled before they answered."),
	})
}

func observe(h *metrics.Histogram, row *Row, elapsed time.Duration) {
	h.Observe(max(elapsed, 0).Seconds(), [2]string{"lock", row.Name})
}

type attemptKey struct{}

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
	refused                  bool
	keys                     *KeyAnswer
	rankGrants               []string
	ownerGrant               string
	ownerGrants              map[string]struct{}
	site                     string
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

func (a *attempt) untraced(err error) {
	if !a.traced && a.metrics != nil && (a.sent != nil || !a.started.IsZero()) {
		a.finish(context.Background(), nil, nil, time.Now(), err, false)
	}
}

func (a *attempt) abandon() {
	a.done = true
}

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

func (a *attempt) rows(rows pgx.Rows) pgx.Rows {
	if a.sent != nil || a.take.firstRefused || (!a.traced && a.metrics != nil) || (a.traced && a.take.statement.Mode == Tried) {
		return &takeRows{Rows: rows, a: a}
	}
	return rows
}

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

func (t *Take) unheld(state *connection) func(yield func(int, lockID) bool) {
	mode := t.statement.Mode
	if mode == Tried {
		mode = Exclusive
	}
	return func(yield func(int, lockID) bool) {
		place := 0
		for idx, id := range t.members {
			id.mode = mode
			if t.modes != nil {
				id.mode = t.modes[place]
			}
			place++
			if state != nil && t.statement.Scope == Transaction && state.holdsTransaction(id) {
				continue
			}
			if !yield(idx, id) {
				return
			}
		}
	}
}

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
			h.end(at)
		}
	}
	if len(takes) != 0 {
		write(Record{Takes: takes, Held: held, Tried: t.statement.Mode == Tried})
	}
}

func (a *attempt) hasGrant(key string) bool {
	if a.keys != nil {
		return a.keys.grants(key)
	}
	if a.take.statement.Mode != Tried || a.take.answersGrants {
		return true
	}
	if a.take.firstRefused {
		return !a.refused || slices.Contains(a.rankGrants, key)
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

// Granted notes takes that a statement of the caller's own took on conn, in its transaction, and that
// the caller first asked for at asked. Each is timed, held and recorded as a take that the registry
// sends. The queue of the store's turns takes several kinds of locks through statements of its own.
func Granted(ctx context.Context, conn *pgx.Conn, asked time.Time, takes ...Take) {
	state, _ := conn.PgConn().CustomData()[stateKey].(*connection)
	at := time.Now()
	for _, take := range takes {
		a := newAttempt(take)
		a.started = asked
		a.finish(ctx, conn, state, at, nil, true)
	}
}

type lockID struct {
	row  *Row
	key  string
	mode Mode
}

type hold struct {
	row         *Row
	started     time.Time
	metric      *metrics.Histogram
	ended       atomic.Bool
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
	open       []*sentPart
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
	for _, p := range s.open {
		for _, a := range p.attempts {
			a.abandon()
		}
	}
	clear(s.open)
	s.open = s.open[:0]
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
			}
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
// Install it on every connection configuration on which Dispatch takes a registry lock, a pool's
// through TracePool: on a connection without the tracer a take starts no hold and adds no take to
// the lock-order recorder, and without the clock a batched part logs an error and is not timed.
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

// TraceBatchStart starts the connection's count of the batch's traced answers (TraceBatchQuery),
// whose next statement RefreshLiftedPrepares takes for the one a 0A000 answers while no query is
// open on the connection, and marks the takes of a part that Batch.Send sent as traced, and each
// statement over keys of the part's batch, those of its later parts included. It sets no
// S: pgx calls it before deallocation and preparation. The opening T0 query's rewriter later arms
// this part's write capture; the part reads S from that capture at its first answer
// (sentPart.readS).
func (tracer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	s := tracked(conn)
	s.batch, s.batchIndex = data.Batch, 0
	if p, _ := ctx.Value(batchKey{}).(*sentPart); p != nil {
		for _, a := range p.attempts {
			a.traced = true
		}
		for _, k := range p.keys {
			k.attempt.traced = true
		}
	}
	return ctx
}

// TraceBatchQuery times and records each take of a part that Batch.Send sent as pgx reads it
// (attempt.finish). A take that is the first statement of its pgx batch, which pgx answers no
// complete result but a failure that is not the server's, a fatal one of the server's, or one that
// closed the connection, holds nothing: pgx did not send that pgx batch, or the connection broke or
// ended, or the part's context ended, before the take answered. It observes no wait and starts no
// hold, and counts as cancelled where the part's context ended (attempt.cancel), as a statement
// over keys first in its pgx batch does (Batch.QueueKeys). A take that fails on the server, not
// fatally, with its connection left open keeps its own failure and its wait.
func (tracer) TraceBatchQuery(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchQueryData) {
	s := tracked(conn)
	if s.batch != nil && s.batchIndex < s.batch.Len() {
		q, first := s.batch.QueuedQueries[s.batchIndex], s.batchIndex == 0
		s.batchIndex++
		if p, _ := ctx.Value(batchKey{}).(*sentPart); p != nil {
			if a := p.openTake(q.SQL); a != nil {
				if first && data.CommandTag.String() == "" && p.heldNothing(conn, data.Err) {
					p.unrun(a, s, data.Err)
				} else {
					a.finish(ctx, conn, s, time.Now(), data.Err, true)
				}
			}
		}
	}
	if data.Err == nil {
		s.command(data.SQL, data.CommandTag.String())
	}
}

// TraceBatchEnd ends one pgx batch of a part that Batch.Send sent. Where the part's context ended
// the batch, each take of the part that has not answered is cancelled (attempt.cancel). Otherwise
// a take whose statement has not run stays open on the connection, for a later pgx batch of the
// same transaction that runs it to time and record it, as a sender that keeps Batch.Send's rule
// and sends the part as several pgx batches does. The close of the part's results abandons each
// take still open, and so does the end of its connection (connection.endTx). Where the part's
// context ended the batch, each statement over keys of the part's batch (QueueKeys) that has not
// answered is cancelled too, in this part or a later one.
func (tracer) TraceBatchEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchEndData) {
	s := tracked(conn)
	if p, _ := ctx.Value(batchKey{}).(*sentPart); p != nil && s.batch != nil {
		p.end(s, data.Err)
	}
	s.batch = nil
	s.reconcile(conn)
}

func (s *connection) reconcile(conn *pgx.Conn) {
	if conn.IsClosed() {
		s.close(time.Now())
	} else if conn.PgConn().TxStatus() == 'I' && (len(s.tx) != 0 || len(s.savepoints) != 0 || len(s.open) != 0) {
		s.endTransaction()
	}
}
