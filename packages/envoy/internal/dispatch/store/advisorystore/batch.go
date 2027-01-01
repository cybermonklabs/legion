package advisorystore

import (
	"context"
	"errors"
	"log/slog"
	"net"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgtype"
)

type BatchSender interface {
	SendBatch(context.Context, *pgx.Batch) pgx.BatchResults
}

type batchKey struct{}

// Batch tracks only the advisory items of a pgx.Batch. Its zero value is ready to use. Queue
// lock takes beside the caller's other statements, then send through Batch.Send. For a write
// batch that already owns its queue and callbacks, track each advisory item with Track. The
// queued query keeps its args; metadata travels separately in the context. A statement over keys
// of several takes (QueueKeys) is an advisory item of the batch too.
type Batch struct {
	takes map[*pgx.QueuedQuery]*attempt
	keys  map[*pgx.QueuedQuery]*KeyAnswer
}

// Queue adds one take, which Track gives its timed statement (timedStatement). Close normally
// reads the result; use the returned item if consuming that result manually, which a part that
// holds a statement over keys refuses (Send). In particular, read a multi-owner result through
// QueuedTake.Query.
func (b *Batch) Queue(batch *pgx.Batch, t Take) QueuedTake {
	return b.Track(batch.Queue(t.statement.sql, t.args...), t)
}

// Track ties a take to a query already queued, preserving its existing callback. Its args must be
// those of the take, and its SQL the take's (SQL): Track gives it the take's timed statement
// (timedStatement), which a try's SQL is not. Install the caller's callback before calling Track.
// The callback reads the take's own result alone, through results whose first read the registry
// answers (takeResults): the registry reads the take's clock, and a try's answer, off the result
// and hands the callback the statement's own command tag, rows or row, so a granted try keeps its
// hold and its recorder take whichever of them the callback reads. Close reads the answers of the
// statements Send adds around the take. A take that a statement of the caller's embeds (Embed) goes
// out alone, never in a batch.
func (b *Batch) Track(q *pgx.QueuedQuery, t Take) QueuedTake {
	if t.embedded {
		panic("advisorystore: an embedded take of " + t.row.Name + " goes out alone, never in a batch")
	}
	if t.firstRefused {
		panic("advisorystore: a try of several " + t.row.Name + " keys goes out alone, never in a batch")
	}
	if b.takes == nil {
		b.takes = make(map[*pgx.QueuedQuery]*attempt)
	}
	q.SQL = t.timedSQL()
	a := newAttempt(t)
	b.takes[q] = a
	item := QueuedTake{a}
	fn := q.Fn
	q.Fn = func(results pgx.BatchResults) error {
		a.sent.called()
		var err error
		switch {
		case fn != nil && !a.sent.failing():
			err = fn(&takeResults{BatchResults: results, item: item})
		case t.statement.Mode == Tried && !t.owners:
			_, err = item.try(results)
		default:
			_, err = item.exec(results)
		}
		return a.sent.read(a, err)
	}
	return item
}

