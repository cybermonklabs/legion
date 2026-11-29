package storetest

import (
	"bytes"
	"context"
	"fmt"
	"math/rand/v2"
	"regexp"
	"runtime"
	"runtime/debug"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/dispatch/docwork"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
)

// The xid window rig (INFRA-636) watches what a write transaction runs while it holds its
// transaction id (xid). Every xid holds back the snapshot horizon of every reader until it ends,
// so whatever a transaction does with an xid and no statement running - Go doing document work or
// advice between two statements - the whole database waits on that Go code for as long as it
// takes.
//
// Two sources are joined, both stamped with this process's monotonic clock:
//   - XidTracer, a pgx tracer on the pool under test, records each statement every backend runs:
//     its start, its end, its SQL and whether its own result says it wrote (xidAssigned, which
//     reads the command tag Postgres answered it with). pgx sends BEGIN and COMMIT as ordinary
//     statements, so the trace splits each backend's statements into its transactions.
//   - A poller on a connection of its own reads pg_stat_activity every xidPollInterval and records
//     which backends hold an xid. A statement's command tag does not say which statement assigned
//     the xid when the write was a trigger's or a function's; Postgres does.
//
// A transaction's xid window starts at the earlier of the two sources' answers: the last statement
// that began before the first poll that saw the backend hold an xid, and the first statement whose
// own result says it wrote (xidAssigned). It runs to the end of its COMMIT. A transaction the
// poller never saw - a write phase that is one batch can hold its xid for less than a poll
// interval - is judged from its statements alone; one that wrote nothing by either source holds
// no xid to judge, and an operation none of whose transactions held one is a rig problem. Inside
// the window the rig checks three things, and none of them reads a clock, so each holds in every
// build. Its shape: the window holds at most the statements the measurement declared (XidShape),
// and nothing else. Its collaborators: none is called inside it (storetest/collabtest). And its
// document work: no parse, render, read or encode of a document, no anchor walk and no reference
// extraction starts inside it (docwork). For the last two the tracer opens the window on the
// transaction's own context the moment a statement's result says it wrote, inline or in a batch
// (store.OpenXidWindow, until the transaction ends), which a collaborator's decorator reads off
// the context of the call and the document-work observer off the goroutine that wrote
// (watchDocumentWork).
//
// The rig judges no time. D6 of the INFRA-636 plan - every statement-free gap of a window at most
// 5 ms, and the gaps together no longer than the statements - was a reading of the clock, which a
// loaded machine or the race detector's scheduling stretches inside a window nothing is wrong with
// as far as a slow Go call would, so no run judges it (INFRA-3149's R4). The window's statement
// time and its gaps on the clock are still read, and every report logs them (XidWindow.Summary,
// Detail), so a reader can see where the time with the xid went; no verdict reads them.
//
// What the three checks cannot see is Go work inside a window that runs no statement, calls no
// collaborator and enters no docwork entry point on the goroutine that wrote, and the work after a
// write whose own result does not say it wrote:
//   - document work the transaction hands to another goroutine while its window is open, and
//     waits for, so the transaction id is held as long: it runs on a goroutine no window names;
//   - Go work of the transaction's own goroutine that is not document work as docwork names it,
//     between two statements of the window: a check of each link a write names (api/issue_patch.go's
//     validateExternalURL, after the issue's update and the delete of its links), a sort, a diff, a
//     JSON encode of a large value, a hash, or a wait on a lock or channel of this process;
//   - a write whose command tag is SELECT - a writing CTE that ends in a select (refs/blocks.go's
//     writeWindows), a writing function called through select - opens no window for the
//     collaborator and document-work checks (xidAssigned reads the tag), so a call or document
//     work after it, before the transaction's next tagged write or its COMMIT, is not reported.
//     Such a write is not always its transaction's last statement: api/ask_snooze.go's snooze, a
//     writing CTE that ends in a select, reads the ask and appends the snooze's event after it,
//     and docs/conditional_edit_queue.go's admission, a deleting CTE that ends in a count, writes
//     its own row after it. What runs in those spans today is their statements and the Go that
//     builds them, no collaborator call and no document work, so no report is missed there; a
//     call or document work a later change put into such a span would go unreported.
//
// Which transactions are judged is decided by context, not guessed from timing: the caller marks
// the context its operation runs under (MarkXid) and the tracer marks every statement whose
// context carries it. A transaction is the operation's when any statement of it is marked, and
// then every statement its backend ran between BEGIN and COMMIT is counted, marked or not, since a
// connection serves only its transaction's holder until it commits. Background work of the server
// (settlement timers, the outbox, listeners) runs under contexts of its own, so it shares the pool
// but never the verdict.

