package store

import (
	"cmp"
	"context"
	"errors"
	"io"
	"log/slog"
	"math/rand/v2"
	"net"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/poolguard"
)

// serverClasses are the SQLSTATE classes of a failure of the server or the connection rather than
// of the rows a statement read: 08 connection exception, 40 transaction rollback, 53 insufficient
// resources (too_many_connections among them), 57 operator intervention (admin_shutdown 57P01,
// which a failover ends a live connection with, and cannot_connect_now 57P03) and 58 system error.
var serverClasses = []string{"08", "40", "53", "57", "58"}

// ServerFailure answers the SQLSTATE err carries, "" where it carries none, and whether it is
// Postgres failing the server or the connection rather than the rows a statement read: a
// *pgconn.PgError of a class serverClasses names. A run of a statement over any of its rows may
// meet such a failure, so the events outbox does not read one as a refusal of the rows it ran
// over (outbox's refusedStatement), and FailoverCut reads the failover's among them.
func ServerFailure(err error) (string, bool) {
	var failed *pgconn.PgError
	if !errors.As(err, &failed) {
		return "", false
	}
	return failed.Code, slices.ContainsFunc(serverClasses, func(class string) bool { return strings.HasPrefix(failed.Code, class) })
}

// failoverCodes are the SQLSTATEs of class 57 that a failover or a restart of the database answers
// a connection with: admin_shutdown (57P01), which ends each connection of a server a failover or a
// fast shutdown stops; crash_shutdown (57P02), which ends each connection of a server that
// restarts after another backend crashed; and cannot_connect_now (57P03), which a server that is
// still starting or recovering answers a new connection with. Another code of the class is no
// failover's: query_canceled (57014) is a timeout or a cancel, and running the work again mends
// neither database_dropped (57P04) nor idle_session_timeout (57P05).
var failoverCodes = []string{"57P01", "57P02", "57P03"}

// FailoverCut answers whether err is how a failover or a restart of the database cuts the work of
// a connection, and the SQLSTATE or the class that names the cut:
//   - a ServerFailure of class 08, connection exception, or of a code failoverCodes names;
//   - a connection that could not be made, the server refusing none (*pgconn.ConnectError,
//     "connect"): while a failover moves the primary, a new connection is refused or times out;
//   - a connection that broke: its server's end closed (io.EOF, io.ErrUnexpectedEOF), reset
//     (ECONNRESET), refused (ECONNREFUSED) or a pipe broken (EPIPE), a network error, or one pgx
//     had already closed (pgconn.ErrConnClosed), "network".
//
// A context that ended is no cut, whatever error it ends the work with, and neither is an error
// Postgres answered with a SQLSTATE outside those.
func FailoverCut(err error) (string, bool) {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
		return "", false
	}
	if code, server := ServerFailure(err); code != "" {
		return code, server && (strings.HasPrefix(code, "08") || slices.Contains(failoverCodes, code))
	}
	var connect *pgconn.ConnectError
	if errors.As(err, &connect) {
		return "connect", true
	}
	var network net.Error
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, pgconn.ErrConnClosed) ||
		errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.ECONNREFUSED) || errors.Is(err, syscall.EPIPE) ||
		errors.As(err, &network) {
		return "network", true
	}
	return "", false
}

// failoverRetryBound is how long after its first failure the pool runs again work a failover cut
// where the caller's context carries no deadline: the 5 s within which every transaction of
// Dispatch ends, and within which a request's client waits for its answer before it asks again.
// Where the context carries a deadline, that deadline is the bound.
const failoverRetryBound = 5 * time.Second

// failoverRetryWaits is the wait before each run again: 100 ms, doubled for each run up to 1 s,
// and up to half of it again, so the requests one failover cut do not all reconnect at one moment.
var failoverRetryWaits = retry.Backoff{Base: 100 * time.Millisecond, Cap: time.Second, Jitter: retry.AddUpToCeilingOver(2, rand.Int64N)}

// The lines the pool writes at INFO for work it runs again (rerun): one before each run again,
// and one when the work that ran again ends, answered or given up.
const (
	FailoverRetryLine = "dispatch: running again database work a failover cut"
	FailoverEndLine   = "dispatch: database work a failover cut ended"
)