// Send sends one batch, or one part of a write batch, without changing the order of its
// statements, and times each take of the part on the server's clock: pgx writes the part as one
// pipeline, after any round trip of its own that prepares a statement its connection has not
// cached, and Postgres sends the answers of its statements only at its end, so no client clock can
// time one statement of it. A part that holds a take starts with the server's clock (clockSQL), the
// part's T0, against S, the client's clock at the start of the write carrying the part's T0
// (sentPart). Each take that waits (Take.waits) goes out between the statements around its wait,
// which Send adds before and after the take's own query (lockwait.go), whose lift answers the
// server's clock as the take starts (liftWithClock), and whose save has pgx prepare all of them
// under the lift before it sends the part (liftedPrepare); a take that does not wait goes out
// behind the server's clock alone. The take's own statement answers the clock at its grant
// (timedStatement). The takes of another part of the same write batch are another send's. Each
// statement over keys goes out right behind a probe of the registry's own, the part's clock
// statement (clockSQL) in a part with takes and a select of 1 elsewhere, whose answer tells whether
// Postgres ran the statement where both go out in one pgx batch (Batch.QueueKeys). A part with no
// take and no statement over keys goes out as it is, except that while the batch holds a statement
// over keys, the context of each part's send carries them all, so a part whose context ends counts
// as cancelled each of them that has not answered, those of a later part included (TraceBatchEnd).
// Batch.Send's rule for its sender: the sender sends a part on one transaction, under the context
// that Batch.Send hands it, as one pgx batch or as several, which together hold the part's queued
// queries, or copies of them, in their order, and nothing else; it runs nothing else on the
// transaction between the pgx batches of the part; and it sends no pgx batch of the part after one
// failed, that is, after pgx's Close of one answered an error, so that the results it returns
// answer that failure on Close. A copy serves as its query: a take is known by its timed text
// (openTake), and a statement over keys and its probe by their callbacks and the statement's
// rewriter. To a sender that keeps the rule the registry answers exactly: a take whose statement a
// later pgx batch runs is timed and recorded there as in one pgx batch, against the part's T0,
// which the first pgx batch carried, except that one that is the first statement of its pgx batch
// and that a fatal failure of the server's ends while it waits observes no wait (TraceBatchQuery);
// a take whose statement has not run when the returned results close, or when its connection ends
// before that, is not (TraceBatchEnd); and a statement over keys answers by its own pgx batch
// (Batch.QueueKeys). Any other sender, such as one that sends a pgx batch of a part after one
// failed, adds or reorders statements, runs other statements on the transaction between the pgx
// batches of a part, sends under another context, or sends across the end of the transaction, gets
// no exact answer from the registry, and rolls the transaction back on any failure.
// Close the returned results as usual. Close alone reads the results of a part that holds a
// statement over keys: their Exec, Query and QueryRow, and the readers of a QueuedTake given them,
// read nothing and answer an error.
// Before the last take or statement over keys, Send wraps the caller's callbacks
// (sentPart.callback): it retains their first error, skips their later callbacks, closes the rows a
// callback opened through Query and left open, and lets pgx keep reading. Close answers that error.
// If the callback read its result cleanly before returning its own error, such as pgx.ErrNoRows,
// later takes and statements over keys are still read and timed and their holds last to the
// transaction's end.
// For a granted scalar try after a failed callback, reading depends on how the callback used
// its result and on the query mode. With QueryExecModeExec, QueryExecModeSimpleProtocol or
// QueryExecModeCacheStatement, returning without calling a BatchResults reader leaves the
// try timed; a QueryRow callback that returns without Scan leaves it untimed. A Scan error
// decoding text into an int leaves the try timed in Exec and SimpleProtocol, but untimed
// in CacheStatement.
func (b *Batch) Send(ctx context.Context, sender BatchSender, batch *pgx.Batch) pgx.BatchResults {
	if len(b.takes) == 0 && len(b.keys) == 0 {
		return sender.SendBatch(ctx, batch)
	}
	takes, waits, added, callbacks, held := 0, 0, 0, 0, 0
	var last *attempt
	for _, q := range batch.QueuedQueries {
		if k := b.keys[q]; k != nil {
			last, held = &k.attempt, callbacks
			added++
			continue
		}
		a := b.takes[q]
		if a == nil {
			if q.Fn != nil {
				callbacks++
			}
			continue
		}
		takes++
		last, held = a, callbacks
		if a.take.waits() {
			waits++
			added += 3
		} else {
			added++
		}
	}
	if takes == 0 && len(b.keys) == 0 {
		return sender.SendBatch(ctx, batch)
	}
	if takes != 0 {
		added++
	}
	p := &sentPart{ctx: ctx, takes: b.takes, keys: b.keys, last: last, timed: takes != 0, attempts: make([]*attempt, 0, takes), prepares: make([]liftedPrepare, waits)}
	batch.QueuedQueries = p.queue(batch.QueuedQueries, added+held, held)
	return &partResults{BatchResults: sender.SendBatch(context.WithValue(ctx, batchKey{}, p), batch), part: p}
}

