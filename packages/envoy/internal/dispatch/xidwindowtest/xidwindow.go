//go:build testhooks

package xidwindowtest

import (
	"context"
	"fmt"
	"math/rand/v2"
	"regexp"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/poolguard"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

const XidMaxGap = 5 * time.Millisecond

const XidFaultGap = 20 * time.Millisecond

func XidJudgesGaps() bool { return XidNoGapJudgment() == "" }

const xidPollInterval = 500 * time.Microsecond

const xidSQLWidth = 100

type xidMarkKey struct{}

type xidSpanKey struct{}

func MarkXid(ctx context.Context) context.Context {
	return context.WithValue(poolguard.WithTransactionTracking(ctx), xidMarkKey{}, true)
}

func markedXid(ctx context.Context) bool {
	marked, _ := ctx.Value(xidMarkKey{}).(bool)
	return marked
}

type XidStatement struct {
	PID                  uint32
	Start                time.Time
	End                  time.Time
	SQL                  string
	Marked               bool
	Wrote                bool
	started, ended       xidThreadClock
	startedIRQ, endedIRQ xidSoftirqReading
	locked               int
	unheldMemory         string
}

type xidThreadClock struct {
	thread int
	at     time.Time
	ran    time.Duration
	waited time.Duration
}

func (c xidThreadClock) stamp() time.Time {
	if c.thread == 0 {
		return time.Now()
	}
	return c.at
}

type XidTracer struct {
	mu         sync.Mutex
	recording  atomic.Bool
	recordOnly atomic.Bool
	spans      []*xidSpan
	blind      time.Duration
	locked     map[uint32]xidHeldThread
}

type xidHeldThread struct {
	thread  int
	release func()
}

func (h xidHeldThread) gapThread() int {
	if h.release == nil {
		return 0
	}
	return h.thread
}

func NewXidTracer() *XidTracer { return &XidTracer{} }

func (x *XidTracer) BlindPoller(d time.Duration) {
	x.mu.Lock()
	defer x.mu.Unlock()
	x.blind = d
}

type xidSpan struct {
	statement XidStatement
	sql       []string
	recorded  bool
	bare      bool
	ends      bool
	done      atomic.Bool
}

func (x *XidTracer) begin(ctx context.Context, conn *pgx.Conn, sql string) context.Context {
	if !x.recording.Load() {
		if x.recordOnly.Load() {
			return x.beginRecordOnly(ctx, conn, sql)
		}
		pid := conn.PgConn().PID()
		if verb := xidVerb(sql); verb == "commit" || verb == "rollback" {
			x.unlockTransaction(pid)
		}
		return context.WithValue(ctx, xidSpanKey{}, &xidSpan{statement: XidStatement{PID: pid, SQL: sql}})
	}
	started := readXidThreadClock()
	start := started.stamp()
	startedIRQ := readXidSoftirqs()
	pid := conn.PgConn().PID()
	verb := xidVerb(sql)
	marked := markedXid(ctx)
	var unheldMemory string
	if verb == "begin" && marked {
		unheldMemory = x.lockTransaction(pid)
	}
	span := &xidSpan{recorded: true, ends: verb == "commit" || verb == "rollback", statement: XidStatement{
		PID: pid, Start: start, SQL: sql, Marked: marked, started: started, startedIRQ: startedIRQ,
		unheldMemory: unheldMemory,
	}}
	x.mu.Lock()
	span.statement.locked = x.locked[pid].gapThread()
	x.spans = append(x.spans, span)
	x.mu.Unlock()
	return context.WithValue(ctx, xidSpanKey{}, span)
}

func (x *XidTracer) beginRecordOnly(ctx context.Context, conn *pgx.Conn, sql string) context.Context {
	verb := xidVerb(sql)
	span := &xidSpan{recorded: true, bare: true, ends: verb == "commit" || verb == "rollback", statement: XidStatement{
		PID: conn.PgConn().PID(), Start: time.Now(), SQL: sql, Marked: markedXid(ctx),
	}}
	x.mu.Lock()
	x.spans = append(x.spans, span)
	x.mu.Unlock()
	return context.WithValue(ctx, xidSpanKey{}, span)
}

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
	if span.bare {
		span.statement.End = time.Now()
	} else {
		span.statement.endedIRQ = readXidSoftirqs()
		span.statement.ended = readXidThreadClock()
		span.statement.End = span.statement.ended.stamp()
	}
	span.done.Store(true)
	if span.ends {
		x.unlockTransaction(span.statement.PID)
	}
}

