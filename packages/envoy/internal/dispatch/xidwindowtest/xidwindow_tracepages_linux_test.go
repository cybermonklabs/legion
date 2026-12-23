//go:build !race

package xidwindowtest

import (
	"context"
	"fmt"
	"os"
	"runtime"
	"runtime/trace"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unsafe"

	exptrace "golang.org/x/exp/trace"
	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
)

const xidBurstLogs = 1 << 15

func TestTheTracersEventsInAWindowTouchNoFreshPage(t *testing.T) {
	if trace.IsEnabled() {
		t.Fatal("an execution trace is already running - go test -trace takes one - and this test takes its own; run it without go test -trace")
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	xidRequireFaultCounter(t)
	ctx := context.Background()
	var traced *xidTrace
	var before, after unix.Rusage
	var warmed, from, to time.Time
	var absent []string
	var held, grown []xidTracerRange
	var named bool
	search := xidFindTracerMemory
	xidFindTracerMemory = func(maps []byte) []xidTracerRange {
		held, named = search(maps), xidRuntimeNamesMappings(maps)
		return held
	}
	testcleanup.Add(t, func() { xidFindTracerMemory = search })
	runWithoutCollector(func() {
		var err error
		if traced, err = startXidTrace(); err != nil {
			t.Fatalf("start the execution tracer: %v", err)
		}
		defer traced.stop()
		warmed = time.Now()
		for i := range xidBurstLogs + 1 {
			if i == 1 {
				xidTouchSignalStack()
				xidHoldWindowMemory()
				absent = xidAbsentPages(held)
				runtime.Gosched()
				xidThreadRusage(&before)
				from = time.Now()
			}
			trace.Log(ctx, "xid rig burst", "")
		}
		to = time.Now()
		xidThreadRusage(&after)
		grown = xidTracerMappings(t)
	})
	if len(held) == 0 {
		t.Fatalf("UNKNOWN: the hold found none of the execution tracer's memory - no mapping is named the tracer's, and none was mapped since the trace started - so the checks that its pages are present and that no buffer was mapped for the burst would read an empty list")
	}
	reading, err := traced.read()
	if err != nil {
		t.Fatalf("read the execution trace: %v", err)
	}
	began := warmed.Sub(traced.baseTime)
	start, end := reading.traceTime(warmed), reading.traceTime(to)
	if slices.ContainsFunc(reading.syncs, func(at exptrace.Time) bool { return at > start && at < end }) {
		t.Fatalf("a trace generation began between the burst's first event and its end, %s, which began %s after the trace started: the runtime remakes the trace's tables then, so this run proves nothing",
			to.Sub(warmed), began)
	}
	faults := after.Minflt - before.Minflt
	if len(absent) > 0 || faults != 0 || (named && !slices.Equal(grown, held)) {
		t.Fatalf("after the hold %d pages of the tracer's memory were not present (%v); the thread took %d page faults writing %d trace events; the tracer's mappings (%s) were %v when the hold made them present and %v after the events",
			len(absent), absent, faults, xidBurstLogs, xidTracerFound(named), held, grown)
	}
	compared := "the same after the events"
	if !named {
		compared = fmt.Sprintf("%v after the events, not compared: found that way, they may hold what another thread mapped meanwhile", grown)
	}
	t.Logf("%d trace events in %s, begun %s after the trace started: 0 page faults, the tracer's mappings (%s) %v when the hold made them present, %s", xidBurstLogs, to.Sub(from), began, xidTracerFound(named), held, compared)
}

func xidTracerFound(named bool) string {
	if named {
		return "found by the runtime's names"
	}
	return "found as what was mapped since the trace started, no mapping carrying the runtime's names"
}

func xidRequireFaultCounter(t *testing.T) {
	t.Helper()
	page, err := unix.Mmap(-1, 0, os.Getpagesize(), unix.PROT_READ|unix.PROT_WRITE, unix.MAP_PRIVATE|unix.MAP_ANONYMOUS)
	if err != nil {
		t.Fatalf("map a page to count this thread's faults on: %v", err)
	}
	defer unix.Munmap(page)
	var before, after unix.Rusage
	xidThreadRusage(&before)
	page[0] = 1
	xidThreadRusage(&after)
	if after.Minflt == before.Minflt {
		testdb.SkipOutsideCI(t, "this kernel does not count a thread's page faults: ru_minflt stayed %d when this thread wrote a page it had just mapped, so a burst's count of none would prove nothing", before.Minflt)
	}
}

func xidTouchSignalStack() {
	unix.Tgkill(unix.Getpid(), unix.Gettid(), unix.SIGURG)
}

func xidTracerMappings(t *testing.T) []xidTracerRange {
	t.Helper()
	maps, err := os.ReadFile("/proc/self/maps")
	if err != nil {
		t.Fatalf("read /proc/self/maps: %v", err)
	}
	return xidTracerRanges(maps)
}

func xidAbsentPages(ranges []xidTracerRange) []string {
	page := uintptr(os.Getpagesize())
	var absent []string
	for _, r := range ranges {
		pages := make([]byte, (r.end-r.start+page-1)/page)
		if _, _, errno := unix.Syscall(unix.SYS_MINCORE, r.start, r.end-r.start, uintptr(unsafe.Pointer(&pages[0]))); errno != 0 {
			absent = append(absent, "mincore: "+errno.Error())
			continue
		}
		for i, resident := range pages {
			if resident&1 == 0 {
				absent = append(absent, "0x"+strconv.FormatUint(uint64(r.start+uintptr(i)*page), 16))
			}
		}
	}
	return absent
}

func xidThreadRusage(usage *unix.Rusage) {
	unix.RawSyscall(unix.SYS_GETRUSAGE, uintptr(unix.RUSAGE_THREAD), uintptr(unsafe.Pointer(usage)), 0)
}

func TestABeginThatFindsNoTracerMemoryIsUnknown(t *testing.T) {
	RequireXidGapJudgment(t)
	database := openEmpty(t)
	tracer := NewXidTracer()
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, tracer, nil)}
	xidFindTracerMemory = func([]byte) []xidTracerRange { return nil }
	testcleanup.Add(t, func() { xidFindTracerMemory = xidTracerRanges })
	report := tracer.Measure(t, traced.Pool, func() {
		ctx := MarkXid(context.Background())
		tx, err := traced.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, "select pg_current_xact_id()"); err != nil {
			t.Fatalf("take a transaction id: %v", err)
		}
		if _, err := tx.Exec(ctx, "select 1"); err != nil {
			t.Fatalf("a second statement: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit: %v", err)
		}
	})
	if len(report.Windows) != 1 || len(report.Windows[0].Gaps) == 0 {
		t.Fatalf("the rig judged %d windows, want one with a gap, or this run proves nothing", len(report.Windows))
	}
	window := report.Windows[0]
	want := fmt.Sprintf("UNKNOWN: backend %d's window (%s) was read off no thread's clocks: at the transaction's BEGIN the rig could not hold the process's memory still (xidHoldWindowMemory): none of the execution tracer's memory was found to make present",
		window.Transaction.PID, xidSQL(window.Statements[0].SQL))
	t.Logf("problems: %q", report.Problems)
	if !slices.ContainsFunc(report.Problems, func(problem string) bool { return strings.HasPrefix(problem, want) }) {
		t.Errorf("problems %q, want one that begins %q", report.Problems, want)
	}
	if slices.ContainsFunc(report.Problems, func(problem string) bool { return strings.Contains(problem, "was not read off one thread's clocks") }) {
		t.Errorf("problems %q, want the BEGIN's reason in place of each unread gap's and statement's", report.Problems)
	}
	if err := report.Err(); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("verdict %v, want the rig problem that names the BEGIN's reason", err)
	}
}