// xidPollInterval is how often the poller reads pg_stat_activity: the plan's 0.5 ms. A poll's own
// round trip is of the same order, so in practice a backend is looked at about every millisecond.
const xidPollInterval = 500 * time.Microsecond

// xidSQLWidth is how much of a statement's SQL a report quotes.
const xidSQLWidth = 100

type xidMarkKey struct{}

type xidSpanKey struct{}

// MarkXid marks ctx as the operation an XidTracer.Measure judges: every statement run under it,
// or under a context derived from it, is the operation's. It also gives ctx the pool's hold mark
// (store.WithTransactionTracking, a no-op on a context that has one, as every request and every
// background entry point of production does), which is where the tracer opens a transaction's
// xid window for its collaborator and document-work checks.
func MarkXid(ctx context.Context) context.Context {
	return context.WithValue(store.WithTransactionTracking(ctx), xidMarkKey{}, true)
}

func markedXid(ctx context.Context) bool {
	marked, _ := ctx.Value(xidMarkKey{}).(bool)
	return marked
}

// XidStatement is one statement a backend ran, as the tracer saw it from the client: Start is
// when pgx began sending it and End when its result was read (for a query, when its rows were
// closed). A batch is one statement whose SQL joins the batch's queries.
type XidStatement struct {
	PID    uint32
	Start  time.Time
	End    time.Time
	SQL    string
	Marked bool
	// Wrote is true when the statement's own result says it took a transaction id (xidAssigned):
	// for a batch, when any query of it did.
	Wrote bool
}

// XidTracer is a pgx QueryTracer, BatchTracer and CopyFromTracer that records the statements each
// backend runs while Measure runs. Install it on a pool with Traced. Whether Measure runs or not,
// it opens each transaction's xid window on that transaction's context at the first statement
// whose own result says it wrote (store.OpenXidWindow), which the collaborator check reads
// (storetest/collabtest), and it fails its test for document work entered on the goroutine of a
// transaction inside its window (watchDocumentWork).
type XidTracer struct {
	mu sync.Mutex
	// recording is read at the start of every statement, before the statement's Start, so it is
	// read without the mutex.
	recording atomic.Bool
	// spans are the statements begun while the tracer records, in the order they began. A span is
	// a statement of the trace once its end has filled it in (xidSpan.done).
	spans []*xidSpan
	// blind is how long Measure's poller waits before its first read of pg_stat_activity; zero
	// polls from the start (BlindPoller).
	blind time.Duration
	// windows holds, by goroutine id, the context of the transaction whose window that goroutine
	// opened last (openWindow): the goroutine that writes is the one that runs its transaction's
	// statements and the Go work between them, so it is where document work holds the window's
	// transaction id. reported holds, by goroutine id, the kinds of work already reported in its
	// open window, so a render that reads back each of its blocks fails once rather than once a
	// block.
	windows  map[uint64]context.Context
	reported map[uint64]map[string]bool
	// watched is whether a docwork observer of this tracer is installed (watchDocumentWork).
	watched bool
}

// NewXidTracer returns a tracer that records nothing until Measure starts it.
func NewXidTracer() *XidTracer { return &XidTracer{} }

// BlindPoller makes the next Measure's poller wait d before its first read of pg_stat_activity, so
// a transaction that begins and commits inside d is never seen holding an xid. Only the rig's own
// self-tests use it, to prove that such a transaction is still judged from the window its own
// statements derive; a measurement of the code under test leaves it unset.
func (x *XidTracer) BlindPoller(d time.Duration) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.blind = d
}

// xidSpan is one statement on its way through the tracer. recorded is whether Measure was
// recording when it began: only a recorded span is a statement of a measurement, and one begun
// outside a measurement is kept only so its end can open its transaction's window (openWindow).
type xidSpan struct {
	statement XidStatement
	sql       []string
	recorded  bool
	// done is set once end has written the statement whole. Measure reads a span's statement only
	// after it sees done, and leaves out a span still in flight.
	done atomic.Bool
}

