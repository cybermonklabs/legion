//go:build !race

package storetest

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

type xidAssertionTB struct {
	*stoppingTB
	logs   []string
	errors []string
}

func (t *xidAssertionTB) Logf(format string, args ...any) {
	t.logs = append(t.logs, fmt.Sprintf(format, args...))
}

func (t *xidAssertionTB) Error(args ...any) {
	t.errors = append(t.errors, fmt.Sprint(args...))
}

func (t *xidAssertionTB) Errorf(format string, args ...any) {
	t.errors = append(t.errors, fmt.Sprintf(format, args...))
}

func captureXidGapAssertion(t *testing.T, report *XidReport) *xidAssertionTB {
	t.Helper()
	capture := &xidAssertionTB{stoppingTB: &stoppingTB{TB: t}}
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		AssertXidGaps(capture, report)
	}()
	testwait.Receive(t, "the gap-only assertion to finish", finished)
	return capture
}

func gapAssertionWindow(statements int) XidWindow {
	begin := time.Unix(100, 0)
	window := XidWindow{StatementTime: time.Duration(statements) * time.Millisecond}
	for index := range statements {
		start := begin.Add(time.Duration(index) * (time.Millisecond + time.Microsecond))
		window.Statements = append(window.Statements, XidStatement{PID: 7, SQL: fmt.Sprintf("select %d", index), Start: start, End: start.Add(time.Millisecond)})
		if index > 0 {
			window.Gaps = append(window.Gaps, XidGap{Clock: time.Microsecond, Ran: time.Microsecond, Read: true, Traced: true})
			window.GapTime += time.Microsecond
		}
	}
	window.Transaction = XidTransaction{PID: 7, Statements: window.Statements}
	window.Start, window.End = begin, window.Statements[len(window.Statements)-1].End
	window.MaxGap = time.Microsecond
	return window
}

func TestTheGapOnlyAssertionRequiresOneWindowWithoutCountingStatements(t *testing.T) {
	previous := xidThreadClockAvailability
	xidThreadClockAvailability = &xidThreadClockProbe{read: func() xidThreadClock { return xidThreadClock{} }}
	testcleanup.Add(t, func() { xidThreadClockAvailability = previous })
	for _, row := range []struct {
		name    string
		windows []XidWindow
		problem bool
	}{
		{"no window", nil, true},
		{"one short window", []XidWindow{gapAssertionWindow(2)}, false},
		{"one long window", []XidWindow{gapAssertionWindow(25)}, false},
		{"two windows", []XidWindow{gapAssertionWindow(2), gapAssertionWindow(2)}, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			capture := captureXidGapAssertion(t, &XidReport{Windows: row.windows})
			if failed := capture.stop() != ""; failed != row.problem || len(capture.errors) != 0 {
				t.Fatalf("gap-only assertion stopped with %q, errors %v; want rig problem %t", capture.stop(), capture.errors, row.problem)
			}
			logged := strings.Join(capture.logs, "\n")
			if !strings.Contains(logged, "not statement-free gaps") || !strings.Contains(logged, "scheduler clocks cannot be read") || strings.Contains(logged, "shape alone") {
				t.Fatalf("unjudged gap-only run logged %q, want no claim of a gap or shape judgment", logged)
			}
			if len(row.windows) > 0 && (!strings.Contains(logged, "transaction began at") || !strings.Contains(logged, "select 1") || !strings.Contains(logged, "gap")) {
				t.Fatalf("gap-only run omitted the per-statement split: %s", logged)
			}
			if row.problem && !strings.Contains(capture.stop(), "XID RIG PROBLEM (not a finding about the code)") {
				t.Fatalf("wrong window count was not identified as a rig problem: %s", capture.stop())
			}
		})
	}
}

func TestTheGapOnlyAssertionKeepsGapViolationsBesideRigProblems(t *testing.T) {
	previous := xidThreadClockAvailability
	xidThreadClockAvailability = &xidThreadClockProbe{
		read: func() xidThreadClock { return xidThreadClock{thread: 1} },
		hold: func() (func(), bool) { return func() {}, true }, memory: func() bool { return true },
	}
	testcleanup.Add(t, func() { xidThreadClockAvailability = previous })
	for _, row := range []struct {
		problem string
		windows int
	}{{"", 1}, {"UNKNOWN: planted rig problem", 1}, {"", 2}} {
		window := gapAssertionWindow(2)
		window.Gaps[0] = XidGap{Clock: 2 * XidMaxGap, Ran: 2 * XidMaxGap, Read: true, Traced: true}
		window.MaxGap, window.GapTime = 2*XidMaxGap, 2*XidMaxGap
		report := &XidReport{Windows: make([]XidWindow, row.windows)}
		for index := range report.Windows {
			report.Windows[index] = window
		}
		if row.problem != "" {
			report.Problems = []string{row.problem}
		}
		capture := captureXidGapAssertion(t, report)
		verdict := capture.stop() + strings.Join(capture.errors, "\n")
		if !strings.Contains(verdict, "XID WINDOW VIOLATION") || !strings.Contains(verdict, row.problem) || strings.Contains(verdict, "not a finding about the code") {
			t.Fatalf("gap-only verdict = %q, want the violation beside any rig problem", verdict)
		}
		problem := row.problem != "" || row.windows != 1
		if !problem && len(capture.errors) != 1 || problem && capture.stop() == "" {
			t.Fatalf("gap-only assertion stopped with %q and errors %v, want AssertXidWindows' error/fatal distinction", capture.stop(), capture.errors)
		}
	}
}