type sentPart struct {
	ctx      context.Context
	takes    map[*pgx.QueuedQuery]*attempt
	keys     map[*pgx.QueuedQuery]*KeyAnswer
	attempts []*attempt
	answers  []*KeyAnswer
	last     *attempt
	timed    bool
	prepares []liftedPrepare
	at       time.Time
	t0       time.Time
	t0Read   bool
	arm      clockArm
	clockArg [1]any
	failed   error
	calls    int
	opened   openedRows
	open     bool
}

func (p *sentPart) client(server time.Time) time.Time { return p.at.Add(server.Sub(p.t0)) }

func (p *sentPart) queue(queued []*pgx.QueuedQuery, added, callbacks int) []*pgx.QueuedQuery {
	sent := make([]*pgx.QueuedQuery, 0, len(queued)+added-callbacks)
	extra := make([]pgx.QueuedQuery, added)
	if p.timed {
		p.clockArg[0] = &p.arm
		extra[0] = pgx.QueuedQuery{SQL: clockSQL, Arguments: p.clockArg[:], Fn: p.t0Callback}
		sent = append(sent, &extra[0])
		extra = extra[1:]
	}
	for _, q := range queued {
		if k := p.keys[q]; k != nil {
			k.part = p
			p.answers = append(p.answers, k)
			extra[0] = pgx.QueuedQuery{SQL: keyProbeSQL, Fn: k.probe}
			if p.timed {
				extra[0].SQL = clockSQL
			}
			sent = append(sent, &extra[0], q)
			extra = extra[1:]
			continue
		}
		a := p.takes[q]
		switch {
		case a == nil:
			if callbacks == 0 || q.Fn == nil {
				sent = append(sent, q)
				continue
			}
			callbacks--
			extra[0] = *q
			extra[0].Fn = p.callback(q.Fn)
			sent = append(sent, &extra[0])
			extra = extra[1:]
			continue
		case a.take.waits():
			extra[0].SQL = SaveStatementTimeout
			extra[1] = pgx.QueuedQuery{SQL: liftWithClock, Fn: a.liftCallback}
			extra[2].SQL = RestoreStatementTimeout
			sent = append(sent, &extra[0], &extra[1], q, &extra[2])
			p.prepares[0].arm(sent[len(sent)-4:])
			p.prepares = p.prepares[1:]
			extra = extra[3:]
		default:
			extra[0] = pgx.QueuedQuery{SQL: clockSQL, Fn: a.startCallback}
			sent = append(sent, &extra[0], q)
			extra = extra[1:]
		}
		a.sent = p
		p.attempts = append(p.attempts, a)
	}
	return sent
}

func (p *sentPart) callback(fn func(pgx.BatchResults) error) func(pgx.BatchResults) error {
	return func(results pgx.BatchResults) error {
		p.called()
		if p.failed != nil {
			_, err := results.Exec()
			return err
		}
		p.opened = openedRows{BatchResults: results}
		p.fail(fn(&p.opened))
		if p.opened.rows != nil {
			p.opened.rows.Close()
		}
		p.opened = openedRows{}
		return nil
	}
}

type openedRows struct {
	pgx.BatchResults
	rows pgx.Rows
}

func (r *openedRows) Query() (pgx.Rows, error) {
	rows, err := r.BatchResults.Query()
	r.rows = rows
	return rows, err
}

func (p *sentPart) fail(err error) {
	if p.failed == nil {
		p.failed = err
	}
}

func (p *sentPart) failing() bool { return p != nil && p.failed != nil }

func (p *sentPart) called() {
	if p != nil {
		p.calls++
	}
}

func (p *sentPart) read(a *attempt, err error) error {
	if p == nil {
		return err
	}
	p.fail(err)
	if a == p.last {
		return p.failed
	}
	return nil
}