func xidStallTheCalibration(t *testing.T) {
	stalled := false
	xidTraceNow = func() time.Time {
		now := time.Now()
		if !stalled {
			stalled = true
			time.Sleep(50 * time.Millisecond)
		}
		return now
	}
	testcleanup.Add(t, func() { xidTraceNow = time.Now })
}

func TestAStalledCalibrationLeavesAGapOfTheCodesCPUMade(t *testing.T) {
	RequireXidGapJudgment(t)
	xidStallTheCalibration(t)
	database := openEmpty(t)
	tracer := NewXidTracer()
	traced := &store.Store{Pool: storetest.Traced(t, database.Pool, tracer, nil)}
	const spin = 8500 * time.Microsecond
	report := tracer.Measure(t, traced.Pool, func() {
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		ctx := MarkXid(context.Background())
		tx, err := traced.Pool.Begin(ctx)
		if err != nil {
			t.Fatalf("begin: %v", err)
		}
		defer tx.Rollback(ctx)
		if _, err := tx.Exec(ctx, "select pg_current_xact_id()"); err != nil {
			t.Fatalf("take a transaction id: %v", err)
		}
		var cpu unix.Timespec
		_ = unix.ClockGettime(unix.CLOCK_THREAD_CPUTIME_ID, &cpu)
		for from := cpu.Nano(); cpu.Nano()-from < int64(spin); {
			_ = unix.ClockGettime(unix.CLOCK_THREAD_CPUTIME_ID, &cpu)
		}
		if _, err := tx.Exec(ctx, "select 1"); err != nil {
			t.Fatalf("a second statement: %v", err)
		}
		if err := tx.Commit(ctx); err != nil {
			t.Fatalf("commit: %v", err)
		}
		defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
		var stop atomic.Bool
		go func() {
			for !stop.Load() {
			}
		}()
		for until := time.Now().Add(100 * time.Millisecond); time.Now().Before(until); {
			runtime.Gosched()
		}
		stop.Store(true)
	})
	err := report.Err()
	if err == nil || !strings.Contains(err.Error(), "XID WINDOW VIOLATION") || !strings.Contains(err.Error(), "follows statement 0") {
		t.Fatalf("a gap of %s of the code's CPU after a stalled calibration: verdict %v, want a D6 violation after the first statement", spin, err)
	}
}

