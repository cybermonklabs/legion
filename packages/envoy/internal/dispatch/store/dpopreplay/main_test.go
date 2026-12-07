package dpopreplay

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestMain runs the package's tests storetest.DefaultParallel at a time (SetDefaultParallel). Each
// test opens a database of its own (storetest.Open).
func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.Main(m))
}

// databaseNow is the database's clock as clock_timestamp() reads it on pool: the clock that stamps
// what a statement, a default or a trigger writes with now(), and that judges an expiry stored for
// it. A moment a test compares such a stamp with, or stages for the database to judge, is read
// here rather than off this process's clock, so no skew between the two clocks decides the row.
func databaseNow(t *testing.T, pool *store.Pool) time.Time {
	t.Helper()
	var now time.Time
	if err := pool.QueryRow(context.Background(), `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	return now
}

// firstWindowSpan is how far past the database's clock a window row on that clock
// (judgedAroundTheCall) first stages its cutoff for the inside verdict. It is short, so where a
// try reaches that verdict at once, a statement that judges its window later than the database's
// clock by that span or more fails the row; a try that does not reach it doubles the span.
const firstWindowSpan = 10 * time.Millisecond

// lastWindowSpan is the longest span a window row on the database's clock (judgedAroundTheCall)
// stages its cutoff past that clock for the inside verdict, however many tries straddled the
// cutoff: a minute, so a statement that judges its window a minute or more late fails the row on
// any machine.
const lastWindowSpan = time.Minute

// windowTry is one try of a window row on the database's clock (judgedAroundTheCall): the span
// its cutoff was staged past that clock, the cutoff as the database holds it, the database's clock
// read just before and just after the call, and the verdict the call gave.
type windowTry struct {
	Span    time.Duration
	Cutoff  time.Time
	Before  time.Time
	After   time.Time
	Verdict string
}

// judgedAroundTheCall checks a statement that judges a window, run as every deployment runs it
// (judgeAt nil), against the database's clock as it read around the call. Each try
// stages the row afresh with stage, which dates its cutoff span past clock_timestamp() as the
// staging reads it and answers that cutoff as the database holds it; reads clock_timestamp() on
// pool just before and just after call, which runs the statement and answers its verdict; and
// judges by that bracket, inside which the statement's now(), or its clock_timestamp(), falls.
// Where the bracket ends before the cutoff, the verdict must be inside; where it begins at or past
// the cutoff, outside; where it straddles the cutoff, the try asserts nothing. It tries again
// through testwait.Until, which has no bound of its own, until it has asserted both verdicts.
//
// While it has not asserted the outside verdict, a try stages a span of zero: its bracket begins
// after the staging statement read the clock, so at or past the cutoff, on any machine, and a
// statement that judges its window earlier than the database's clock by more than the time from
// the staging to the call fails it. The tries after that stage firstWindowSpan, doubled after each
// try that straddles the cutoff or lands past it, up to lastWindowSpan, so a slow machine still
// reaches the inside verdict, and a statement that judges its window later by the span that
// reached it, a minute at most, fails it. A slow step changes which verdict a try asserts, never
// whether the assertion holds. A failure names statement, the verdict wanted and the one given,
// the cutoff and the bracket.
func judgedAroundTheCall(t *testing.T, pool *store.Pool, statement string, stage func(span time.Duration) time.Time, call func() string, inside, outside string) {
	t.Helper()
	next := firstWindowSpan
	var insideAsserted, outsideAsserted bool
	var failure string
	what := fmt.Sprintf("%s to give %q on a try whose bracket ends before its cutoff and %q on one whose bracket begins at or past it", statement, inside, outside)
	testwait.Until(t, what, func() (windowTry, bool) {
		var try windowTry
		if outsideAsserted {
			try.Span = next
		}
		try.Cutoff = stage(try.Span)
		try.Before = databaseNow(t, pool)
		try.Verdict = call()
		try.After = databaseNow(t, pool)
		switch {
		case try.After.Before(try.Cutoff):
			if try.Verdict != inside {
				failure = fmt.Sprintf("%s gave %q, want %q: the database's clock read %s just before the call and %s just after, both before the cutoff %s, staged %s past that clock",
					statement, try.Verdict, inside, try.Before, try.After, try.Cutoff, try.Span)
				return try, true
			}
			insideAsserted = true
		case !try.Before.Before(try.Cutoff):
			if try.Verdict != outside {
				failure = fmt.Sprintf("%s gave %q, want %q: the database's clock read %s just before the call and %s just after, both at or past the cutoff %s, staged %s past that clock",
					statement, try.Verdict, outside, try.Before, try.After, try.Cutoff, try.Span)
				return try, true
			}
			outsideAsserted = true
		}
		if try.Span > 0 && !try.After.Before(try.Cutoff) {
			next = min(2*next, lastWindowSpan)
		}
		return try, insideAsserted && outsideAsserted
	})
	if failure != "" {
		t.Fatal(failure)
	}
}