func (x *XidTracer) lockTransaction(pid uint32) (unheld string) {
	runtime.LockOSThread()
	held := xidHeldThread{thread: xidThread()}
	if XidJudgesGaps() {
		if release, ok := xidHoldThread(); !ok {
			release()
		} else if unwatch, ok := xidWatchThreadClock(); !ok {
			release()
		} else {
			held.release = func() {
				unwatch()
				release()
			}
		}
		if unheld = xidHoldWindowMemory(); unheld != "" && held.release != nil {
			held.release()
			held.release = nil
		}
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if x.locked == nil {
		x.locked = map[uint32]xidHeldThread{}
	}
	x.locked[pid] = held
	return unheld
}

func (x *XidTracer) unlockTransaction(pid uint32) {
	x.mu.Lock()
	held, ok := x.locked[pid]
	mine := ok && held.thread == xidThread()
	if mine {
		delete(x.locked, pid)
	}
	x.mu.Unlock()
	if mine {
		if held.release != nil {
			held.release()
		}
		runtime.UnlockOSThread()
	}
}

func (x *XidTracer) openWindow(ctx context.Context) {
	if !poolguard.InXidWindow(ctx) {
		poolguard.OpenXidWindow(ctx)
	}
}

func (x *XidTracer) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	return x.begin(ctx, conn, data.SQL)
}

func (x *XidTracer) TraceQueryEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	x.end(ctx, data.CommandTag)
}

func (x *XidTracer) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	ctx = x.begin(ctx, conn, "batch")
	if span, ok := ctx.Value(xidSpanKey{}).(*xidSpan); ok && data.Batch != nil {
		for _, queued := range data.Batch.QueuedQueries {
			span.sql = append(span.sql, queued.SQL)
		}
	}
	return ctx
}

func (x *XidTracer) TraceBatchQuery(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchQueryData) {
	if span, ok := ctx.Value(xidSpanKey{}).(*xidSpan); ok && xidAssigned(data.SQL, data.CommandTag) {
		span.statement.Wrote = true
		x.openWindow(ctx)
	}
}

func (x *XidTracer) TraceBatchEnd(ctx context.Context, _ *pgx.Conn, _ pgx.TraceBatchEndData) {
	x.end(ctx, pgconn.CommandTag{})
}

func (x *XidTracer) TraceCopyFromStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceCopyFromStartData) context.Context {
	return x.begin(ctx, conn, "copy "+data.TableName.Sanitize())
}

func (x *XidTracer) TraceCopyFromEnd(ctx context.Context, _ *pgx.Conn, data pgx.TraceCopyFromEndData) {
	x.end(ctx, data.CommandTag)
}

type XidTransaction struct {
	PID        uint32
	Statements []XidStatement
	Committed  bool
	Sighted    time.Time
	Unseen     time.Time
}

type XidWindow struct {
	Transaction   XidTransaction
	Statements    []XidStatement
	Spans         []XidGap
	Start, End    time.Time
	StatementTime time.Duration
	UnreadTime    time.Duration
	Gaps          []XidGap
	GapTime       time.Duration
	MaxGap        time.Duration
	MaxGapAfter   int
}

func (w XidWindow) Length() time.Duration { return w.End.Sub(w.Start) }

func (w XidWindow) Violations() []string {
	if !XidJudgesGaps() {
		return nil
	}
	var broken []string
	var held time.Duration
	for i, gap := range w.Gaps {
		hold := gap.SoftirqHold()
		held += hold
		if gap.Made() <= gap.Bound() {
			continue
		}
		over := XidMillis(XidMaxGap)
		if hold > 0 {
			over = fmt.Sprintf("%s: the %s bound and %s its CPU's device softirqs may hold", XidMillis(gap.Bound()), XidMillis(XidMaxGap), XidMillis(hold))
		}
		broken = append(broken, fmt.Sprintf("a statement-free gap of %s (over %s) follows statement %d: %s",
			XidMillis(gap.Made()), over, i, xidSQL(w.Statements[i].SQL)))
	}
	held = min(held, XidSoftirqGapHold)
	if w.GapTime > w.StatementTime+held {
		also := ""
		if held > 0 {
			also = fmt.Sprintf(" and the %s their CPU's device softirqs may hold", XidMillis(held))
		}
		broken = append(broken, fmt.Sprintf("its gaps take %s, more than its statements' %s%s",
			XidMillis(w.GapTime), XidMillis(w.StatementTime), also))
	}
	return broken
}