func xidOneGapWindow(gap XidGap) XidWindow {
	return XidWindow{
		Transaction:   XidTransaction{PID: 7},
		Statements:    []XidStatement{{SQL: "insert into projects"}, {SQL: "commit"}},
		Gaps:          []XidGap{gap},
		GapTime:       gap.Made(),
		StatementTime: 3 * time.Millisecond,
	}
}

func TestAWindowThatKeepsD6OnlyOnARuntimeWaitIsUnknown(t *testing.T) {
	RequireXidGapJudgment(t)
	us := func(n int64) time.Duration { return time.Duration(n) * time.Microsecond }
	forced := XidGap{Clock: us(50125), Ran: us(1826), Runnable: us(12188), GoRunnable: us(49966), Read: true, Traced: true}
	if made := forced.Made(); made != us(159) {
		t.Fatalf("the forced gap made %s, want 0.159 ms", made)
	}
	if problem := xidRuntimeWaitProblem(xidOneGapWindow(forced)); !strings.Contains(problem, "UNKNOWN: backend 7's window") || !strings.Contains(problem, "49.966 ms in the gap after statement 0") {
		t.Errorf("the forced gap's window: problem %q, want it UNKNOWN, naming the wait", problem)
	}
	queued := XidGap{Clock: us(50000), Ran: us(200), Runnable: us(49700), GoRunnable: us(49000), Read: true, Traced: true}
	if problem := xidRuntimeWaitProblem(xidOneGapWindow(queued)); problem != "" {
		t.Errorf("a runtime wait its thread spent waiting for a CPU: problem %q, want none", problem)
	}
	slept := forced
	slept.GoRunnable = 0
	if problem := xidRuntimeWaitProblem(xidOneGapWindow(slept)); problem != "" || len(xidOneGapWindow(slept).Violations()) == 0 {
		t.Errorf("a gap that breaks D6 with the wait counted as the code's: problem %q, violations %v, want a violation and no problem", problem, xidOneGapWindow(slept).Violations())
	}
}