// openTake is the first take of the part that has not run and whose timed statement is sql, nil
// for a statement that is no take's.
func (p *sentPart) openTake(sql string) *attempt {
	for _, a := range p.attempts {
		if !a.done && a.take.timedSQL() == sql {
			return a
		}
	}
	return nil
}

type clockArm struct {
	conn  *pgx.Conn
	clock *writeClock
	id    uint64
}

// RewriteQuery leaves the opening T0 statement unchanged and arms this part's write clock. pgx
// calls a batch query's rewriter after deallocating invalidated statements, before preparation
// and execution, even on connections without the registry's tracer.
func (c *clockArm) RewriteQuery(_ context.Context, conn *pgx.Conn, sql string, args []any) (string, []any, error) {
	c.conn = conn
	if c.clock = writeClockOf(conn.PgConn().Conn()); c.clock != nil {
		c.id = c.clock.armFor(conn)
	}
	return sql, args, nil
}

func (p *sentPart) releaseClock() {
	if p.arm.clock != nil {
		p.arm.clock.owner.CompareAndSwap(p.arm.id, 0)
		p.arm.clock = nil
	}
}

func (p *sentPart) t0Callback(results pgx.BatchResults) error {
	p.called()
	return p.readT0(results)
}

func (p *sentPart) readT0(results pgx.BatchResults) error {
	p.t0Read = true
	rows, err := results.Query()
	if err != nil {
		return err
	}
	var final net.Conn
	if conn := rows.Conn(); conn != nil {
		final = conn.PgConn().Conn()
	}
	if err = scanRow(rows, &p.t0); err != nil {
		return err
	}
	p.readS(final)
	return nil
}

func (p *sentPart) readS(final net.Conn) {
	defer p.releaseClock()
	if p.arm.clock != nil && writeClockOf(final) == p.arm.clock {
		if p.at = p.arm.clock.firstWrite(p.arm.id); !p.at.IsZero() {
			return
		}
	}
	locks := make([]string, 0, len(p.attempts)+len(p.answers))
	for _, a := range p.attempts {
		locks = append(locks, a.take.row.Name)
	}
	for _, k := range p.answers {
		locks = append(locks, k.statement.row.Name)
	}
	noWriteClock(locks)
}

func noWriteClock(locks []string) {
	slog.Error("advisorystore: a batch's connection has no write clock (TraceConn), so its takes observe no wait and no hold", "locks", locks)
}

func (p *sentPart) end(state *connection, err error) {
	p.releaseClock()
	if p.ended(err) {
		for _, a := range p.attempts {
			a.cancel(state)
		}
		for _, k := range p.keys {
			k.attempt.cancel(state)
		}
		return
	}
	if p.open {
		return
	}
	for _, a := range p.attempts {
		if !a.done {
			p.open = true
			state.open = append(state.open, p)
			return
		}
	}
}

func (p *sentPart) ended(err error) bool {
	ended := p.ctx.Err()
	return ended != nil && errors.Is(err, ended)
}

func (p *sentPart) unrun(a *attempt, state *connection, err error) {
	if p.ended(err) {
		a.cancel(state)
		return
	}
	a.abandon()
}

func (p *sentPart) unsent(a *attempt, conn *pgx.Conn, state *connection, err error) bool {
	if p == nil || err == nil {
		return false
	}
	var server *pgconn.PgError
	if errors.As(err, &server) && !connectionFatal(server) && !conn.IsClosed() {
		return false
	}
	p.unrun(a, state, err)
	return true
}

func connectionFatal(err *pgconn.PgError) bool {
	severity := err.SeverityUnlocalized
	if severity == "" {
		severity = err.Severity
	}
	return severity == "FATAL" || severity == "PANIC"
}

type partResults struct {
	pgx.BatchResults
	part *sentPart
}

var errKeysReadByClose = errors.New("advisorystore: the results of a part that holds a statement over keys are read only by Close")

func (r *partResults) handRead() error {
	if len(r.part.answers) > 0 {
		return errKeysReadByClose
	}
	if r.part.t0Read || !r.part.timed {
		return nil
	}
	return r.part.readT0(r.BatchResults)
}