// The outcomes FailoverEndLine names.
const (
	FailoverAnswered = "answered"
	FailoverGaveUp   = "gave_up"
)

// The work the pool runs again, as the lines name it.
const (
	workQuery    = "query"
	workQueryRow = "query row"
	workExec     = "exec"
	workBatch    = "batch"
	workBegin    = "begin"
	workReadOnly = "read-only transaction"
)

// access is what the pool knows of whether the work reads only: a read runs again on a failover's
// cut (FailoverCut), a write only where pgconn.SafeToRetry shows nothing of it was sent.
type access uint8

const (
	// accessByStatement reads only where asof.Reads reads its one statement as a read, which the
	// pool asks only once the statement failed.
	accessByStatement access = iota
	accessReads
	accessWrites
)

// rerun is the pool running again one piece of work a failover cut: a statement, a batch, a begin
// or a read-only transaction. Its zero attempt is work that has not failed yet, so the pool makes
// one only once the work fails, and work that answers at once pays nothing for it.
type rerun struct {
	ctx    context.Context
	logger *slog.Logger
	work   string
	access access
	// statement is the work's one statement, which accessByStatement reads.
	statement string
	// attempt is the run the work is in: 0 before its first failure, then 1, and one more for each
	// run again. first is its first failure, and bound the end of the time it runs again in.
	attempt     int
	first       time.Time
	bound       time.Time
	code, path  string
	reads, read bool
	ended       bool
	// ran is when the run again in progress began, and longest the longest run again so far,
	// which again keeps in reserve before the bound.
	ran     time.Time
	longest time.Duration
}

// rerunOf is the rerun of work under ctx, to make once the work has failed. Under a cut every
// statement runs in a read-only transaction (pool_cut.go), so all of it reads.
func (p *Pool) rerunOf(ctx context.Context, work string, known access, statement string) rerun {
	if _, atCut := asof.CutFrom(ctx); atCut {
		known = accessReads
	}
	return rerun{ctx: ctx, logger: p.logger, work: work, access: known, statement: statement}
}

// again answers whether the work, whose run failed with err, runs again: a read cut by a failover
// (FailoverCut), or a write that pgconn.SafeToRetry shows sent nothing, while its context lives
// and its bound holds. It starts no wait and no run again it cannot end within the bound: where
// the schedule's wait and the longest run again so far would not end before the bound, it gives
// up at once, so the work answers its error within the bound. Otherwise it writes
// FailoverRetryLine and waits; a context that ends in the wait runs nothing more. Work that ran
// again and runs no more writes FailoverEndLine.
func (r *rerun) again(err error) bool {
	now := time.Now()
	if !r.ran.IsZero() {
		r.longest = max(r.longest, now.Sub(r.ran))
	}
	code, cut := r.cut(err)
	if !cut || r.ctx.Err() != nil {
		r.end(now, FailoverGaveUp, err)
		return false
	}
	if r.attempt == 0 {
		r.attempt, r.first, r.path = 1, now, callerPath()
		r.bound = now.Add(failoverRetryBound)
		if deadline, ok := r.ctx.Deadline(); ok {
			r.bound = deadline
		}
	}
	wait := failoverRetryWaits.Wait(r.attempt)
	if !now.Add(wait + r.longest).Before(r.bound) {
		r.end(now, FailoverGaveUp, err)
		return false
	}
	r.attempt++
	r.code = code
	r.log().Info(FailoverRetryLine, "path", r.path, "route", accesslog.RouteOf(r.ctx), "work", r.work, "read", r.reads,
		"code", code, "attempt", r.attempt, "wait_ms", wait.Milliseconds(), "error", err)
	timer := time.NewTimer(wait)
	defer timer.Stop()
	select {
	case <-r.ctx.Done():
		r.end(time.Now(), FailoverGaveUp, r.ctx.Err())
		return false
	case <-timer.C:
		r.ran = time.Now()
		return true
	}
}

// answered writes FailoverEndLine for work that answered on a run again, and nothing for work
// that answered at its first run.
func (r *rerun) answered() {
	r.end(time.Now(), FailoverAnswered, nil)
}