func TestAWaitOnAPHandedToALockedThreadDecidesNothing(t *testing.T) {
	RequireXidGapJudgment(t)
	base := time.Now()
	at := func(ms float64) exptrace.Time { return exptrace.Time(ms * float64(time.Millisecond)) }
	reading := &xidTraceReading{
		baseTime: base,
		snapshot: exptrace.ClockSnapshot{Trace: 0, Mono: 0},
		changes:  map[exptrace.GoID][]xidGoStateChange{},
		runs:     map[int][]xidThreadRun{},
	}
	for _, event := range []struct {
		change exptrace.StateTransition
		at     float64
		thread exptrace.ThreadID
	}{
		{exptrace.MakeProcStateTransition(0, exptrace.ProcUndetermined, exptrace.ProcRunning), 0, 7},
		{exptrace.MakeGoStateTransition(1, exptrace.GoUndetermined, exptrace.GoRunning), 0, 7},
		{exptrace.MakeGoStateTransition(1, exptrace.GoRunning, exptrace.GoRunnable), 1, 7},
		{exptrace.MakeProcStateTransition(0, exptrace.ProcRunning, exptrace.ProcIdle), 1.1, 8},
		{exptrace.MakeProcStateTransition(0, exptrace.ProcIdle, exptrace.ProcRunning), 51, 7},
		{exptrace.MakeGoStateTransition(1, exptrace.GoRunnable, exptrace.GoRunning), 51, 7},
		{exptrace.MakeGoStateTransition(1, exptrace.GoRunning, exptrace.GoWaiting), 60, 7},
	} {
		reading.transition(event.change, at(event.at), event.thread)
	}
	states, ok := reading.goStates(7, base.Add(500*time.Microsecond), base.Add(51500*time.Microsecond))
	if !ok {
		t.Fatal("the trace shows no goroutine on thread 7 by the gap's start")
	}
	if want := 50 * time.Millisecond; states.Runnable != want {
		t.Fatalf("runnable %s, want %s", states.Runnable, want)
	}
	gap := XidGap{Clock: 51 * time.Millisecond, Ran: time.Millisecond, Runnable: 12 * time.Millisecond, GoRunnable: states.Runnable, Read: true, Traced: true}
	if made := gap.Made(); made != time.Millisecond {
		t.Fatalf("the gap made %s, want 1 ms with the wait taken out", made)
	}
	if problem := xidRuntimeWaitProblem(xidOneGapWindow(gap)); !strings.Contains(problem, "UNKNOWN: backend 7's window") || !strings.Contains(problem, "50.000 ms in the gap after statement 0") {
		t.Errorf("a wait on a P handed to the goroutine's own thread: problem %q, want the window UNKNOWN", problem)
	}
}

func TestASleepAfterARuntimeHandoffIsNotErasedByIt(t *testing.T) {
	RequireXidGapJudgment(t)
	base := time.Now()
	ms := func(v float64) time.Duration { return time.Duration(v * float64(time.Millisecond)) }
	at := func(v float64) exptrace.Time { return exptrace.Time(ms(v)) }
	reading := &xidTraceReading{
		baseTime: base,
		snapshot: exptrace.ClockSnapshot{Trace: 0, Mono: 0},
		changes:  map[exptrace.GoID][]xidGoStateChange{},
		runs:     map[int][]xidThreadRun{},
	}
	for _, event := range []struct {
		change exptrace.StateTransition
		at     float64
		thread exptrace.ThreadID
	}{
		{exptrace.MakeProcStateTransition(0, exptrace.ProcUndetermined, exptrace.ProcRunning), 0, 7},
		{exptrace.MakeGoStateTransition(1, exptrace.GoUndetermined, exptrace.GoRunning), 0, 7},
		{exptrace.MakeGoStateTransition(1, exptrace.GoRunning, exptrace.GoRunnable), 0.1, 7},
		{exptrace.MakeProcStateTransition(0, exptrace.ProcRunning, exptrace.ProcIdle), 10.1, 7},
		{exptrace.MakeProcStateTransition(0, exptrace.ProcIdle, exptrace.ProcRunning), 10.15, 8},
		{exptrace.MakeProcStateTransition(0, exptrace.ProcRunning, exptrace.ProcIdle), 10.2, 8},
		{exptrace.MakeProcStateTransition(0, exptrace.ProcIdle, exptrace.ProcRunning), 10.3, 7},
		{exptrace.MakeGoStateTransition(1, exptrace.GoRunnable, exptrace.GoRunning), 10.3, 7},
		{exptrace.MakeGoStateTransition(1, exptrace.GoRunning, exptrace.GoSyscall), 10.4, 7},
		{exptrace.MakeGoStateTransition(1, exptrace.GoSyscall, exptrace.GoRunning), 16.4, 7},
		{exptrace.MakeGoStateTransition(1, exptrace.GoRunning, exptrace.GoWaiting), 17, 7},
	} {
		reading.transition(event.change, at(event.at), event.thread)
	}
	gap := xidStretch(base, base.Add(ms(16.5)),
		xidThreadClock{thread: 7, at: base},
		xidThreadClock{thread: 7, at: base.Add(ms(16.5)), ran: ms(0.3), waited: ms(10.1)}, 7, reading)
	window := xidOneGapWindow(gap)
	broken := strings.Join(window.Violations(), "; ")
	t.Logf("the gap made %s; violations: %s", gap.Made(), broken)
	if !strings.Contains(broken, "a statement-free gap of 6.300 ms") {
		t.Fatalf("a 6 ms sleep in a system call after a runtime handoff: violations %q, want a D6 violation of the 6.3 ms gap", broken)
	}
}