func (r *partResults) Exec() (pgconn.CommandTag, error) {
	if err := r.handRead(); err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.BatchResults.Exec()
}

func (r *partResults) Query() (pgx.Rows, error) {
	if err := r.handRead(); err != nil {
		return failedRows{err}, err
	}
	return r.BatchResults.Query()
}

func (r *partResults) QueryRow() pgx.Row {
	if err := r.handRead(); err != nil {
		return failedRows{err}
	}
	return r.BatchResults.QueryRow()
}

func (r *partResults) Close() error {
	err := r.BatchResults.Close()
	for _, k := range r.part.answers {
		if !k.probed {
			k.unrun(err)
		}
		k.attempt.abandon()
	}
	if r.part.failed != nil {
		err = r.part.failed
	}
	r.part.releaseClock()
	for _, a := range r.part.attempts {
		a.abandon()
	}
	return err
}

type takeResults struct {
	pgx.BatchResults
	item QueuedTake
	read bool
}

func (r *takeResults) Exec() (pgconn.CommandTag, error) {
	if r.read {
		return r.BatchResults.Exec()
	}
	r.read = true
	return r.item.exec(r.BatchResults)
}

func (r *takeResults) Query() (pgx.Rows, error) {
	if r.read {
		return r.BatchResults.Query()
	}
	r.read = true
	return r.item.ownRows(r.BatchResults)
}

func (r *takeResults) QueryRow() pgx.Row {
	if r.read {
		return r.BatchResults.QueryRow()
	}
	r.read = true
	rows, _ := r.item.ownRows(r.BatchResults)
	return takeRow{rows}
}

type takeRow struct{ rows pgx.Rows }

func (r takeRow) Scan(dest ...any) error { return scanRow(r.rows, dest...) }

func scanRow(rows pgx.Rows, dest ...any) error {
	defer rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, d := range dest {
		if _, ok := d.(*pgtype.DriverBytes); ok {
			return errors.New("cannot scan into *pgtype.DriverBytes from QueryRow")
		}
	}
	_, err := pgx.CollectOneRow(rows, func(row pgx.CollectableRow) (struct{}, error) {
		return struct{}{}, row.Scan(dest...)
	})
	return err
}

// QueuedTake reads a particular advisory lock's result. Call its method when that take is next
// in results, rather than reading the result directly, so the take can read its clocks and a
// try's answer. Next is the first statement Send added ahead of the take: for a take that waits,
// the save and the lift ahead of it, and the restore after it (lockwait.go); for one that does
// not, the server's clock ahead of it. Exec, Try, Query and the like read those answers too. A
// take queued with Queue is read through its QueuedTake or by Close, never by a plain
// results.Exec or results.Query, which would take an added statement's answer for the take's own.
// In a part that holds a statement over keys Close alone reads it, and these readers answer an
// error.
type QueuedTake struct{ a *attempt }

func (t QueuedTake) Exec(results pgx.BatchResults) (pgconn.CommandTag, error) {
	if err := t.readBefore(results); err != nil {
		return pgconn.CommandTag{}, err
	}
	tag, err := t.exec(results)
	if err == nil && t.a.take.waits() {
		_, err = results.Exec()
	}
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	return tag, nil
}

func (t QueuedTake) exec(results pgx.BatchResults) (pgconn.CommandTag, error) {
	rows, err := t.ownRows(results)
	if err != nil {
		return pgconn.CommandTag{}, err
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return pgconn.CommandTag{}, err
	}
	return rows.CommandTag(), nil
}

func (t QueuedTake) Try(results pgx.BatchResults) (bool, error) {
	if err := t.readBefore(results); err != nil {
		return false, err
	}
	return t.try(results)
}

func (t QueuedTake) try(results pgx.BatchResults) (bool, error) {
	rows, _ := t.ownRows(results)
	err := scanRow(rows, &t.a.granted)
	return t.a.granted, err
}

func (t QueuedTake) Query(results pgx.BatchResults) (pgx.Rows, error) {
	return t.query(results, false)
}

