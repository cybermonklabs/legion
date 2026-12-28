package api

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

var sweepRunnerSchedule = suggestionSchedule{minGap: suggestionOutcomeSchedule.minGap, page: suggestionOutcomePage}

const (
	cursorHeld    = "select event_id from suggestion_outcome_cursor for update"
	firstPassRead = "select coalesce((select max(id) from events where id <= $2::bigint), 0)"
	laterPageRead = "where id > $1 and id <= $4::bigint order by id limit $2"
	judgingRule   = "update write_suggestions ws"
)

func sweepLeases(t *testing.T, database *store.Store) *store.LeasePool {
	t.Helper()
	return storetest.Leases(t, database.Pool)
}

func countLeaseLines(logs *storetest.LockedLog, message, lease string) int {
	count := 0
	for line := range strings.Lines(logs.String()) {
		if strings.Contains(line, `msg="`+message+`"`) && strings.Contains(line, "lease="+lease) {
			count++
		}
	}
	return count
}

func countStatements(recorded []string, needle string) int {
	count := 0
	for _, sql := range recorded {
		if strings.Contains(sql, needle) {
			count++
		}
	}
	return count
}

func recordedPool(t *testing.T, database *store.Store) (*store.Pool, *storetest.StatementRecorder) {
	t.Helper()
	recorder := &storetest.StatementRecorder{}
	return storetest.Traced(t, database.Pool, recorder, nil), recorder
}

func sweepHorizon(pool *store.Pool) *events.Horizon {
	return events.NewHorizon(pool)
}

func runSweep(t *testing.T, run func(ctx context.Context)) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		defer close(done)
		run(ctx)
	}()
	testcleanup.Add(t, func() {
		cancel()
		testwait.Receive(t, "the suggestion outcome sweep's return once its context ended", done)
	})
}

// If this test fails because it is brittle, delete it.
func TestTwoSuggestionSweepRunnersNeverJudgeOnePageTwiceAndBothPass(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	second := storetest.SecondProcess(t, database)
	const firstRunner, secondRunner = "first suggestion sweep runner", "second suggestion sweep runner"
	firstStatements, secondStatements := &storetest.StatementRecorder{}, &storetest.StatementRecorder{}
	firstPool := storetest.Traced(t, database.Pool, firstStatements, map[string]string{"application_name": firstRunner})
	secondPool := storetest.Traced(t, second.Pool, secondStatements, map[string]string{"application_name": secondRunner})
	recorded := func() []string {
		return append(firstStatements.Statements(), secondStatements.Statements()...)
	}

	gate, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("open the transaction holding the cursor: %v", err)
	}
	defer func() { _ = gate.Rollback(context.Background()) }()
	if _, err := gate.Exec(ctx, `lock table suggestion_outcome_cursor in exclusive mode`); err != nil {
		t.Fatalf("hold the cursor: %v", err)
	}

	runSweep(t, func(ctx context.Context) {
		runSuggestionOutcomeSweep(ctx, firstPool, sweepHorizon(firstPool), nil, sweepRunnerSchedule)
	})
	runSweep(t, func(ctx context.Context) {
		runSuggestionOutcomeSweep(ctx, secondPool, sweepHorizon(secondPool), nil, sweepRunnerSchedule)
	})
	testwait.Until(t, "each runner's pass to queue behind the held cursor (the backends of each runner queued)", func() ([2]int, bool) {
		var queued [2]int
		for index, runner := range []string{firstRunner, secondRunner} {
			count, err := storetest.LockWaitersFrom(ctx, gate, runner)
			if err != nil {
				t.Fatal(err)
			}
			queued[index] = count
		}
		return queued, queued[0] > 0 && queued[1] > 0
	})
	if err := gate.Rollback(context.Background()); err != nil {
		t.Fatalf("release the cursor: %v", err)
	}

	testwait.Until(t, "one runner to judge the page and the other to read the cursor it advanced", func() ([2]int, bool) {
		statements := recorded()
		pages := [2]int{countStatements(statements, firstPassRead), countStatements(statements, laterPageRead)}
		return pages, pages[0] == 1 && pages[1] >= 1
	})

	var cursor *int64
	if err := database.Pool.QueryRow(ctx, `select event_id from suggestion_outcome_cursor`).Scan(&cursor); err != nil {
		t.Fatalf("read the cursor: %v", err)
	}
	if cursor == nil {
		t.Fatal("the cursor is still unset after both passes")
	}
	for runner, statements := range map[string]*storetest.StatementRecorder{"the first": firstStatements, "the second": secondStatements} {
		if held := countStatements(statements.Statements(), cursorHeld); held == 0 {
			t.Errorf("%s runner never held the cursor row: it made no pass of its own", runner)
		}
	}
	if judged := countStatements(recorded(), judgingRule); judged != len(suggestionRules(everySuggestion)) {
		t.Fatalf("the rules ran %d times across the two runners, want the %d of one judging pass: the page was judged twice",
			judged, len(suggestionRules(everySuggestion)))
	}
}