func xidLockedRunsFrom(base time.Time, from float64, runnable ...[2]float64) *xidTraceReading {
	at := func(ms float64) exptrace.Time { return exptrace.Time(ms * float64(time.Millisecond)) }
	reading := &xidTraceReading{
		baseTime: base,
		snapshot: exptrace.ClockSnapshot{Trace: 0, Mono: 0},
		changes:  map[exptrace.GoID][]xidGoStateChange{},
		runs:     map[int][]xidThreadRun{},
	}
	reading.transition(exptrace.MakeProcStateTransition(0, exptrace.ProcUndetermined, exptrace.ProcRunning), at(from), 7)
	reading.transition(exptrace.MakeGoStateTransition(1, exptrace.GoUndetermined, exptrace.GoRunning), at(from), 7)
	for _, stretch := range runnable {
		reading.transition(exptrace.MakeGoStateTransition(1, exptrace.GoRunning, exptrace.GoRunnable), at(stretch[0]), 7)
		reading.transition(exptrace.MakeProcStateTransition(0, exptrace.ProcRunning, exptrace.ProcIdle), at(stretch[0]), 7)
		reading.transition(exptrace.MakeProcStateTransition(0, exptrace.ProcIdle, exptrace.ProcRunning), at(stretch[1]), 7)
		reading.transition(exptrace.MakeGoStateTransition(1, exptrace.GoRunnable, exptrace.GoRunning), at(stretch[1]), 7)
	}
	reading.transition(exptrace.MakeGoStateTransition(1, exptrace.GoRunning, exptrace.GoWaiting), at(14), 7)
	return reading
}