func (t QueuedTake) query(results pgx.BatchResults, closes bool) (pgx.Rows, error) {
	if err := t.readBefore(results); err != nil {
		if closes {
			_ = results.Close()
		}
		return failedRows{err}, err
	}
	rows, err := t.ownRows(results)
	if err != nil {
		if closes {
			_ = results.Close()
		}
		return rows, err
	}
	if t.a.take.waits() {
		rows = &waitedRows{Rows: rows, results: results, closes: closes}
	}
	return rows, nil
}

func (t QueuedTake) scan(results pgx.BatchResults, dest ...any) error {
	if err := t.readBefore(results); err != nil {
		return err
	}
	rows, _ := t.ownRows(results)
	err := scanRow(rows, dest...)
	if err == nil && t.a.take.waits() {
		_, err = results.Exec()
	}
	return err
}

func (t QueuedTake) ownRows(results pgx.BatchResults) (pgx.Rows, error) {
	rows, err := results.Query()
	if err != nil {
		return rows, err
	}
	return t.a.rows(rows), nil
}

func (t QueuedTake) readBefore(results pgx.BatchResults) error {
	if !t.a.take.waits() {
		return t.a.readStart(results)
	}
	if _, err := results.Exec(); err != nil {
		return err
	}
	return t.a.readLift(results)
}

func (a *attempt) readLift(results pgx.BatchResults) error {
	return results.QueryRow().Scan(nil, &a.serverStart)
}

func (a *attempt) readStart(results pgx.BatchResults) error {
	return results.QueryRow().Scan(&a.serverStart)
}

func (a *attempt) liftCallback(results pgx.BatchResults) error {
	a.sent.called()
	return a.readLift(results)
}

func (a *attempt) startCallback(results pgx.BatchResults) error {
	a.sent.called()
	return a.readStart(results)
}

type waitedRows struct {
	pgx.Rows
	results pgx.BatchResults
	closes  bool
	ended   bool
	err     error
}

func (r *waitedRows) Next() bool {
	if r.Rows.Next() {
		return true
	}
	r.end()
	return false
}

// Scan gives a single RowScanner these outer rows, so a Close or an exhausted Next in its
// callback also finishes the timeout restore and any batch these rows own.
func (r *waitedRows) Scan(dest ...any) error {
	err := r.scan(dest)
	if err != nil {
		r.end()
	}
	return err
}

func (r *waitedRows) scan(dest []any) error {
	if len(dest) == 1 {
		if scanner, ok := dest[0].(pgx.RowScanner); ok {
			return r.Rows.Scan(takeRowScanner{r, scanner})
		}
	}
	return r.Rows.Scan(dest...)
}

func (r *waitedRows) Values() ([]any, error) {
	values, err := r.Rows.Values()
	if err != nil {
		r.end()
	}
	return values, err
}

func (r *waitedRows) Close() {
	r.Rows.Close()
	r.end()
}

func (r *waitedRows) Err() error {
	if err := r.Rows.Err(); err != nil {
		return err
	}
	return r.err
}

func (r *waitedRows) end() {
	if r.ended {
		return
	}
	r.ended = true
	r.Rows.Close()
	_, r.err = r.results.Exec()
	if r.closes {
		r.err = closeResults(r.results, r.err)
	}
}

type failedRows struct{ err error }

func (r failedRows) Close()                                       {}
func (r failedRows) Err() error                                   { return r.err }
func (r failedRows) CommandTag() pgconn.CommandTag                { return pgconn.CommandTag{} }
func (r failedRows) FieldDescriptions() []pgconn.FieldDescription { return nil }
func (r failedRows) Next() bool                                   { return false }
func (r failedRows) Scan(...any) error                            { return r.err }
func (r failedRows) Values() ([]any, error)                       { return nil, r.err }
func (r failedRows) RawValues() [][]byte                          { return nil }
func (r failedRows) Conn() *pgx.Conn                              { return nil }
func (r failedRows) TypeMap() *pgtype.Map                         { return nil }