// begin opens a statement's span: its Start, its backend and whether the operation's marked
// context sent it, and, while Measure records, its place among the trace's spans.
func (x *XidTracer) begin(ctx context.Context, conn *pgx.Conn, sql string) context.Context {
	pid := conn.PgConn().PID()
	if !x.recording.Load() {
		// A statement outside a measurement is no statement of one, and its span is kept only so
		// its end can open its transaction's window (openWindow).
		return context.WithValue(ctx, xidSpanKey{}, &xidSpan{statement: XidStatement{PID: pid, SQL: sql}})
	}
	span := &xidSpan{recorded: true, statement: XidStatement{
		PID: pid, Start: time.Now(), SQL: sql, Marked: markedXid(ctx),
	}}
	x.mu.Lock()
	x.spans = append(x.spans, span)
	x.mu.Unlock()
	return context.WithValue(ctx, xidSpanKey{}, span)
}

// end closes the span ctx carries with tag, the command tag the statement answered - the zero tag
// for a batch, whose queries report their own (TraceBatchQuery) - and opens the transaction's
// window when the statement wrote, before the statement's End, so the window is open before any
// Go work after the statement runs. A span begun outside a measurement (recorded false) ends at
// its window.
func (x *XidTracer) end(ctx context.Context, tag pgconn.CommandTag) {
	span, ok := ctx.Value(xidSpanKey{}).(*xidSpan)
	if !ok {
		return
	}
	if len(span.sql) > 0 {
		span.statement.SQL = strings.Join(span.sql, "; ")
	}
	span.statement.Wrote = span.statement.Wrote || xidAssigned(span.statement.SQL, tag)
	if span.statement.Wrote {
		x.openWindow(ctx)
	}
	if !span.recorded {
		return
	}
	span.statement.End = time.Now()
	span.done.Store(true)
}

// openWindow opens the xid window of the transaction ctx's statement wrote in, the first time one
// of its statements writes (store.OpenXidWindow), and records the goroutine that wrote as the one
// that holds it. A context the pool cannot see opens nothing (MarkXid gives every measured
// operation's context the pool's mark).
func (x *XidTracer) openWindow(ctx context.Context) {
	if store.InXidWindow(ctx) || !store.OpenXidWindow(ctx) {
		return
	}
	id := goroutineID()
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.windows == nil {
		x.windows = map[uint64]context.Context{}
		x.reported = map[uint64]map[string]bool{}
	}
	x.windows[id] = ctx
	delete(x.reported, id)
}

// watchDocumentWork installs, until t ends, this tracer's observer of document work
// (docwork.Observe): work entered on a goroutine whose transaction's window is open
// (store.InXidWindow on the context it wrote under) fails t, naming the work and the stack that
// entered it, once for each kind of work in each window. Traced installs it for every XidTracer, so
// every pool such a tracer traces is checked from its first statement. It uses t.Errorf, which is
// safe from whatever goroutine does the work.
func (x *XidTracer) watchDocumentWork(t testing.TB) {
	x.mu.Lock()
	if x.watched {
		x.mu.Unlock()
		return
	}
	x.watched = true
	x.mu.Unlock()
	stop := docwork.Observe(func(work string) {
		id := goroutineID()
		x.mu.Lock()
		ctx, ok := x.windows[id]
		if !ok || !store.InXidWindow(ctx) || x.reported[id][work] {
			x.mu.Unlock()
			return
		}
		if x.reported[id] == nil {
			x.reported[id] = map[string]bool{}
		}
		x.reported[id][work] = true
		x.mu.Unlock()
		t.Errorf("document work (%s) ran inside a transaction's xid window: the goroutine that runs it wrote in "+
			"a transaction that has not ended (store.InXidWindow), so the work holds that transaction id, and "+
			"every reader's snapshot horizon with it, for as long as it takes (INFRA-636)\n%s", work, debug.Stack())
	})
	testcleanup.Add(t, func() {
		stop()
		x.mu.Lock()
		defer x.mu.Unlock()
		x.watched = false
	})
}

