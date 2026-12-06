package storetest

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

// xidPoll is one read of pg_stat_activity: sent when the query left, received when its answer
// came back, and the backends that held an xid in the snapshot taken between the two.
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
	return x.measure(t, pool, "", operation)
}

// MeasureFromStatement judges committed transactions of the marked operation from the first
// execution of openingSQL through COMMIT, whether or not they took an xid. When pgx sends the
// opener first in a batch, the rig counts that batch as one statement, as in an xid window.
func (x *XidTracer) MeasureFromStatement(t testing.TB, pool *store.Pool, openingSQL string, operation func()) *XidReport {
	t.Helper()
	if openingSQL == "" {
		t.Fatal("xid rig: no opening statement specified")
	}
	return x.measure(t, pool, openingSQL, operation)
}

func (x *XidTracer) measure(t testing.TB, pool *store.Pool, openingSQL string, operation func()) *XidReport {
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
	// The first poll prepares the statement, so no later one pays for it.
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
	// The capture ends however operation leaves: a t.Fatalf inside it exits through the deferred
	// calls alone. Left running, the poller would query a connection Measure's defer closes, the
	// tracer would go on recording, and the execution tracer would stay on, so the next Measure in
	// the process could not start its own (TestAStoppedMeasureLeavesTheNextItsOwnTrace). A
	// transaction the stop left open leaves its thread's clock open too, which dropOpenClocks
	// drops (xidDropThreadClock), so that no later thread the kernel gives the same id reads it.
	// dropOpenClocks is deferred after conn.Close and endCapture after dropOpenClocks, so on such
	// an exit endCapture runs first and dropOpenClocks next; the execution tracer's stop is
	// deferred after endCapture, so it runs before both.
	endCapture := sync.OnceFunc(func() {
		close(stop)
		<-polled
		x.recording.Store(false)
	})
	// dropOpenClocks drops the clock of every transaction still open. A stop need not be what left
	// one open: a goroutine of the operation may still be running it, as a broadcast's delivery
	// may be, since the route answers without waiting for its deliveries, and reading its clock at
	// a statement's ends. So the clocks are dropped only once the capture's statements are copied.
	// The copy holds a statement only once both its ends were read (doneStatements), so no drop
	// lands on a read of a statement the report judges, and none of those reads is of a file opened
	// in place of a dropped clock. A read still in flight as the drop lands either holds the
	// clock's lock, and the close waits for it, or finds the clock dropped and reads nothing off
	// it (xidHeldClock). Dropped at the capture's end, before the copy, a delivery's clock was
	// closed as its COMMIT's end read it, and the copy held that COMMIT, unread (envoy-go job
	// 139692608395).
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
			// The capture ends here, inside both wrappers, so neither GOMAXPROCS's nor the
			// collector's restore - each stops the world - lands in a window the rig judges: a
			// route's own goroutines, a broadcast's deliveries, may still run a transaction after
			// operation returns. The statements done by now are copied while the tracer still runs,
			// and an event marks the trace after the copy, so the trace reaches every window the rig
			// judges (xidPastTraceProblem); a statement still in flight is left out, and its
			// transaction unjudged, as one that begins after the capture is.
			endCapture()
			if xidCaptureEnded != nil {
				xidCaptureEnded()
			}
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
	return analyzeXidWindows(statements, polls, finished.Sub(started), reading, openingSQL)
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
	// The capture ends however operation leaves: a t.Fatalf inside it exits through the deferred
	// call alone, and a tracer left recording would go on recording every statement of its pool.
	endCapture := sync.OnceFunc(func() { x.recordOnly.Store(false) })
	defer endCapture()
	operation()
	// A statement still in flight when the capture ends is left out, and its transaction open, as
	// in a Measure (doneStatements).
	endCapture()
	var committed []XidTransaction
	for _, transaction := range xidTransactionsOf(x.doneStatements()) {
		if transaction.Committed && slices.ContainsFunc(transaction.Statements, func(s XidStatement) bool { return s.Marked }) {
			committed = append(committed, transaction)
		}
	}
	return committed
}

// doneStatements takes the capture's spans and answers the statements of those done by now: end
// writes a statement whole before it marks the span done, and a span still in flight is left out.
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

// xidCaptureEnded, where set, runs right after the capture ends and before its statements are
// copied: the test of a COMMIT that ends there sets it (TestACommitThatEndsAfterTheCaptureIsInsideTheTrace).
var xidCaptureEnded func()

// xidMeasuring makes Measures run one at a time. A Measure changes the whole process's GOMAXPROCS
// and collector for its operation, so two at once would put each other's settings back early. A
// test that measures runs alone in the process (requireMeasuredAlone), and Go runs a parallel test
// only beside other parallel ones, so no other test runs beside a Measure and this lock is never
// waited on; it makes sure no later one interleaves.
var xidMeasuring sync.Mutex

// xidMeasuringEnv is the variable requireMeasuredAlone sets for the rest of a measuring test.
// Nothing reads it: setting it through testing.T.Setenv is how a Measure claims the process.
const xidMeasuringEnv = "DISPATCH_XID_MEASURING"