func TestRuleTwoReadsTheStatementsTheCodeMade(t *testing.T) {
	RequireXidGapJudgment(t)
	base := time.Now()
	ms := func(v float64) time.Duration { return time.Duration(v * float64(time.Millisecond)) }
	clock := func(at, ran, waited float64) xidThreadClock {
		return xidThreadClock{thread: 7, at: base.Add(ms(at)), ran: ms(ran), waited: ms(waited)}
	}
	for _, test := range []struct {
		name        string
		end, queued float64
		reading     *xidTraceReading
	}{
		{"the write ran 1 ms", 1, 0, nil},
		{"the write ran 1 ms and its thread waited 9 ms for a CPU", 10, 9, nil},
		{"the write ran 1 ms and the runtime kept its goroutine runnable 9 ms", 10, 0, xidLockedRunsFrom(base, 0, [2]float64{0.5, 9.5})},
	} {
		write := XidStatement{PID: 7, SQL: "insert into projects values (1)", Marked: true, Wrote: true, locked: 7,
			Start: base, End: base.Add(ms(test.end)), started: clock(0, 0, 0), ended: clock(test.end, 1, test.queued)}
		commit := XidStatement{PID: 7, SQL: "commit", Marked: true, locked: 7,
			Start: base.Add(ms(test.end + 3)), End: base.Add(ms(test.end + 3.1)),
			started: clock(test.end+3, 4, test.queued), ended: clock(test.end+3.1, 4.1, test.queued)}
		window := xidWindowOf(XidTransaction{PID: 7, Statements: []XidStatement{write, commit}, Committed: true}, test.reading)
		broken := strings.Join(window.Violations(), "; ")
		t.Logf("%s: statements %s, gaps %s; violations: %s", test.name, XidMillis(window.StatementTime), XidMillis(window.GapTime), broken)
		if !strings.Contains(broken, "its gaps take 3.000 ms, more than its statements' 1.100 ms") {
			t.Errorf("%s: violations %q, want rule 2 broken, 3 ms of the code's gaps against 1.1 ms of its statements", test.name, broken)
		}
	}
}

func TestAStatementTheRigCouldNotReadIsUnknown(t *testing.T) {
	RequireXidGapJudgment(t)
	base := time.Now()
	ms := func(v float64) time.Duration { return time.Duration(v * float64(time.Millisecond)) }
	clock := func(at, ran float64) xidThreadClock {
		return xidThreadClock{thread: 7, at: base.Add(ms(at)), ran: ms(ran)}
	}
	for _, test := range []struct {
		name                             string
		started                          xidThreadClock
		writeEnd, commitStart, commitEnd float64
		ended                            xidThreadClock
		reading                          *xidTraceReading
		want                             string
	}{
		{"its clocks unread at its start", xidThreadClock{}, 10.2, 13.2, 13.3, clock(13.3, 4.2), xidLockedRunsFrom(base, 0),
			"statement 0 of backend 7's window (insert into projects values (1)) was not read off one thread's clocks at its start and end"},
		{"its goroutine first traced after its start", clock(0.2, 0.1), 10.2, 13.2, 13.3, clock(13.3, 4.2), xidLockedRunsFrom(base, 5),
			"statement 0 of backend 7's window (insert into projects values (1)) was not read off the execution trace"},
		{"the COMMIT's clocks unread at its end", clock(0.2, 0.1), 1.2, 4.2, 13.2, xidThreadClock{}, xidLockedRunsFrom(base, 0),
			"statement 1 of backend 7's window (commit) was not read off one thread's clocks at its start and end"},
	} {
		statements := []XidStatement{
			{PID: 7, SQL: "begin", Marked: true, locked: 7, Start: base, End: base.Add(ms(0.1)), started: clock(0, 0), ended: clock(0.1, 0.1)},
			{PID: 7, SQL: "insert into projects values (1)", Marked: true, Wrote: true, locked: 7,
				Start: base.Add(ms(0.2)), End: base.Add(ms(test.writeEnd)), started: test.started, ended: clock(test.writeEnd, 1.1)},
			{PID: 7, SQL: "commit", Marked: true, locked: 7,
				Start: base.Add(ms(test.commitStart)), End: base.Add(ms(test.commitEnd)), started: clock(test.commitStart, 4.1), ended: test.ended},
		}
		report := analyzeXidWindows(statements, nil, 0, test.reading)
		if len(report.Windows) != 1 || len(report.Windows[0].Violations()) != 0 {
			t.Fatalf("%s: windows %d, want one that breaks no rule, or this row proves nothing", test.name, len(report.Windows))
		}
		t.Logf("%s: %s; problems: %q", test.name, report.Windows[0].Summary(), report.Problems)
		if len(report.Problems) != 1 || !strings.Contains(report.Problems[0], test.want) {
			t.Errorf("%s: problems %q, want only %q", test.name, report.Problems, test.want)
		}
		if err := report.Err(); err == nil || !strings.Contains(err.Error(), "XID RIG PROBLEM") {
			t.Errorf("%s: verdict %v, want a rig problem", test.name, err)
		}
	}
}