// goroutineID is the id the runtime prints at the head of the calling goroutine's stack, which
// it never gives another goroutine.
func goroutineID() uint64 {
	var head [64]byte
	line := head[:runtime.Stack(head[:], false)]
	line = bytes.TrimPrefix(line, []byte("goroutine "))
	if space := bytes.IndexByte(line, ' '); space >= 0 {
		line = line[:space]
	}
	id, err := strconv.ParseUint(string(line), 10, 64)
	if err != nil {
		panic(fmt.Sprintf("xid rig: read the goroutine id off %q: %v", head, err))
	}
	return id
}

// TraceQueryStart implements pgx.QueryTracer.
func (x *XidTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return x.begin(ctx, conn, data.SQL)
}

// TraceQueryEnd implements pgx.QueryTracer.
func (x *XidTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	x.end(ctx, data.CommandTag)
}

// TraceBatchStart implements pgx.BatchTracer.
func (x *XidTracer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	ctx = x.begin(ctx, conn, "batch")
	if span, ok := ctx.Value(xidSpanKey{}).(*xidSpan); ok && data.Batch != nil {
		for _, queued := range data.Batch.QueuedQueries {
			span.sql = append(span.sql, queued.SQL)
		}
	}
	return ctx
}

// TraceBatchQuery implements pgx.BatchTracer. A batch is one statement of the trace, and it wrote
// when any query of it did: the first of them to write is what gave the transaction its xid, and
// the batch's own start is when that query was sent. The window opens as that query's result is
// read, before any callback of the batch's later statements runs.
func (x *XidTracer) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	if span, ok := ctx.Value(xidSpanKey{}).(*xidSpan); ok && xidAssigned(data.SQL, data.CommandTag) {
		span.statement.Wrote = true
		x.openWindow(ctx)
	}
}

// TraceBatchEnd implements pgx.BatchTracer.
func (x *XidTracer) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	x.end(ctx, pgconn.CommandTag{})
}

// TraceCopyFromStart implements pgx.CopyFromTracer.
func (x *XidTracer) TraceCopyFromStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceCopyFromStartData) context.Context {
	return x.begin(ctx, conn, "copy "+data.TableName.Sanitize())
}

// TraceCopyFromEnd implements pgx.CopyFromTracer.
func (x *XidTracer) TraceCopyFromEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceCopyFromEndData) {
	x.end(ctx, data.CommandTag)
}

// XidTransaction is one transaction of the measured operation: every statement its backend ran
// from BEGIN through COMMIT.
type XidTransaction struct {
	PID        uint32
	Statements []XidStatement
	// Committed is false for a transaction that rolled back or had not ended when the operation
	// returned; neither is judged.
	Committed bool
	// Sighted is when the first poll that saw the backend hold an xid answered; zero when no poll
	// did.
	Sighted time.Time
	// Unseen is when the last poll before that one, which saw no xid, was sent; zero when no poll
	// sent after BEGIN preceded the sighting. The xid was assigned between the two.
	Unseen time.Time
}

// XidWindow is the part of a transaction during which it held its xid. Its times are read off the
// clock for the log alone (Summary, Detail); no verdict reads them.
type XidWindow struct {
	Transaction XidTransaction
	// Statements are the transaction's statements from the window's first through COMMIT.
	Statements []XidStatement
	Start, End time.Time
	// StatementTime is the time the window's statements took on the clock, GapTime the time
	// between them, and MaxGap the longest of those gaps.
	StatementTime time.Duration
	GapTime       time.Duration
	MaxGap        time.Duration
	// MaxGapAfter indexes Statements: the biggest gap follows Statements[MaxGapAfter].
	MaxGapAfter int
}

// Length is the window's span, its first statement's start to its COMMIT's end.
func (w XidWindow) Length() time.Duration { return w.End.Sub(w.Start) }

// Summary is the window in one line: what a passing run logs and a red run quotes.
func (w XidWindow) Summary() string {
	return fmt.Sprintf("backend %d: xid window %s, %d statements taking %s, gaps %s, largest gap %s after statement %d (%s)",
		w.Transaction.PID, XidMillis(w.Length()), len(w.Statements), XidMillis(w.StatementTime), XidMillis(w.GapTime),
		XidMillis(w.MaxGap), w.MaxGapAfter, xidSQL(w.Statements[w.MaxGapAfter].SQL))
}

