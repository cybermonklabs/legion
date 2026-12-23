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
// queued query keeps its args; metadata travels separately in the context.
type Batch struct {
	takes map[*pgx.QueuedQuery]*attempt
}

// Queue adds one take, which Track gives its timed statement (timedStatement). Close normally
// reads the result; use the returned item if consuming that result manually. In particular, read a
// multi-owner result through QueuedTake.Query.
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
	// A batched take answers its grant's clock in each row it answers, and this try answers no
	// row where it took every key, so a batch could not time or hold what it took.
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
		if fn != nil {
			return fn(&takeResults{BatchResults: results, item: item})
		}
		if t.statement.Mode == Tried && !t.owners {
			_, err := item.try(results)
			return err
		}
		_, err := item.exec(results)
		return err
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
// (timedStatement). The takes of another part of the same write batch are another send's. A part
// with no take goes out as it is. Close the returned results as usual.
func (b *Batch) Send(ctx context.Context, sender BatchSender, batch *pgx.Batch) pgx.BatchResults {
	if len(b.takes) == 0 {
		return sender.SendBatch(ctx, batch)
	}
	takes, waits, added := 0, 0, 1 // added counts the statements Send adds, T0 the first
	for _, q := range batch.QueuedQueries {
		if a := b.takes[q]; a != nil {
			takes++
			if a.take.waits() {
				waits++
				added += 3
			} else {
				added++
			}
		}
	}
	if takes == 0 {
		return sender.SendBatch(ctx, batch)
	}
	p := &sentPart{ctx: ctx, takes: b.takes, attempts: make([]*attempt, 0, takes), prepares: make([]liftedPrepare, waits)}
	batch.QueuedQueries = p.queue(batch.QueuedQueries, added)
	return &partResults{BatchResults: sender.SendBatch(context.WithValue(ctx, batchKey{}, p), batch), part: p}
}

// sentPart times one part of a batch on the server's clock: at is S, the client start of the write
// carrying its opening T0 statement, and t0 is T0, that statement's server time (readT0). A server
// time T is the client time S + (T - T0) (client).
//
// The opening query's rewriter arms the connection's clock for this part alone, after any pgx
// deallocation round trip (clockArm.RewriteQuery). Frontend response reads separate preparation from
// execution: pgx's own preparation round trip, and those in which the save of a wait that comes
// later in the part prepares the wait's statements under its lift (liftedPrepare), which pgx calls
// after the opening query's rewriter. S is the first execution flush's start above TLS, or, in
// QueryExecModeExec, which prepares nothing apart from the part, the first transport write's start
// because pgconn.ExecBatch bypasses the frontend writer. Later writes and TLS records before the
// part's first answer cannot move it. Neither Send nor TraceBatchStart supplies a substitute time.
// Without this part's clock reading its takes observe no wait and no hold, while their connection
// state and recorder keep working (attempt.finish).
type sentPart struct {
	ctx      context.Context
	takes    map[*pgx.QueuedQuery]*attempt // the Batch's, which can hold the takes of other parts
	attempts []*attempt                    // this part's takes
	prepares []liftedPrepare               // one for each take of the part that waits, not yet armed
	at       time.Time
	t0       time.Time
	t0Read   bool
	arm      clockArm
	clockArg [1]any
}

// client is server, a time of the server's clock, on the client's clock.
func (p *sentPart) client(server time.Time) time.Time { return p.at.Add(server.Sub(p.t0)) }

