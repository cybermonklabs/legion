package delivery

import (
	"context"
	"errors"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
)

// stopContextBudget is the budget the stopContext rows arm: a value of their own, so a deadline
// they read is theirs and not production's intakeStopBudget.
const stopContextBudget = time.Second

// endedByHand is a parent context that a stopContext row ends by hand: end closes Done, and
// AfterFunc, which context.AfterFunc calls to schedule its function on a parent that is not one of
// the context package's own ("If ctx has a "AfterFunc(func()) func() bool" method, AfterFunc will
// use it to schedule the call"), only records that function, for the row to run where it chooses.
// The context package closes a parent's Done before its walk starts each function context.AfterFunc
// scheduled there, at a moment of the package's; here the moment is the row's.
type endedByHand struct {
	context.Context
	done      chan struct{}
	scheduled []func()
}

func newEndedByHand() *endedByHand {
	return &endedByHand{Context: context.Background(), done: make(chan struct{})}
}

func (p *endedByHand) Done() <-chan struct{} { return p.done }

// Err is context.Canceled once end has closed Done, as a cancelled context's is: the function
// context.AfterFunc scheduled reads it when it runs.
func (p *endedByHand) Err() error {
	select {
	case <-p.done:
		return context.Canceled
	default:
		return nil
	}
}

// AfterFunc records f and returns a stop that stops nothing: the row runs f, or does not, itself.
func (p *endedByHand) AfterFunc(f func()) func() bool {
	p.scheduled = append(p.scheduled, f)
	return func() bool { return false }
}

func (p *endedByHand) end() { close(p.done) }

// stopContextRow is stopContext run on a parent ended by hand (endedByHand) and on a fake clock
// that stands at its start, which nothing moves; deadline is where the budget from that start
// falls.
type stopContextRow struct {
	parent       *endedByHand
	clock        *clocktest.Fake
	stopping     context.Context
	arm, release func()
	deadline     time.Time
}

// newStopContextRow runs stopContext and requires that it scheduled one function at its ctx's end,
// the callback of its context.AfterFunc, which the row's callback runs.
func newStopContextRow(t *testing.T) stopContextRow {
	t.Helper()
	start := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	row := stopContextRow{parent: newEndedByHand(), clock: clocktest.New(start), deadline: start.Add(stopContextBudget)}
	row.stopping, row.arm, row.release = stopContext(row.parent, row.clock, stopContextBudget)
	if n := len(row.parent.scheduled); n != 1 {
		t.Fatalf("stopContext scheduled %d functions at its ctx's end, want one: the callback of its context.AfterFunc", n)
	}
	return row
}

// callback runs the function stopContext scheduled at its ctx's end, as the context package's walk
// does, and returns once every goroutine of the row's synctest bubble has blocked or ended: the
// context package starts stopContext's callback on a goroutine of its own, and nothing here does
// I/O, so what that callback arms is armed by then.
func (row stopContextRow) callback() {
	row.parent.scheduled[0]()
	synctest.Wait()
}

// requireArmed fails t, naming when, unless the fake holds exactly want deadlines, each at the
// budget from the clock's start.
func (row stopContextRow) requireArmed(t *testing.T, when string, want int) {
	t.Helper()
	armed := row.clock.Armed()
	if len(armed) != want || slices.ContainsFunc(armed, func(at time.Time) bool { return !at.Equal(row.deadline) }) {
		t.Fatalf("%s: the clock holds %d deadline(s) %v, want %d, each at %v, the budget (%s) from the clock's start",
			when, len(armed), armed, want, row.deadline, stopContextBudget)
	}
}

// requireStopping fails t, naming when, unless the stop's context has ended as ended says.
func (row stopContextRow) requireStopping(t *testing.T, when string, ended bool) {
	t.Helper()
	if err := row.stopping.Err(); ended != errors.Is(err, context.Canceled) {
		t.Fatalf("%s: the stop's context reads %v, want it ended by release (context.Canceled): %t", when, err, ended)
	}
}

// A Run's stop is armed exactly one deadline, the budget from the moment it is armed, by whichever
// comes first, its ctx's end or run's own call of arm as its stop begins (stopContext). The context
// package closes a parent's Done before it starts the function context.AfterFunc scheduled there, so
// a Run whose stop is short can see Done, stop and release before that function starts: a
// stopContext that armed only there left such a stop with no deadline, and a row that waits for
// each intake's deadline (TestAHandlerTheStopGivesUpIsRedeliveredAtOnce) waited for one never armed.
// Each subtest runs stopContext on a parent it ends by hand (endedByHand), runs the function
// scheduled there where it chooses, and reads the deadlines armed on a fake clock nothing moves. The
// context package starts that function on a goroutine of its own and nothing here does I/O, so each
// subtest runs in a synctest bubble and reads once every goroutine has blocked or ended.
//   - ctx ends and run arms as its stop begins, before the scheduled function runs: one deadline, at
//     the budget from the clock's start; the function then arms no second; release ends the stop's
//     context and leaves that deadline armed, a timer that later calls a cancel release has already
//     run (stopContext). TestAHandlerTheStopGivesUpIsRedeliveredAtOnce counts the job intake's
//     deadline, whose stop ends first, by that timer.
//   - ctx ends and release runs before the scheduled function, the order the old race took: release
//     stops the function, so no deadline is armed after release, nor once the function has run.
//   - release with ctx not ended: no deadline armed, and the stop's context ended.
//
// Control: stopContext and run with the fix taken out (arm does nothing, and only the scheduled
// function arms the deadline) fail the first subtest by name at its first read, after arm.
func TestAStopIsArmedOneDeadlineByWhicheverOfItsCtxsEndAndRunArmsItFirst(t *testing.T) {
	t.Parallel()
	t.Run("run arms the deadline before the function scheduled at ctx's end runs", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			row := newStopContextRow(t)
			row.parent.end()
			row.arm()
			row.requireArmed(t, "once ctx ended and run armed its stop's deadline, before the function scheduled at ctx's end ran", 1)
			row.callback()
			row.requireArmed(t, "once the function scheduled at ctx's end ran after run had armed the deadline", 1)
			row.requireStopping(t, "before release, with the deadline not reached", false)
			row.release()
			row.requireStopping(t, "once release ran", true)
			row.requireArmed(t, "once release ran: the armed deadline stays, a timer that calls the cancel release ran", 1)
		})
	})
	t.Run("release runs before the function scheduled at ctx's end", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			row := newStopContextRow(t)
			row.parent.end()
			row.release()
			row.requireArmed(t, "once ctx ended and release ran before the function scheduled at ctx's end", 0)
			row.requireStopping(t, "once release ran", true)
			row.callback()
			row.requireArmed(t, "once the function scheduled at ctx's end ran after release", 0)
		})
	})
	t.Run("release with ctx not ended", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			row := newStopContextRow(t)
			row.release()
			row.requireArmed(t, "once release ran with ctx not ended", 0)
			row.requireStopping(t, "once release ran", true)
		})
	})
}