// Detail lists every statement of the window and every gap between them, times relative to the
// window's start, so a red run shows what the transaction ran with the xid.
func (w XidWindow) Detail() string {
	var b strings.Builder
	begin := w.Transaction.Statements[0].Start
	unseen := "none"
	if !w.Transaction.Unseen.IsZero() {
		unseen = XidMillis(w.Transaction.Unseen.Sub(begin))
	}
	sighted := "never (the window is its own statements')"
	if !w.Transaction.Sighted.IsZero() {
		sighted = XidMillis(w.Transaction.Sighted.Sub(begin))
	}
	fmt.Fprintf(&b, "  transaction began at 0.000 ms; last poll without its xid sent at %s; xid first seen at %s; window %s -> %s\n",
		unseen, sighted, XidMillis(w.Start.Sub(begin)), XidMillis(w.End.Sub(begin)))
	for i, statement := range w.Statements {
		if i > 0 {
			fmt.Fprintf(&b, "      gap %10s\n", XidMillis(statement.Start.Sub(w.Statements[i-1].End)))
		}
		fmt.Fprintf(&b, "  %3d %10s +%9s  %s\n", i, XidMillis(statement.Start.Sub(w.Start)),
			XidMillis(statement.End.Sub(statement.Start)), xidSQL(statement.SQL))
	}
	return b.String()
}

// XidReport is what one Measure saw.
type XidReport struct {
	// Windows are the operation's committed transactions that held an xid, in commit order: each
	// one a poll saw hold it, or whose own statements show it wrote (XidStatement.Wrote).
	Windows []XidWindow
	// Unsighted are the operation's committed transactions no poll saw hold an xid and whose
	// statements show no write of their own: nothing says they held one.
	Unsighted []XidTransaction
	// Unjudged are the operation's transactions that rolled back or were still open when the
	// operation returned.
	Unjudged []XidTransaction
	// Problems are the reasons the rig cannot judge the operation: its verdict would be about the
	// rig, not the code under test.
	Problems []string
	Duration time.Duration
	Polls    int
	// LongestPoll is the longest time between two polls' sends, how blind the poller was at its
	// worst.
	LongestPoll time.Duration
}

// xidWriteSQL is a statement that may assign an xid. It never decides that a transaction held one:
// it picks the window's first statement among those the polls leave possible (xidWindowOf). What a
// statement did assign is read off its result instead (xidAssigned).
var xidWriteSQL = regexp.MustCompile(`(?is)\b(insert\s+into|update\s+\S+\s+set|delete\s+from)\b|\bfor\s+(no\s+key\s+)?update\b|\bfor\s+(key\s+)?share\b|pg_current_xact_id\(\)`)

// XidAssigningSQL reports whether a statement may give its transaction a transaction id, read off
// its SQL alone (xidWriteSQL): an insert, update or delete, a select that takes a row lock, and a
// call of pg_current_xact_id(). It is exported for the guard of a transaction this rig measures
// nothing of - a room append, whose BEGIN and COMMIT go inside pipelines, so no transaction of it
// is seen here at all (docs.appendXidWindowFailure) - so that guard and this rig judge a statement by the
// one rule. A guard over queued statements has the SQL and nothing else: a statement queued into a
// pipeline is recorded before it runs, so no command tag says yet whether it touched a row, which
// is what xidAssigned reads for the statements this rig does see.
func XidAssigningSQL(sql string) bool { return xidWriteSQL.MatchString(sql) }

// xidRowLockSQL is a select that takes a row lock, which Postgres gives the transaction an xid for
// as it does a write.
var xidRowLockSQL = regexp.MustCompile(`(?is)\bfor\s+(no\s+key\s+update|update|key\s+share|share)\b`)

// xidForcedSQL is a statement that asks Postgres for the transaction's xid outright, which assigns
// one.
var xidForcedSQL = regexp.MustCompile(`(?i)pg_current_xact_id\(\)`)