// queue is queued, the part's queries, with the statements Send adds: the server's clock first,
// the statements around the wait of each take that waits, and the server's clock just before each
// take that does not; added counts them. The save and the restore carry no callback, so Close
// reads their answers; each clock and lift carries one that reads its clock, which a QueuedTake's
// reads do by hand instead. The save carries the rewriter that prepares its wait's statements
// under the lift (liftedPrepare). It keeps the part's takes, in their order (attempts).
func (p *sentPart) queue(queued []*pgx.QueuedQuery, added int) []*pgx.QueuedQuery {
	sent := make([]*pgx.QueuedQuery, 0, len(queued)+added)
	extra := make([]pgx.QueuedQuery, added)
	p.clockArg[0] = &p.arm
	extra[0] = pgx.QueuedQuery{SQL: clockSQL, Arguments: p.clockArg[:], Fn: p.readT0}
	sent = append(sent, &extra[0])
	extra = extra[1:]
	for _, q := range queued {
		a := p.takes[q]
		switch {
		case a == nil:
			sent = append(sent, q)
			continue
		case a.take.waits():
			extra[0].SQL = SaveStatementTimeout
			extra[1] = pgx.QueuedQuery{SQL: liftWithClock, Fn: a.readLift}
			extra[2].SQL = RestoreStatementTimeout
			sent = append(sent, &extra[0], &extra[1], q, &extra[2])
			p.prepares[0].arm(sent[len(sent)-4:])
			p.prepares = p.prepares[1:]
			extra = extra[3:]
		default:
			extra[0] = pgx.QueuedQuery{SQL: clockSQL, Fn: a.readStart}
			sent = append(sent, &extra[0], q)
			extra = extra[1:]
		}
		a.sent = p
		p.attempts = append(p.attempts, a)
	}
	return sent
}

// clockArm is the opening query's argument. Before rewriting, it reaches no part context or
// takes, so a tracer can inspect the argument without reading their live state.
type clockArm struct {
	clock *writeClock
	id    uint64
}

// RewriteQuery leaves the opening T0 statement unchanged and arms this part's write clock. pgx
// calls a batch query's rewriter after deallocating invalidated statements, before preparation
// and execution, even on connections without the registry's tracer.
func (c *clockArm) RewriteQuery(_ context.Context, conn *pgx.Conn, sql string, args []any) (string, []any, error) {
	if c.clock = writeClockOf(conn.PgConn().Conn()); c.clock != nil {
		c.id = c.clock.armFor(conn)
	}
	return sql, args, nil
}

// releaseClock detaches this part's capture without retaining the part on the connection.
func (p *sentPart) releaseClock() {
	if p.arm.clock != nil {
		p.arm.clock.owner.CompareAndSwap(p.arm.id, 0)
		p.arm.clock = nil
	}
}

// readT0 reads the part's T0, its first answer, and then its S (readS).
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

// readS takes only this part's capture from final, the net.Conn of the connection that answered
// T0 (pgconn.PgConn.Conn). Frontend preparation reads re-arm the first-write latch; direct
// ExecBatch is armed after deallocation and keeps its first eligible transport write. A missing
// clock, or a capture with no eligible write, logs one error per part, even without installed
// metrics. It supplies no fallback time.
func (p *sentPart) readS(final net.Conn) {
	defer p.releaseClock()
	if p.arm.clock != nil && writeClockOf(final) == p.arm.clock {
		if p.at = p.arm.clock.firstWrite(p.arm.id); !p.at.IsZero() {
			return
		}
	}
	locks := make([]string, len(p.attempts))
	for i, a := range p.attempts {
		locks[i] = a.take.row.Name
	}
	slog.Error("advisorystore: a batch's connection has no write clock (TraceConn), so its takes observe no wait and no hold", "locks", locks)
}

// end ends each take of the part that never answered, once the part's results ended with err:
// where err is the end of the part's context (ended), the take is cancelled (attempt.cancel), and
// otherwise a statement before it failed, so it never ran (attempt.abandon). state is the
// connection's, where the tracer keeps one.
func (p *sentPart) end(state *connection, err error) {
	p.releaseClock()
	ended := p.ended(err)
	for _, a := range p.attempts {
		if ended {
			a.cancel(state)
		} else {
			a.abandon()
		}
	}
}

// ended reports whether err is the end of the part's context: pgx then closes the connection,
// and no answer of the server's, and no clock, arrives.
func (p *sentPart) ended(err error) bool {
	ended := p.ctx.Err()
	return ended != nil && errors.Is(err, ended)
}

// partResults are a part's results as Send answers them. Their first read reads the part's T0
// first; Close reads it through its callback where nothing read it before, and then ends each
// take of the part that never answered (sentPart.end).
type partResults struct {
	pgx.BatchResults
	part *sentPart
}

// clock reads the part's T0 where nothing read it yet.
func (r *partResults) clock() error {
	if r.part.t0Read {
		return nil
	}
	return r.part.readT0(r.BatchResults)
}

func (r *partResults) Exec() (pgconn.CommandTag, error) {
	if err := r.clock(); err != nil {
		return pgconn.CommandTag{}, err
	}
	return r.BatchResults.Exec()
}

