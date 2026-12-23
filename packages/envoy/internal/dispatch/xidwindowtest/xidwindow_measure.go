package xidwindowtest

import (
	"context"
	"math"
	"runtime"
	"runtime/debug"
	"runtime/trace"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type xidPoll struct {
	sent     time.Time
	received time.Time
	holders  []uint32
}

// Measure runs operation while it records every statement and polls which backends hold an xid,
// and answers the xid windows of the transactions operation's marked context ran (MarkXid). pool
// is the pool under test; the poller dials a connection of its own from its configuration,
// untraced, so it never waits for one of the pool's. operation runs on its caller's goroutine with
// idle Ps beside it (runWithIdlePs) and the collector held off (runWithoutCollector). Measures run
// one at a time (xidMeasuring), each in a test that runs alone in the process: a Measure in a
// parallel test, or in a subtest of one, fails before it measures (requireMeasuredAlone). A test
// that judges no window, only the statements its operation ran, records them with Record, which
// claims none of this.
//
// A run that sets XidRequireGapsEnv and cannot judge gaps fails here, naming why
// (xidUnjudgedGapsProblem, as RequireXidGapJudgment fails), instead of judging the window's shape
// alone; and a run that judges gaps fails here if an execution trace is already running, since the
// rig takes one of its own.
func (x *XidTracer) Measure(t testing.TB, pool *store.Pool, operation func()) *XidReport {
	t.Helper()
	requireMeasuredAlone(t)
	xidMeasuring.Lock()
	defer xidMeasuring.Unlock()
	if problem := xidUnjudgedGapsProblem(); problem != "" {
		t.Fatal(problem)
	}
	if XidJudgesGaps() && trace.IsEnabled() {
		t.Fatalf("XID RIG PROBLEM (not a finding about the code): an execution trace is already running - go test -trace takes one for the whole test binary - and the runtime runs one at a time, so the rig cannot take the trace it reads the runtime's own waits off; run the xid window tests without go test -trace")
	}

	ctx := context.Background()
	config := pool.Config().ConnConfig.Copy()
	config.Tracer = nil
	conn, err := pgx.ConnectConfig(ctx, config)
	if err != nil {
		t.Fatalf("xid rig: open the poll connection: %v", err)
	}
	defer conn.Close(ctx)
	const holdersQuery = `
		select pid from pg_stat_activity
		where datname = current_database() and backend_xid is not null and pid <> pg_backend_pid()`
	poll := func() (xidPoll, error) {
		sample := xidPoll{sent: time.Now()}
		rows, err := conn.Query(ctx, holdersQuery)
		if err != nil {
			return sample, err
		}
		holders, err := pgx.CollectRows(rows, pgx.RowTo[uint32])
		sample.received = time.Now()
		sample.holders = holders
		return sample, err
	}
	if _, err := poll(); err != nil {
		t.Fatalf("xid rig: poll pg_stat_activity: %v", err)
	}

	x.mu.Lock()
	x.spans = nil
	blind := x.blind
	x.mu.Unlock()
	x.recording.Store(true)

	stop := make(chan struct{})
	var polls []xidPoll
	var pollErr error
	polled := make(chan struct{})
	go func() {
		defer close(polled)
		if blind > 0 {
			select {
			case <-stop:
				return
			case <-time.After(blind):
			}
		}
		for {
			sample, err := poll()
			if err != nil {
				pollErr = err
				return
			}
			polls = append(polls, sample)
			select {
			case <-stop:
				return
			default:
			}
			if wait := xidPollInterval - time.Since(sample.sent); wait > 0 {
				time.Sleep(wait)
			}
		}
	}()
	endCapture := sync.OnceFunc(func() {
		close(stop)
		<-polled
		x.recording.Store(false)
	})
	dropOpenClocks := sync.OnceFunc(func() {
		x.mu.Lock()
		defer x.mu.Unlock()
		for _, held := range x.locked {
			xidDropThreadClock(held.thread)
		}
	})
	defer dropOpenClocks()
	defer endCapture()

	var traced *xidTrace
	defer func() {
		if traced != nil {
			traced.stop()
		}
	}()
	var started, finished time.Time
	var statements []XidStatement
	runWithIdlePs(func() {
		runWithoutCollector(func() {
			if XidJudgesGaps() {
				var err error
				if traced, err = startXidTrace(); err != nil {
					t.Fatalf("XID RIG PROBLEM (not a finding about the code): start the execution tracer, which the rig reads the runtime's own waits off: %v", err)
				}
			}
			started = time.Now()
			operation()
			finished = time.Now()
			endCapture()
			statements = x.doneStatements()
			if traced != nil {
				trace.Log(context.Background(), "xid", "the rig copied the capture's statements")
			}
			dropOpenClocks()
		})
	})
	if traced != nil {
		traced.stop()
	}
	if pollErr != nil {
		t.Fatalf("xid rig: poll pg_stat_activity: %v", pollErr)
	}
	var reading *xidTraceReading
	if traced != nil {
		var err error
		if reading, err = traced.read(); err != nil {
			t.Fatalf("XID RIG PROBLEM (not a finding about the code): %v", err)
		}
	}
	return analyzeXidWindows(statements, polls, finished.Sub(started), reading)
}

// Record runs operation while it records every statement the traced pool's backends run, and
// answers the committed transactions operation's marked context ran (MarkXid): each one that holds
// a marked statement and committed, with every statement its backend ran from BEGIN through
// COMMIT, in the order their COMMITs ended (xidTransactionsOf). A transaction that rolled back, or
// was still open when operation returned, is not among them. It is for a test that reads which
// statements a transaction ran, in what order and in which round trips, and judges no window, so
// it builds no XidReport. It leaves the process alone: unlike Measure it does not require its test
// to run alone, runs no poller of pg_stat_activity, locks no thread and reads no thread's clocks
// (beginRecordOnly), holds no memory, takes no execution trace, and leaves GOMAXPROCS and the
// collector as they are. So it runs in a parallel test, and Records on different tracers may run
// at once.
//
// A tracer records one capture at a time: a Record on a tracer that already records, through
// another Record or a Measure, fails before it records. A Measure must not start on a tracer
// while a Record runs on it either; a Measure runs alone in the process, so no test that keeps
// that rule meets one.
func (x *XidTracer) Record(t testing.TB, operation func()) []XidTransaction {
	t.Helper()
	x.mu.Lock()
	busy := x.recording.Load() || x.recordOnly.Load()
	if !busy {
		x.spans = nil
		x.recordOnly.Store(true)
	}
	x.mu.Unlock()
	if busy {
		t.Fatal("XID RIG PROBLEM (not a finding about the code): Record started on a tracer that is already recording, through another Record or a Measure; a tracer records one capture at a time")
	}
	endCapture := sync.OnceFunc(func() { x.recordOnly.Store(false) })
	defer endCapture()
	operation()
	endCapture()
	var committed []XidTransaction
	for _, transaction := range xidTransactionsOf(x.doneStatements()) {
		if transaction.Committed && slices.ContainsFunc(transaction.Statements, func(s XidStatement) bool { return s.Marked }) {
			committed = append(committed, transaction)
		}
	}
	return committed
}

func (x *XidTracer) doneStatements() []XidStatement {
	x.mu.Lock()
	spans := x.spans
	x.spans = nil
	x.mu.Unlock()
	statements := make([]XidStatement, 0, len(spans))
	for _, span := range spans {
		if span.done.Load() {
			statements = append(statements, span.statement)
		}
	}
	return statements
}

var xidMeasuring sync.Mutex

const xidMeasuringEnv = "DISPATCH_XID_MEASURING"

func requireMeasuredAlone(t testing.TB) {
	t.Helper()
	if refused := setenvRefusal(t); refused != nil {
		t.Fatalf("XID RIG PROBLEM (not a finding about the code): Measure needs its test to run alone in the process, and this test or one it runs under called t.Parallel (%v); remove that t.Parallel", refused)
	}
}

func setenvRefusal(t testing.TB) (refused any) {
	defer func() { refused = recover() }()
	t.Setenv(xidMeasuringEnv, "1")
	return nil
}

const xidIdlePs = 64

func runWithIdlePs(operation func()) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(runtime.GOMAXPROCS(0) + xidIdlePs))
	operation()
}

func runWithoutCollector(operation func()) {
	limit := debug.SetMemoryLimit(math.MaxInt64)
	defer debug.SetMemoryLimit(limit)
	percent := debug.SetGCPercent(-1)
	defer debug.SetGCPercent(percent)
	runtime.GC()
	operation()
}