// xidAssigned reports whether a statement's own result says it took a transaction id: an insert,
// update or delete that touched a row, a merge, a select that locked one, a copy that wrote one,
// or a call of pg_current_xact_id(). Postgres assigns an xid when a statement first changes or
// locks a row, so a statement that touched none - an update whose where clause matched nothing -
// took none, and the command tag's row count is what says so. The tag counts the statement's own
// rows and not a trigger's, so a statement that wrote nothing itself and whose trigger wrote is
// left to the poller, which sees an xid whichever write assigned it.
func xidAssigned(sql string, tag pgconn.CommandTag) bool {
	if xidForcedSQL.MatchString(sql) {
		return true
	}
	if strings.HasPrefix(tag.String(), "MERGE") {
		return true
	}
	switch {
	case tag.Insert(), tag.Update(), tag.Delete(), strings.HasPrefix(tag.String(), "COPY"):
		return tag.RowsAffected() > 0
	case tag.Select():
		return tag.RowsAffected() > 0 && xidRowLockSQL.MatchString(sql)
	}
	return false
}

// analyzeXidWindows splits statements into the operation's transactions and cuts each committed
// one that held an xid at its window (xidWindowOf).
func analyzeXidWindows(statements []XidStatement, polls []xidPoll, duration time.Duration) *XidReport {
	report := &XidReport{Duration: duration, Polls: len(polls)}
	for i := 1; i < len(polls); i++ {
		report.LongestPoll = max(report.LongestPoll, polls[i].sent.Sub(polls[i-1].sent))
	}
	byBackend := map[uint32][]XidStatement{}
	for _, statement := range statements {
		byBackend[statement.PID] = append(byBackend[statement.PID], statement)
	}
	var transactions []XidTransaction
	for pid, run := range byBackend {
		slices.SortFunc(run, func(a, b XidStatement) int { return a.Start.Compare(b.Start) })
		var open *XidTransaction
		for _, statement := range run {
			switch xidVerb(statement.SQL) {
			case "begin":
				if open != nil {
					transactions = append(transactions, *open)
				}
				open = &XidTransaction{PID: pid, Statements: []XidStatement{statement}}
			case "commit", "rollback":
				if open == nil {
					continue
				}
				open.Statements = append(open.Statements, statement)
				open.Committed = xidVerb(statement.SQL) == "commit"
				transactions = append(transactions, *open)
				open = nil
			default:
				if open != nil {
					open.Statements = append(open.Statements, statement)
				}
			}
		}
		if open != nil {
			transactions = append(transactions, *open)
		}
	}
	slices.SortFunc(transactions, func(a, b XidTransaction) int {
		return a.Statements[len(a.Statements)-1].End.Compare(b.Statements[len(b.Statements)-1].End)
	})
	for _, transaction := range transactions {
		if !slices.ContainsFunc(transaction.Statements, func(s XidStatement) bool { return s.Marked }) {
			continue
		}
		if !transaction.Committed {
			report.Unjudged = append(report.Unjudged, transaction)
			continue
		}
		begin := transaction.Statements[0].Start
		end := transaction.Statements[len(transaction.Statements)-1].End
		// A poll sent before BEGIN started could still be showing the xid of the transaction the
		// same connection ran before this one, so only a poll sent after it counts.
		for _, sample := range polls {
			if sample.sent.Before(begin) || sample.received.After(end) {
				continue
			}
			if slices.Contains(sample.holders, transaction.PID) {
				transaction.Sighted = sample.received
				break
			}
			transaction.Unseen = sample.sent
		}
		// A transaction whose statements show no write of their own and that no poll saw took no
		// xid to judge: an operation with no window at all is the report's own rig problem
		// (problems).
		if transaction.Sighted.IsZero() && xidFirstWrote(transaction) < 0 {
			report.Unsighted = append(report.Unsighted, transaction)
			continue
		}
		report.Windows = append(report.Windows, xidWindowOf(transaction))
	}
	return report
}