func (r *partResults) Query() (pgx.Rows, error) {
	if err := r.clock(); err != nil {
		return failedRows{err}, err
	}
	return r.BatchResults.Query()
}

func (r *partResults) QueryRow() pgx.Row {
	if err := r.clock(); err != nil {
		return failedRows{err}
	}
	return r.BatchResults.QueryRow()
}

func (r *partResults) Close() error {
	err := r.BatchResults.Close()
	r.part.end(nil, err)
	return err
}

// takeResults are a batch's results as a tracked take's own callback reads them (Batch.Track):
// their first read answers the take's own statement through the registry, which reads the take's
// clock and a try's answer off it and hides the clock (takeRows), as Exec, Query or QueryRow
// answers a statement; each later read is the batch's own.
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

// takeRow is a take's one row as QueryRow answers it.
type takeRow struct{ rows pgx.Rows }

func (r takeRow) Scan(dest ...any) error { return scanRow(r.rows, dest...) }

// scanRow scans the first of rows into dest and closes rows, answering as pgx's Row.Scan
// answers (pgx.connRow.Scan): the statement's failure; the refusal of a *pgtype.DriverBytes
// destination, whose bytes stay valid only until the rows close, which scanRow does; pgx.ErrNoRows
// where it answered no row (pgx.CollectOneRow); or the failure of the scan.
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

// exec reads the take's own answer as Exec reads a statement's: its command tag, or its failure.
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

// try reads the take's own answer, a try's boolean.
func (t QueuedTake) try(results pgx.BatchResults) (bool, error) {
	rows, _ := t.ownRows(results)
	err := scanRow(rows, &t.a.granted)
	return t.a.granted, err
}

func (t QueuedTake) Query(results pgx.BatchResults) (pgx.Rows, error) {
	return t.query(results, false)
}

// query reads the take's rows. It reads the answers of the statements before the take first; for
// a take that waits it answers rows that read the one after it once they end, and close results
// then too where closes is true (Take.Query, which sent the batch for them alone). Where those
// statements fail, it answers rows that hold the failure, as pgx answers a query that failed.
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

// scan scans the take's one row into dest, between the answers of the statements around it
// (Take.Scan).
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

// ownRows answers the take's own rows (takeRows). Where results fail before the take's answer
// arrives - a statement before it failed, or the part's context ended - the take never answered,
// and the part's end ends its attempt (sentPart.end).
func (t QueuedTake) ownRows(results pgx.BatchResults) (pgx.Rows, error) {
	rows, err := results.Query()
	if err != nil {
		return rows, err
	}
	return t.a.rows(rows), nil
}

// readBefore reads the answers of the statements Send added ahead of the take: the save and the
// lift ahead of a take that waits, whose lift answers the take's start, or the server's clock ahead
// of one that does not. Where one fails, the take's statement never ran, and the part's end ends
// its attempt (sentPart.end).
func (t QueuedTake) readBefore(results pgx.BatchResults) error {
	if !t.a.take.waits() {
		return t.a.readStart(results)
	}
	if _, err := results.Exec(); err != nil {
		return err
	}
	return t.a.readLift(results)
}

// readLift reads the answer of the lift ahead of a take that waits: the server's clock as the
// take was about to start (liftWithClock).
func (a *attempt) readLift(results pgx.BatchResults) error {
	return results.QueryRow().Scan(nil, &a.serverStart)
}

// readStart reads the server's clock ahead of a take that does not wait, the take's start.
func (a *attempt) readStart(results pgx.BatchResults) error {
	return results.QueryRow().Scan(&a.serverStart)
}

// waitedRows are the rows of a take that waits, in a batch where the statement that gives back
// the statement_timeout in force before them follows them (lockwait.go). Once they end, by Next,
// Close or a Scan or Values failure, they read that statement's answer, which Err answers after
// their own failure, and close the batch where closes is true, so its connection is free once
// they are.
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
	// A client-side decode failure does not stop the server from answering the restore. Read it
	// before a caller-owned batch's next result; pgx itself refuses further reads where a server
	// error, or a pipeline's failed rows, prevents continuation.
	_, r.err = r.results.Exec()
	if r.closes {
		r.err = closeResults(r.results, r.err)
	}
}

// failedRows are the rows of a take whose batch failed before the take's statement answered:
// closed, holding the failure, as pgx's rows of a query that failed are.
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