// cut answers whether err lets the work run again, and the code FailoverRetryLine names: the
// failover's (FailoverCut), or for a write that sent nothing "unsent" where it names none.
func (r *rerun) cut(err error) (string, bool) {
	if !r.read {
		r.read = true
		r.reads = r.access == accessReads || (r.access == accessByStatement && asof.Reads(r.statement))
	}
	code, cut := FailoverCut(err)
	if r.reads {
		return code, cut
	}
	return cmp.Or(code, "unsent"), pgconn.SafeToRetry(err)
}

// end writes FailoverEndLine once for work that ran again, with how it ended, and nothing for work
// that did not.
func (r *rerun) end(now time.Time, outcome string, err error) {
	if r.attempt < 2 || r.ended {
		return
	}
	r.ended = true
	attrs := []any{"path", r.path, "route", accesslog.RouteOf(r.ctx), "work", r.work, "read", r.reads, "code", r.code,
		"outcome", outcome, "attempts", r.attempt, "elapsed_ms", now.Sub(r.first).Milliseconds(),
		"bound_ms", r.bound.Sub(r.first).Milliseconds()}
	if err != nil {
		attrs = append(attrs, "error", err)
	}
	r.log().Info(FailoverEndLine, attrs...)
}

func (r *rerun) log() *slog.Logger {
	if r.logger == nil {
		return slog.Default()
	}
	return r.logger
}

// storeFunction is how runtime names a function of this package, the prefix callerPath cuts.
const storeFunction = "github.com/sjawhar/envoy/internal/dispatch/store."

// rerunMachinery are the functions of this package, after storeFunction, that send and run again
// the pool's work, which callerPath passes over to the function that asked for the work.
var rerunMachinery = []string{"(*rerun", "(*Pool).Query", "(*Pool).Exec", "(*Pool).SendBatch", "(*Pool).Begin",
	"(*Pool).RunReadOnly", "(*Pool).query", "(*Pool).exec", "(*Pool).send", "(*Pool).begin", "(*Pool).readOnce",
	"(*trackedRows)", "(*trackedTx)", "cutRow", "(*cutBatchResults)"}

// callerPath is the function that asked for the work a failover cut, as FailoverRetryLine names
// it: the first caller outside the runtime, pgx and this package's running of the work, written
// from the module's dispatch packages down (api.(*server).issueCollaboratorsOf). It is read once,
// at the work's first failure, so work that answers reads no stack.
func callerPath() string {
	var pcs [32]uintptr
	frames := runtime.CallersFrames(pcs[:runtime.Callers(3, pcs[:])])
	for {
		frame, more := frames.Next()
		name := frame.Function
		machinery := strings.HasPrefix(name, "runtime.") || strings.HasPrefix(name, "github.com/jackc/")
		if rest, ours := strings.CutPrefix(name, storeFunction); ours {
			machinery = slices.ContainsFunc(rerunMachinery, func(prefix string) bool { return strings.HasPrefix(rest, prefix) })
		}
		if !machinery {
			if _, short, cut := strings.Cut(name, "/internal/dispatch/"); cut {
				return short
			}
			return name
		}
		if !more {
			return ""
		}
	}
}

// batchAccess is whether every statement batch queues reads (asof.Reads), which the pool asks only
// once the batch failed.
func batchAccess(batch *pgx.Batch) access {
	for _, queued := range batch.QueuedQueries {
		if !asof.Reads(queued.SQL) {
			return accessWrites
		}
	}
	return accessReads
}

// The runs of the pool's lone statements and batches. The first run of each goes as its caller
// wrote it. A run again of a read, readOnly, goes in a read-only transaction of its own
// (queryReadOnly and its kin): a read that calls a function that writes, which asof.Reads reads
// as a read, may have committed before the failover cut its answer, and run again there it fails
// with 25006 rather than write twice. Under a cut every run goes in a read-only transaction.