// xidWindowOf cuts transaction at its xid window and measures it. The window starts at the earlier
// of what the two sources say, and runs to the end of COMMIT.
//
// The polls say: the plan's rule starts the window at the last statement that began before the
// first poll that saw the xid answered. That poll answers a round trip after its snapshot, and on
// a busy box later still, so a statement or two may have begun meanwhile; the statement that
// assigned the xid is one that was still running after the last poll that saw none was sent. When
// a statement in that blind spot may assign an xid (xidWriteSQL), the window starts at the first
// such one instead, so a fast statement after the assigning one cannot hide the time between them.
// The polls bound that choice: text only picks among the statements they leave possible.
//
// The statements say, exactly: the first one whose own result shows it wrote rows (XidStatement
// .Wrote) held an xid from its start, whatever the polls saw. A write phase that is one batch can
// hold its xid for less than a poll interval, so a transaction the poller never saw is judged from
// this alone; a transaction it did see is judged from whichever source names the earlier statement,
// since both name a statement that already held the xid.
func xidWindowOf(transaction XidTransaction) XidWindow {
	first := 0
	if !transaction.Sighted.IsZero() {
		for i, statement := range transaction.Statements {
			if statement.Start.Before(transaction.Sighted) {
				first = i
			}
		}
		unseen := transaction.Unseen
		if unseen.IsZero() {
			unseen = transaction.Statements[0].Start
		}
		for i, statement := range transaction.Statements[1:max(first, 1)] {
			if statement.End.After(unseen) && xidWriteSQL.MatchString(statement.SQL) {
				first = i + 1
				break
			}
		}
	}
	if wrote := xidFirstWrote(transaction); wrote >= 0 && (transaction.Sighted.IsZero() || wrote < first) {
		first = wrote
	}
	window := XidWindow{Transaction: transaction, Statements: transaction.Statements[first:]}
	window.Start = window.Statements[0].Start
	window.End = window.Statements[len(window.Statements)-1].End
	for i, statement := range window.Statements {
		window.StatementTime += statement.End.Sub(statement.Start)
		if i == 0 {
			continue
		}
		gap := max(statement.Start.Sub(window.Statements[i-1].End), 0)
		window.GapTime += gap
		if gap > window.MaxGap {
			window.MaxGap = gap
			window.MaxGapAfter = i - 1
		}
	}
	return window
}

// xidFirstWrote indexes the transaction's first statement whose own result shows it wrote rows,
// and so held an xid from its start (XidStatement.Wrote); -1 when none did.
func xidFirstWrote(transaction XidTransaction) int {
	return slices.IndexFunc(transaction.Statements, func(s XidStatement) bool { return s.Wrote })
}

// xidVerb classifies a statement as one that opens or ends a transaction. A savepoint's "rollback
// to savepoint" ends nothing.
func xidVerb(sql string) string {
	verb := strings.ToLower(strings.TrimSpace(sql))
	switch {
	case strings.HasPrefix(verb, "begin"):
		return "begin"
	case verb == "commit":
		return "commit"
	case verb == "rollback":
		return "rollback"
	}
	return ""
}

func xidSQL(sql string) string {
	sql = strings.Join(strings.Fields(sql), " ")
	if len(sql) > xidSQLWidth {
		sql = sql[:xidSQLWidth]
	}
	return sql
}

// XidMillis formats d as the rig's reports do: milliseconds to three places.
func XidMillis(d time.Duration) string {
	return fmt.Sprintf("%.3f ms", float64(d)/float64(time.Millisecond))
}

// problems are the report's rig problems: Problems, and a report that judged no window, since
// every operation the rig measures holds an xid: none that judged none wrote a row a statement's
// result showed, and no poll saw one hold an xid, so either it made no write or the wrong
// transaction was marked.
func (r *XidReport) problems() []string {
	problems := r.Problems
	if len(r.Windows) == 0 {
		problems = append(slices.Clone(problems), fmt.Sprintf(
			"no transaction of the operation held an xid: none wrote a row a statement's result showed and no poll saw one hold an xid (%d polls, %d unsighted, %d unjudged transactions); the rig judged nothing",
			r.Polls, len(r.Unsighted), len(r.Unjudged)))
	}
	return problems
}

// Err is the report's verdict on what it saw: nil when the rig judged a window, and a rig problem
// otherwise, worded so a red run cannot be mistaken for a finding about the code. The window's
// shape is AssertXidWindows' to judge, against the shape the measurement declares.
func (r *XidReport) Err() error {
	if problems := r.problems(); len(problems) > 0 {
		return fmt.Errorf("XID RIG PROBLEM (not a finding about the code): %s", strings.Join(problems, "; "))
	}
	return nil
}

// XidShape is what the windows of a measured operation must hold, which every measurement
// declares: the most statements one of its windows may run while it holds its transaction id,
// and what those statements are, for a failure to quote. A count of statements is a reading of a
// window no scheduling can move, so the rig holds every window to it in every build.
//
// The declaration is a parameter rather than a default so that a window test cannot be written
// without it: a measurement that declares no shape does not compile, and one that declares an
// empty shape fails as a rig problem.
type XidShape struct {
	// Statements is the most statements one window may hold.
	Statements int
	// Want names them as the failure quotes them.
	Want string
}

