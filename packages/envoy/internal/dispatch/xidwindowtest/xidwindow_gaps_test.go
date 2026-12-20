//go:build !race

package xidwindowtest

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

// These tests are of the rig's judgment of gaps, which the race build does not make, so they are
// out of it: //packages/envoy/internal/dispatch/xidwindowtest:xidwindowtest_alone_test runs them,
// the package without the race detector, and xidwindowtest_host_test, also plain, the host rows
// among them (go_name_lists.py holds that a plain target runs each).

// A Linux build does not promise a schedstat file: gVisor exposes neither /proc/self/schedstat
// nor /proc/thread-self/schedstat. Nor does it promise that a thread, or the process's memory, can
// be held out of NUMA balancing: a container's seccomp profile may refuse get_mempolicy,
// set_mempolicy or mbind. Where the probe cannot do one of these, the rig follows its race build
// and judges window shape alone, rather than fail every Measure before it starts - unless the run
// sets XidRequireGapsEnv, as the CI targets that judge gaps do, where Measure fails and names what
// the probe could not do.
//
// The readable row proves a build whose probe reads the clocks and holds the thread still judges
// a planted gap. It fakes only the probe and judges a window built here, so it holds on a kernel
// whose real reader reads nothing too: Measure records each statement through the real
// readXidThreadClock, and a Measure run where that reader fails would judge the run's own unread
// gaps, not the probe.
//
// The unreadable, unholdable and unbindable rows drive one real transaction through Measure and
// must not fail, with XidRequireGapsEnv unset: the old compile-time `xidThreadClocks = true` makes
// the unreadable row call Fatal before it begins, so it is the control for this runtime probe. The
// required row sets it: Measure must stop, naming the clocks it could not read.
func TestXidGapJudgmentNeedsReadableThreadClocks(t *testing.T) {
	read := func() xidThreadClock { return xidThreadClock{thread: 1} }
	unread := func() xidThreadClock { return xidThreadClock{} }
	held := func() (func(), bool) { return func() {}, true }
	bound := func() bool { return true }
	for _, test := range []struct {
		name     string
		probe    *xidThreadClockProbe
		judge    bool
		measure  bool
		required string
	}{
		{name: "readable", probe: &xidThreadClockProbe{read: read, hold: held, memory: bound}, judge: true},
		{name: "unreadable", probe: &xidThreadClockProbe{read: unread, hold: held, memory: bound}, measure: true},
		{name: "unholdable", probe: &xidThreadClockProbe{read: read, hold: func() (func(), bool) { return func() {}, false }, memory: bound}, measure: true},
		{name: "unbindable", probe: &xidThreadClockProbe{read: read, hold: held, memory: func() bool { return false }}, measure: true},
		{name: "required", probe: &xidThreadClockProbe{read: unread, hold: held, memory: bound}, required: "scheduler clocks cannot be read"},
	} {
		t.Run(test.name, func(t *testing.T) {
			previous := xidThreadClockAvailability
			xidThreadClockAvailability = test.probe
			testcleanup.Add(t, func() { xidThreadClockAvailability = previous })
			required := ""
			if test.required != "" {
				required = "1"
			}
			t.Setenv(XidRequireGapsEnv, required)

			if got := XidJudgesGaps(); got != test.judge {
				t.Fatalf("XidJudgesGaps() = %t, want %t when the thread-clock probe is %s (%s)", got, test.judge, test.name, XidNoGapJudgment())
			}
			if !test.judge && XidNoGapJudgment() == "" {
				t.Fatalf("a thread-clock probe that is %s names no reason it judges no gap", test.name)
			}

			if test.measure || test.required != "" {
				tracer := NewXidTracer()
				// The required row's Measure stops at xidUnjudgedGapsProblem, before it reads its
				// pool, so that row opens no database: its Measure is given a nil pool, and its
				// operation, which would begin on that pool, never runs.
				traced := &store.Store{}
				if test.measure {
					traced.Pool = storetest.Traced(t, openEmpty(t).Pool, tracer, nil)
				}
				stopping := &stoppingTB{TB: t}
				measured := make(chan *XidReport, 1)
				go func() {
					defer close(measured)
					measured <- tracer.Measure(stopping, traced.Pool, func() {
						ctx := MarkXid(context.Background())
						tx, err := traced.Pool.Begin(ctx)
						if err != nil {
							stopping.Fatalf("begin the transaction: %v", err)
						}
						defer tx.Rollback(ctx)
						if _, err := tx.Exec(ctx, "select pg_current_xact_id()"); err != nil {
							stopping.Fatalf("take a transaction id: %v", err)
						}
						if err := tx.Commit(ctx); err != nil {
							stopping.Fatalf("commit the transaction: %v", err)
						}
					})
				}()
				// The channel closes with no report when the operation stopped Measure.
				report := testwait.Receive(t, "Measure to return or stop", measured)
				finished := report != nil
				stopped := stopping.stop()
				switch {
				case test.required != "" && (finished || !strings.Contains(stopped, XidRequireGapsEnv) || !strings.Contains(stopped, test.required)):
					t.Fatalf("with %s set and a probe that is %s, Measure stopped with %q, want a stop naming the variable and %q", XidRequireGapsEnv, test.name, stopped, test.required)
				case test.required == "" && !finished:
					t.Fatalf("a probe that is %s stopped Measure: %s", test.name, stopped)
				case test.required == "":
					AssertXidWindows(t, report, XidWindowOf(2, "the forced xid and its COMMIT"))
				}
			}

			window := XidWindow{
				Statements:    []XidStatement{{SQL: "select pg_current_xact_id()"}},
				MaxGap:        2 * XidMaxGap,
				GapTime:       2 * XidMaxGap,
				StatementTime: time.Nanosecond,
			}
			if got := window.Violations(); !test.judge && len(got) != 0 {
				t.Fatalf("a thread-clock probe that is %s made the rig report gap violations %v, want shape alone", test.name, got)
			}
			if test.judge && len(window.Violations()) == 0 {
				t.Fatal("a readable thread clock judged no planted gap")
			}
		})
	}
}