func xidRuntimeWaitProblem(w XidWindow) string {
	if len(w.Violations()) > 0 {
		return ""
	}
	counted := w
	counted.Gaps = slices.Clone(w.Gaps)
	counted.GapTime = 0
	var waits []string
	for i := range counted.Gaps {
		gap := &counted.Gaps[i]
		if gap.GoRunnable > 0 {
			waits = append(waits, fmt.Sprintf("%s in the gap after statement %d", XidMillis(gap.GoRunnable), i))
		}
		gap.GoRunnable = 0
		counted.GapTime += gap.Made()
	}
	broken := counted.Violations()
	if len(waits) == 0 || len(broken) == 0 {
		return ""
	}
	return fmt.Sprintf("UNKNOWN: backend %d's window (%s) keeps D6 only if its goroutine's waits on the runtime - %s - are the machine's; the operation's own goroutines may have held every P, and the trace cannot show that a P was free, so the rig cannot tell whose they were. Counted as the code's, %s",
		w.Transaction.PID, xidSQL(w.Statements[0].SQL), strings.Join(waits, ", "), strings.Join(broken, "; "))
}

func xidPastTraceProblem(w XidWindow, reading *xidTraceReading) string {
	if reading == nil {
		return ""
	}
	past := reading.pastEnd(w.End)
	if past <= 0 {
		return ""
	}
	return fmt.Sprintf("UNKNOWN: backend %d's window (%s) ends %s past the execution trace's last event: the trace stopped before the window did, so the rig did not see its goroutine's states to its end",
		w.Transaction.PID, xidSQL(w.Statements[0].SQL), XidMillis(past))
}

func (w XidWindow) Summary() string {
	var largest XidGap
	if len(w.Gaps) > 0 {
		largest = w.Gaps[w.MaxGapAfter]
	}
	return fmt.Sprintf("backend %d: xid window %s, %d statements taking %s, gaps %s, largest gap %s after statement %d (%s on the clock, %s of it waiting for a CPU) (%s)",
		w.Transaction.PID, XidMillis(w.Length()), len(w.Statements), XidMillis(w.StatementTime), XidMillis(w.GapTime),
		XidMillis(w.MaxGap), w.MaxGapAfter, XidMillis(largest.Clock), XidMillis(largest.Runnable), xidSQL(w.Statements[w.MaxGapAfter].SQL))
}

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
			gap := w.Gaps[i-1]
			flag := ""
			switch made, hold := gap.Made(), gap.SoftirqHold(); {
			case !XidJudgesGaps() || made <= XidMaxGap:
			case made > gap.Bound():
				flag = "  <-- over " + XidMillis(gap.Bound())
			default:
				flag = fmt.Sprintf("  (over %s, within the %s its CPU's device softirqs may hold)", XidMillis(XidMaxGap), XidMillis(hold))
			}
			read := "its thread's clocks unread"
			if gap.Read {
				read = fmt.Sprintf("ran %s, off a CPU %s, waiting for one %s; its goroutine waited %s on the runtime, %s on what it asked for and %s in system calls",
					XidMillis(gap.Ran), XidMillis(gap.Asleep()), XidMillis(gap.Runnable),
					XidMillis(gap.GoRunnable), XidMillis(gap.GoWaiting), XidMillis(gap.GoSyscall))
			}
			softirqs := "; its CPU's softirqs uncounted"
			if gap.Counted {
				softirqs = fmt.Sprintf("; its CPU %d ran %s", gap.SoftirqCPU, gap.Softirqs)
			}
			fmt.Fprintf(&b, "      gap %10s  (%s on the clock: %s%s)%s\n", XidMillis(gap.Made()), XidMillis(gap.Clock), read, softirqs, flag)
		}
		fmt.Fprintf(&b, "  %3d %10s +%9s  %s\n", i, XidMillis(statement.Start.Sub(w.Start)),
			XidMillis(statement.End.Sub(statement.Start)), xidSQL(statement.SQL))
	}
	return b.String()
}