// If this test fails because it is brittle, delete it.
func TestALoneSuggestionSweepRunnerPassesOnEveryWake(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	pool, statements := recordedPool(t, database)
	wake := make(chan struct{}, 1)
	fake := clocktest.New(fakeClockEpoch)
	schedule := sweepRunnerSchedule
	schedule.clock = fake
	waits := recordSweepWaits(&schedule, func() int { return countStatements(statements.Statements(), cursorHeld) })
	runSweep(t, func(ctx context.Context) {
		runSuggestionOutcomeSweep(ctx, pool, sweepHorizon(pool), wake, schedule)
	})
	sweepWaitAfterPage(t, "the boot pass", waits, 1).requireRest(t, fake)

	const wakes = 5
	for woken := 1; woken <= wakes; woken++ {
		wake <- struct{}{}
		moveToArmedPass(t, "the pass the last wake earned", waits, fake, schedule.minGap, woken).requireRest(t, fake)
	}
}

type sweepWait struct {
	at    time.Time
	armed bool
	pages int
}

func recordSweepWaits(schedule *suggestionSchedule, pages func() int) *testwait.Stream[sweepWait] {
	waits := &testwait.Stream[sweepWait]{}
	schedule.waiting = func(at time.Time, ok bool) {
		waits.Add(sweepWait{at: at, armed: ok, pages: pages()})
	}
	return waits
}

func sweepWaitAfterPage(t *testing.T, what string, waits *testwait.Stream[sweepWait], pages int) sweepWait {
	t.Helper()
	report := testwait.Next(t, "the loop's wait after "+what, waits, func(w sweepWait) bool { return w.pages >= pages })
	if report.pages != pages {
		t.Fatalf("the loop had run %d pages after %s; want %d", report.pages, what, pages)
	}
	return report
}

func (w sweepWait) requireRest(t *testing.T, fake *clocktest.Fake) {
	t.Helper()
	if armed := fake.Armed(); w.armed || len(armed) != 0 {
		t.Fatalf("the loop reported %+v and holds timers for %v; want a rest with no timers", w, armed)
	}
}

func moveToArmedPass(t *testing.T, what string, waits *testwait.Stream[sweepWait], fake *clocktest.Fake, gap time.Duration, pages int) sweepWait {
	t.Helper()
	want := fake.Now().Add(gap)
	report := testwait.Next(t, "the timer for "+what, waits, func(w sweepWait) bool { return w.armed })
	if report.pages != pages || !report.at.Equal(want) {
		t.Fatalf("the loop reported %+v for %s; want %d pages and a timer for %v", report, what, pages, want)
	}
	armed, moved := fake.SetWhen(func(_ time.Time, armed []time.Time) (time.Time, bool) {
		return report.at, len(armed) == 1 && armed[0].Equal(report.at)
	})
	if !moved {
		t.Fatalf("loop timers for %s = %v; want only %v", what, armed, want)
	}
	return sweepWaitAfterPage(t, what, waits, pages+1)
}