// XidBatchedWindow is the shape of a route whose write phase is one pipelined batch: that batch
// and the COMMIT ending it, and nothing else. It is what the plan asks of every route that
// queues its writes.
var XidBatchedWindow = XidShape{Statements: 2, Want: "the write phase's one batch and its COMMIT"}

// XidWindowOf is the shape of an operation whose window holds statements of its own beside that
// commit - a route that writes a row inline, or a background pass that writes one row per item -
// with statements the most it may hold and want naming them.
func XidWindowOf(statements int, want string) XidShape {
	return XidShape{Statements: statements, Want: want}
}

// AssertXidWindows logs every window the report judged, so a run quotes its window length and
// largest gap whichever way it goes, then fails t when a window holds more than shape allows or
// the rig could not judge the operation. Neither reads a clock.
func AssertXidWindows(t testing.TB, report *XidReport, shape XidShape) {
	t.Helper()
	t.Logf("xid rig: operation took %s, %d polls, longest poll interval %s, %d window(s), %d committed transaction(s) never seen with an xid, %d unjudged",
		XidMillis(report.Duration), report.Polls, XidMillis(report.LongestPoll), len(report.Windows), len(report.Unsighted), len(report.Unjudged))
	for _, window := range report.Windows {
		t.Logf("xid rig: %s", window.Summary())
	}
	if shape.Statements < 1 || shape.Want == "" {
		t.Fatalf("XID RIG PROBLEM (not a finding about the code): the measurement declared no window shape (%+v)", shape)
	}
	for _, window := range report.Windows {
		if len(window.Statements) > shape.Statements {
			t.Errorf("XID WINDOW VIOLATION (INFRA-636 window shape) %s\n  the transaction ran %d statements inside its xid window, want at most %d, %s: a read it runs there holds back every reader's snapshot\n%s",
				window.Summary(), len(window.Statements), shape.Statements, shape.Want, window.Detail())
		}
	}
	if err := report.Err(); err != nil {
		t.Fatal(err)
	}
}

// xidWords is the load harness's vocabulary (packages/envoy/loadtest/seed.go), so the fixture
// reads like the documents the load reproduction measured.
var xidWords = strings.Fields(`the outbox publishes each committed event to its issue topic and every session that
watches the issue receives it within a second while the listener keeps interests in a key value bucket
dispatch reads issues documents comments and asks from postgres through a shared pool of connections
a reviewer anchors a comment to a line of the specification and the author answers with a new version
latency throughput memory goroutines profile scaling knee saturation connection queue lock contention`)

func xidSentence(r *rand.Rand, n int) string {
	words := make([]string, n)
	for i := range words {
		words[i] = xidWords[r.IntN(len(xidWords))]
	}
	return strings.Join(words, " ")
}

// XidSpec is the xid window tests' fixture document: a table-heavy spec of about 40 KB, built as
// the load harness builds its large specs (specMarkdown) - sections of prose, each with an
// eighteen-row, six-column table whose every row carries a unique requirement cell an anchor can
// quote - with one "Revision token r0" line an edit can bump. It answers the markdown and its
// requirement cells in document order; the same seed gives the same document.
func XidSpec(project string, seed uint64) (string, []string) {
	r := rand.New(rand.NewPCG(seed, 636))
	var b strings.Builder
	var quotes []string
	fmt.Fprintf(&b, "# Spec for %s\n\nRevision token r0\n\n", project)
	row, section := 0, 0
	for b.Len() < 40000 {
		section++
		fmt.Fprintf(&b, "## Section %d\n\n%s.\n\n%s.\n\n", section, xidSentence(r, 40), xidSentence(r, 30))
		b.WriteString("| Id | Requirement | Owner | Status | Evidence | Notes |\n|---|---|---|---|---|---|\n")
		for range 18 {
			row++
			quote := fmt.Sprintf("Requirement %s-R%d holds", project, row)
			quotes = append(quotes, quote)
			fmt.Fprintf(&b, "| R%d | %s | team-%d | open | %s | %s |\n", row, quote, r.IntN(9), xidSentence(r, 6), xidSentence(r, 5))
		}
		b.WriteString("\n")
	}
	return b.String(), quotes
}
