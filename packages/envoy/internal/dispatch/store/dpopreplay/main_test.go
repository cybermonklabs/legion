package dpopreplay

import (
	"context"
	"fmt"
	"os"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestMain(m *testing.M) {
	storetest.SetDefaultParallel()
	os.Exit(storetest.Main(m))
}

func databaseNow(t *testing.T, pool *store.Pool) time.Time {
	t.Helper()
	var now time.Time
	if err := pool.QueryRow(context.Background(), `select clock_timestamp()`).Scan(&now); err != nil {
		t.Fatalf("read the database's clock: %v", err)
	}
	return now
}

const firstWindowSpan = 10 * time.Millisecond

const lastWindowSpan = time.Minute

type windowTry struct {
	Span    time.Duration
	Cutoff  time.Time
	Before  time.Time
	After   time.Time
	Verdict string
}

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