// A rig problem does not hide a violation: a report whose one window broke D6 while another was
// UNKNOWN names both, and does not call the run free of a finding about the code. Before this row,
// Err answered the problem alone, "not a finding about the code", and the violation was not named.
// A report whose problem stands beside windows that keep D6 still says the run is no finding.
func TestARigProblemHidesNoViolation(t *testing.T) {
	RequireXidGapJudgment(t)
	begin := time.Now()
	statements := []XidStatement{
		{PID: 7, SQL: "insert into projects", Start: begin, End: begin.Add(time.Millisecond)},
		{PID: 7, SQL: "commit", Start: begin.Add(time.Millisecond + 2*XidMaxGap), End: begin.Add(2*time.Millisecond + 2*XidMaxGap)},
	}
	broken := XidWindow{
		Transaction:   XidTransaction{PID: 7, Statements: statements},
		Statements:    statements,
		Gaps:          []XidGap{{Clock: 2 * XidMaxGap, Ran: 2 * XidMaxGap, Read: true, Traced: true}},
		MaxGap:        2 * XidMaxGap,
		GapTime:       2 * XidMaxGap,
		StatementTime: time.Nanosecond,
	}
	if len(broken.Violations()) == 0 {
		t.Fatal("a window whose gap is twice the bound broke no rule, so this row proves nothing")
	}
	const problem = "UNKNOWN: backend 8's window (select 1) ends 1.000 ms past the execution trace's last event"
	report := &XidReport{Windows: []XidWindow{broken}, Problems: []string{problem}}
	err := report.Err()
	if err == nil || !strings.Contains(err.Error(), problem) || !strings.Contains(err.Error(), "XID WINDOW VIOLATION") ||
		strings.Contains(err.Error(), "not a finding about the code") {
		t.Errorf("a rig problem beside a window that broke D6: verdict %v, want both named and the run not called free of a finding", err)
	}
	kept := broken
	kept.Gaps = []XidGap{{Clock: 10 * time.Microsecond, Ran: 10 * time.Microsecond, Read: true, Traced: true}}
	kept.MaxGap, kept.GapTime, kept.StatementTime = 10*time.Microsecond, 10*time.Microsecond, 2*time.Millisecond
	if len(kept.Violations()) != 0 {
		t.Fatalf("a window whose gap is 10 µs broke %v, so this row's second half proves nothing", kept.Violations())
	}
	report = &XidReport{Windows: []XidWindow{kept}, Problems: []string{problem}}
	if err := report.Err(); err == nil || !strings.Contains(err.Error(), "XID RIG PROBLEM (not a finding about the code): "+problem) ||
		strings.Contains(err.Error(), "XID WINDOW VIOLATION") {
		t.Errorf("a rig problem beside a window that keeps D6: verdict %v, want the problem alone, as no finding", err)
	}
}

// openEmpty returns a store on a database of its own that carries no migration (storetest.Empty),
// its pool closed after t ends: for a rig row whose statements read no table of the migrated schema
// - select pg_current_xact_id(), select 1, tables of the row's own - so the row pays for no
// migration of a schema it never reads.
func openEmpty(t testing.TB) *store.Store {
	t.Helper()
	database, err := store.Open(context.Background(), storetest.Empty(t))
	if err != nil {
		t.Fatalf("open a store on the empty database: %v", err)
	}
	testcleanup.Add(t, database.Pool.Close)
	return database
}

// stoppingTB is a testing.TB whose Fatal, Fatalf and FailNow record why and stop the goroutine that
// calls them (runtime.Goexit), as a test's own do, without failing the test it wraps.
type stoppingTB struct {
	testing.TB
	mu      sync.Mutex
	stopped string
}

func (s *stoppingTB) Fatalf(format string, args ...any) {
	s.mu.Lock()
	s.stopped = fmt.Sprintf(format, args...)
	s.mu.Unlock()
	runtime.Goexit()
}

func (s *stoppingTB) Fatal(args ...any) { s.Fatalf("%s", fmt.Sprint(args...)) }

func (s *stoppingTB) FailNow() { s.Fatalf("FailNow") }

// stop is why the TB was stopped, empty when it was not.
func (s *stoppingTB) stop() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.stopped
}