// requireMeasuredAlone fails t before anything is measured when another test of the process may
// run beside it: when t, or a test it runs under, called t.Parallel. A Measure needs the process
// to itself. It sets the whole process's GOMAXPROCS and collector for its operation, so another
// test's goroutines would run under those settings, and a window is judged by its thread's own
// clocks, where a sleep of the thread that its goroutine did not ask for counts as the code's
// (XidGap.Made), so a sleep that another test's work beside it causes reads as the code's. With
// every measuring test of the api package made parallel, the route table's mark-all row read a gap
// of 9.857 ms, its thread off a CPU for 9.702 ms while its goroutine ran (envoy-go job
// 137701916089): a sleep the rig cannot place, in a process where other tests were running.
//
// The check is testing's own for a test that changes the process: T.Setenv refuses a test that is
// parallel or under a parallel one, and makes a later t.Parallel in it panic.
func requireMeasuredAlone(t testing.TB) {
	t.Helper()
	if refused := setenvRefusal(t); refused != nil {
		t.Fatalf("XID RIG PROBLEM (not a finding about the code): Measure needs its test to run alone in the process, and this test or one it runs under called t.Parallel (%v); remove that t.Parallel", refused)
	}
}

// setenvRefusal sets xidMeasuringEnv for the rest of t and answers testing's refusal, nil when
// there was none. The refusal is answered rather than failed here, so the failure is reported at
// the test's call to Measure and not inside testing's own frames.
func setenvRefusal(t testing.TB) (refused any) {
	defer func() { refused = recover() }()
	t.Setenv(xidMeasuringEnv, "1")
	return nil
}

// xidIdlePs is how many Ps Measure adds to GOMAXPROCS for the operation. A goroutine locked to its
// thread, as a window's is, that comes back from a system call to find every P taken waits
// runnable on the runtime with its thread asleep until a P is handed to it (exitsyscall, then
// stoplockedm): a sleep of the runtime's that the thread's clocks cannot tell from a sleep of the
// code's (XidGap.Made), and Made counts it as the code's. With a P to spare, the system call's
// exit takes an idle one at once, and sysmon takes no P from a system call under 10 ms while one
// is idle (retake). In 1,000 forced runs at GOMAXPROCS 8 on a loaded machine (2026-11-21), 18
// gaps waited over 1 ms on the runtime, and one, which slept 8.3 ms through such a wait, broke D6
// behind 0.121 ms of the code's CPU. A P is idle whenever fewer goroutines want one than there
// are: in 238 operations measured with these Ps - 100 forced runs, the route table and the xid
// suites, sampled every 200 µs off runtime/metrics on the same day - at most 36 goroutines were
// running, runnable or in a system call at once, and 64 Ps, whatever the process had, are more
// than that. The rig does not rest a verdict on it: a window that keeps D6 only by taking its
// goroutine's wait on the runtime out is UNKNOWN (xidRuntimeWaitProblem), as one whose operation's
// own goroutines take every P would be. The Ps make such waits rare, so a window seldom needs one
// taken out. Ps are cheap: each holds a cache of small objects, and an idle one runs nothing. A
// test that wants fewer Ps sets them inside its operation.
const xidIdlePs = 64

// runWithIdlePs runs operation with xidIdlePs more Ps than the process had, and puts GOMAXPROCS
// back after it on every way out: a deferred call runs on a panic and on t.Fatal's
// runtime.Goexit. Setting GOMAXPROCS stops the world, so it is done outside the operation, and no
// window holds that pause. It also stops the runtime from moving a default GOMAXPROCS to a CPU
// limit changed later, for the rest of the process, as each test that sets GOMAXPROCS already did.
func runWithIdlePs(operation func()) {
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(runtime.GOMAXPROCS(0) + xidIdlePs))
	operation()
}

// runWithoutCollector runs operation with the collector held off - no memory limit, and a GOGC
// of off, which waits for a cycle already marking to end - and puts both back after it. So no
// stop-the-world pause, stack scan or mark assist of the runtime's lands inside a window of the
// operation's: a pause takes as long as the slowest thread of the process takes to stop, which on
// a loaded machine is the load's doing, and beside these tests at a load of 400 on a 288-CPU
// machine (2026-11-19) one took 33 ms.
//
// With the collector off the heap only grows, so an allocation would land on a page the process
// has never touched; and a first touch that reads before it writes maps the kernel's shared zero
// page, which the write then copies, changing a mapping every CPU the process ran on may cache.
// The kernel waits for each of those CPUs to drop it, and on a loaded machine that wait is
// milliseconds of the thread's CPU: traced at a load of 400 to 500 on a 288-CPU machine
// (2026-11-20), 3.5 to 10 ms in the kernel's TLB shootdown behind a few microseconds of code. So
// one collection runs first, with the collector and the scavenger already off (both goals at
// their maximum, so nothing it frees is handed back to the system): the window allocates out of
// what that collection freed, memory the heap has used before, as it does with the collector on.
// Each marked BEGIN then holds the process's memory still (XidTracer.lockTransaction,
// xidHoldWindowMemory), mappings the collection or an earlier window made included.
func runWithoutCollector(operation func()) {
	limit := debug.SetMemoryLimit(math.MaxInt64)
	defer debug.SetMemoryLimit(limit)
	percent := debug.SetGCPercent(-1)
	defer debug.SetGCPercent(percent)
	runtime.GC()
	operation()
}