// queryOnce is one run of Query's statement, its rows marking ctx as holding their connection
// (trackedRows).
func (p *Pool) queryOnce(ctx context.Context, sql string, args []any, readOnly bool) (pgx.Rows, error) {
	if cut, ok := asof.CutFrom(ctx); ok {
		return p.queryAtCut(ctx, cut, sql, args)
	}
	if readOnly {
		return p.queryReadOnly(ctx, sql, args)
	}
	rows, err := p.pgxFor(ctx).Query(ctx, sql, args...)
	if err != nil {
		return nil, err
	}
	if !poolguard.Tracked(ctx) {
		return rows, nil
	}
	return &trackedRows{Rows: rows, release: poolguard.Hold(ctx)}, nil
}

// queryRowOnce is one run of QueryRow's statement.
func (p *Pool) queryRowOnce(ctx context.Context, sql string, args []any, readOnly bool) pgx.Row {
	if cut, ok := asof.CutFrom(ctx); ok {
		return p.queryRowAtCut(ctx, cut, sql, args)
	}
	if readOnly {
		return p.queryRowReadOnly(ctx, sql, args)
	}
	return p.pgxFor(ctx).QueryRow(ctx, sql, args...)
}

// execOnce is one run of Exec's statement.
func (p *Pool) execOnce(ctx context.Context, sql string, args []any, readOnly bool) (pgconn.CommandTag, error) {
	if cut, ok := asof.CutFrom(ctx); ok {
		return p.execAtCut(ctx, cut, sql, args)
	}
	if readOnly {
		return p.execReadOnly(ctx, sql, args)
	}
	return p.pgxFor(ctx).Exec(ctx, sql, args...)
}

// sendBatchOnce is one send of SendBatch's batch. Run again as a read, it sends its statements one
// at a time, as a batch under a cut is sent (cutBatchResults).
func (p *Pool) sendBatchOnce(ctx context.Context, batch *pgx.Batch, readOnly bool) pgx.BatchResults {
	if cut, ok := asof.CutFrom(ctx); ok {
		return p.sendBatchAtCut(ctx, cut, batch)
	}
	if readOnly && batch.Len() > 0 {
		statements := make([]cutStatement, len(batch.QueuedQueries))
		for index, queued := range batch.QueuedQueries {
			statements[index] = cutStatement{sql: queued.SQL, args: queued.Arguments}
		}
		return p.sendBatchReadOnly(ctx, statements)
	}
	return p.pgxFor(ctx).SendBatch(ctx, batch)
}

// rerunRows are Query's rows: the rows of the run they read. Until they hand their caller a row, or
// end with none, a run that failed runs again where rerun lets it, and they read the run that
// follows; once they have, a failure is the caller's.
type rerunRows struct {
	pgx.Rows
	pool *Pool
	ctx  context.Context
	sql  string
	args []any
	// answered is whether a run handed a row, or ended with none.
	answered bool
	again    *rerun
}

func (r *rerunRows) runsAgain(err error) bool {
	if r.again == nil {
		again := r.pool.rerunOf(r.ctx, workQuery, accessByStatement, r.sql)
		r.again = &again
	}
	return r.again.again(err)
}

func (r *rerunRows) answer() {
	if !r.answered {
		r.answered = true
		if r.again != nil {
			r.again.answered()
		}
	}
}

func (r *rerunRows) Next() bool {
	for {
		if r.Rows.Next() {
			r.answer()
			return true
		}
		err := r.Rows.Err()
		if r.answered || err == nil {
			r.answer()
			return false
		}
		for {
			if !r.runsAgain(err) {
				r.Rows = failedRows(err)
				return false
			}
			rows, queryErr := r.pool.queryOnce(r.ctx, r.sql, r.args, r.again.reads)
			if queryErr == nil {
				r.Rows = rows
				break
			}
			err = queryErr
		}
	}
}

// rerunRow is QueryRow's row. Its Scan runs the statement again where a run failed and rerun lets
// it run again.
type rerunRow struct {
	pool *Pool
	ctx  context.Context
	sql  string
	args []any
	row  pgx.Row
}

func (r *rerunRow) Scan(dest ...any) error {
	err := r.row.Scan(dest...)
	if err == nil {
		return nil
	}
	again := r.pool.rerunOf(r.ctx, workQueryRow, accessByStatement, r.sql)
	for again.again(err) {
		if err = r.pool.queryRowOnce(r.ctx, r.sql, r.args, again.reads).Scan(dest...); err == nil {
			again.answered()
			return nil
		}
	}
	return err
}