type XidReport struct {
	Windows     []XidWindow
	Unsighted   []XidTransaction
	Unjudged    []XidTransaction
	Problems    []string
	Duration    time.Duration
	Polls       int
	LongestPoll time.Duration
}

var xidWriteSQL = regexp.MustCompile(`(?is)\b(insert\s+into|update\s+\S+\s+set|delete\s+from)\b|\bfor\s+(no\s+key\s+)?update\b|\bfor\s+(key\s+)?share\b|pg_current_xact_id\(\)`)

func XidAssigningSQL(sql string) bool { return xidWriteSQL.MatchString(sql) }

var xidRowLockSQL = regexp.MustCompile(`(?is)\bfor\s+(no\s+key\s+update|update|key\s+share|share)\b`)

var xidForcedSQL = regexp.MustCompile(`(?i)pg_current_xact_id\(\)`)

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

func xidTransactionsOf(statements []XidStatement) []XidTransaction {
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
	return transactions
}

func analyzeXidWindows(statements []XidStatement, polls []xidPoll, duration time.Duration, reading *xidTraceReading) *XidReport {
	report := &XidReport{Duration: duration, Polls: len(polls)}
	for i := 1; i < len(polls); i++ {
		report.LongestPoll = max(report.LongestPoll, polls[i].sent.Sub(polls[i-1].sent))
	}
	for _, transaction := range xidTransactionsOf(statements) {
		if !slices.ContainsFunc(transaction.Statements, func(s XidStatement) bool { return s.Marked }) {
			continue
		}
		if !transaction.Committed {
			report.Unjudged = append(report.Unjudged, transaction)
			continue
		}
		begin := transaction.Statements[0].Start
		end := transaction.Statements[len(transaction.Statements)-1].End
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
		if transaction.Sighted.IsZero() && xidFirstWrote(transaction) < 0 {
			report.Unsighted = append(report.Unsighted, transaction)
			continue
		}
		window := xidWindowOf(transaction, reading)
		if XidJudgesGaps() {
			strict := window
			strict.StatementTime -= window.UnreadTime
			waitProblem := xidRuntimeWaitProblem(strict)
			holdsUnread := waitProblem == "" && len(strict.Violations()) == 0
			unheld := transaction.Statements[0].unheldMemory
			if unheld != "" && len(window.Gaps) > 0 {
				report.Problems = append(report.Problems, fmt.Sprintf(
					"UNKNOWN: backend %d's window (%s) was read off no thread's clocks: at the transaction's BEGIN the rig could not hold the process's memory still (xidHoldWindowMemory): %s",
					transaction.PID, xidSQL(window.Statements[0].SQL), unheld))
			}
			for i, gap := range window.Gaps {
				switch {
				case unheld != "", !gap.Read && holdsUnread:
				case !gap.Read:
					report.Problems = append(report.Problems, fmt.Sprintf(
						"the gap after statement %d of backend %d's window (%s) was not read off one thread's clocks on both sides: the transaction's goroutine was not locked to its thread from its BEGIN (a BEGIN the operation's marked context did not send), the rig could not hold that thread out of NUMA balancing (xidHoldThread), the rig could not open that thread's schedstat at its BEGIN (xidWatchThreadClock), a read of the thread's clocks at one of the gap's ends found the thread switched out in each of its tries (readXidThreadClock, xidClockTries), or another goroutine sent its statements",
						i, transaction.PID, xidSQL(window.Statements[i].SQL)))
				case !gap.Traced:
					report.Problems = append(report.Problems, fmt.Sprintf(
						"the gap after statement %d of backend %d's window (%s) was not read off the execution trace: the trace shows no goroutine running on the transaction's thread by the gap's start",
						i, transaction.PID, xidSQL(window.Statements[i].SQL)))
				}
			}
			for i, span := range window.Spans {
				switch {
				case len(window.Gaps) == 0, unheld != "", !span.Read && holdsUnread:
				case !span.Read:
					report.Problems = append(report.Problems, fmt.Sprintf(
						"statement %d of backend %d's window (%s) was not read off one thread's clocks at its start and end, for one of the causes an unread gap has (readXidThreadClock, xidClockTries), so rule 2 would weigh the window's gaps against its time on the clock, which a loaded machine stretches",
						i, transaction.PID, xidSQL(window.Statements[i].SQL)))
				case !span.Traced:
					report.Problems = append(report.Problems, fmt.Sprintf(
						"statement %d of backend %d's window (%s) was not read off the execution trace: the trace shows no goroutine running on the transaction's thread by its start, so rule 2 would count the runtime's wait inside it as the code's",
						i, transaction.PID, xidSQL(window.Statements[i].SQL)))
				}
			}
			if problem := xidPastTraceProblem(window, reading); problem != "" {
				report.Problems = append(report.Problems, problem)
			} else if waitProblem != "" {
				report.Problems = append(report.Problems, waitProblem)
			}
		}
		report.Windows = append(report.Windows, window)
	}
	return report
}