// rerunBatch is SendBatch's results. Until a result is read, a read that failed sends the batch
// again where rerun lets it run again: a copy that queues the statements alone, since pgx keeps on
// each queued query the statement it prepared on the connection that sent it. Once a result is
// read, a failure is the caller's. Close runs the callbacks of the results not read yet itself, in
// order (pgx.QueuedQuery.Fn), each reading through it, so a callback's first read runs again as
// any other read does, and stops at the first that fails, as pgx's Close does.
type rerunBatch struct {
	pool  *Pool
	ctx   context.Context
	batch *pgx.Batch
	// sent is the batch results answers: batch, or the copy last sent.
	sent    *pgx.Batch
	results pgx.BatchResults
	// next is how many results have been read.
	next   int
	again  *rerun
	err    error
	closed bool
}

// runsAgain answers whether the batch, whose first result failed with err, is sent again, and
// sends it where it is. Its caller has counted that first read.
func (b *rerunBatch) runsAgain(err error) bool {
	if b.again == nil {
		again := b.pool.rerunOf(b.ctx, workBatch, batchAccess(b.batch), "")
		b.again = &again
	}
	if !b.again.again(err) {
		return false
	}
	b.drain()
	_ = b.results.Close()
	b.sent = &pgx.Batch{}
	for _, queued := range b.batch.QueuedQueries {
		b.sent.Queue(queued.SQL, queued.Arguments...)
	}
	b.results, b.next = b.pool.sendBatchOnce(b.ctx, b.sent, b.again.reads), 0
	return true
}

// drain reads each result not read yet with no callback, as pgx's Close reads the ones its
// callbacks do not, so the results' own Close runs none of the caller's callbacks.
func (b *rerunBatch) drain() {
	for ; b.next < len(b.sent.QueuedQueries); b.next++ {
		_, _ = b.results.Exec()
	}
}

// answer writes the end of work a failover cut that has answered: its first result read.
func (b *rerunBatch) answer() {
	if b.again != nil {
		b.again.answered()
	}
}

func (b *rerunBatch) Exec() (pgconn.CommandTag, error) {
	for {
		first := b.next == 0
		tag, err := b.results.Exec()
		b.next++
		if err == nil {
			if first {
				b.answer()
			}
			return tag, nil
		}
		if !first || !b.runsAgain(err) {
			return tag, err
		}
	}
}

func (b *rerunBatch) Query() (pgx.Rows, error) {
	for {
		first := b.next == 0
		rows, err := b.results.Query()
		b.next++
		if err == nil {
			if first {
				b.answer()
			}
			return rows, nil
		}
		if !first || !b.runsAgain(err) {
			return rows, err
		}
	}
}

// QueryRow is the next result's row. pgx hands a failure of its read to the row's Scan, so the
// first result's row sends the batch again from its Scan (rerunBatchRow).
func (b *rerunBatch) QueryRow() pgx.Row {
	first := b.next == 0
	row := b.results.QueryRow()
	b.next++
	if !first {
		return row
	}
	return &rerunBatchRow{batch: b, row: row}
}

func (b *rerunBatch) Close() error {
	if b.closed {
		return b.err
	}
	for b.err == nil && b.next < len(b.batch.QueuedQueries) {
		if fn := b.batch.QueuedQueries[b.next].Fn; fn != nil {
			b.err = fn(b)
		} else {
			_, b.err = b.Exec()
		}
	}
	b.drain()
	if err := b.results.Close(); b.err == nil {
		b.err = err
	}
	b.closed = true
	return b.err
}

func (b *rerunBatch) Tx() pgx.Tx { return b.results.Tx() }

// rerunBatchRow is the row of a batch's first result: while no later result has been read, its
// Scan sends the batch again where a failover cut it and rerun lets it run again.
type rerunBatchRow struct {
	batch *rerunBatch
	row   pgx.Row
}

func (r *rerunBatchRow) Scan(dest ...any) error {
	b := r.batch
	for {
		err := r.row.Scan(dest...)
		if err == nil {
			b.answer()
			return nil
		}
		if b.next != 1 || !b.runsAgain(err) {
			return err
		}
		r.row = b.results.QueryRow()
		b.next = 1
	}
}