func xidWindowOf(transaction XidTransaction, reading *xidTraceReading) XidWindow {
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
		span := statement.span(reading)
		window.Spans = append(window.Spans, span)
		spent := max(span.Made()-statement.startedIRQ.cost-statement.endedIRQ.cost, 0)
		window.StatementTime += spent
		if !span.Read {
			window.UnreadTime += spent
		}
		if i == 0 {
			continue
		}
		measured := xidGapBetween(window.Statements[i-1], statement, reading)
		window.Gaps = append(window.Gaps, measured)
		gap := measured.Made()
		window.GapTime += gap
		if gap > window.MaxGap {
			window.MaxGap = gap
			window.MaxGapAfter = i - 1
		}
	}
	return window
}

func xidFirstWrote(transaction XidTransaction) int {
	return slices.IndexFunc(transaction.Statements, func(s XidStatement) bool { return s.Wrote })
}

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

func XidMillis(d time.Duration) string {
	return fmt.Sprintf("%.3f ms", float64(d)/float64(time.Millisecond))
}

func (r *XidReport) problems() []string {
	problems := r.Problems
	if len(r.Windows) == 0 {
		problems = append(slices.Clone(problems), fmt.Sprintf(
			"no transaction of the operation held an xid: none wrote a row a statement's result showed and no poll saw one hold an xid (%d polls, %d unsighted, %d unjudged transactions); the rig judged nothing",
			r.Polls, len(r.Unsighted), len(r.Unjudged)))
	}
	return problems
}

func (r *XidReport) Err() error {
	var b strings.Builder
	for _, window := range r.Windows {
		if broken := window.Violations(); len(broken) > 0 {
			fmt.Fprintf(&b, "XID WINDOW VIOLATION (INFRA-636 D6) %s\n  %s\n%s", window.Summary(), strings.Join(broken, "\n  "), window.Detail())
		}
	}
	if problems := r.problems(); len(problems) > 0 {
		if b.Len() > 0 {
			return fmt.Errorf("XID RIG PROBLEM: %s\nand a window broke D6:\n%s", strings.Join(problems, "; "), b.String())
		}
		return fmt.Errorf("XID RIG PROBLEM (not a finding about the code): %s", strings.Join(problems, "; "))
	}
	if b.Len() > 0 {
		return fmt.Errorf("%s", b.String())
	}
	return nil
}

type XidShape struct {
	Statements int
	Want       string
}

var XidBatchedWindow = XidShape{Statements: 2, Want: "the write phase's one batch and its COMMIT"}

func XidWindowOf(statements int, want string) XidShape {
	return XidShape{Statements: statements, Want: want}
}

func AssertXidWindows(t testing.TB, report *XidReport, shape XidShape) {
	t.Helper()
	if reason := XidNoGapJudgment(); reason != "" {
		t.Logf("xid rig: this run judges window shape alone, not statement-free gaps: %s", reason)
	}
	t.Logf("xid rig: operation took %s, %d polls, longest poll interval %s, %d window(s), %d committed transaction(s) never seen with an xid, %d unjudged",
		XidMillis(report.Duration), report.Polls, XidMillis(report.LongestPoll), len(report.Windows), len(report.Unsighted), len(report.Unjudged))
	for _, window := range report.Windows {
		t.Logf("xid rig: %s", window.Summary())
		if XidJudgesGaps() && window.UnreadTime > 0 {
			t.Logf("xid rig: backend %d: %s of its statements' time was not read off its thread's clocks",
				window.Transaction.PID, XidMillis(window.UnreadTime))
		}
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
		if len(report.problems()) > 0 {
			t.Fatal(err)
		}
		t.Error(err)
	}
}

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
