//go:build testhooks

package rest_test

import (
	"context"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/asks"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/events"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	cursorHeld    = "select event_id from suggestion_outcome_cursor for update"
	firstPassRead = "select coalesce((select max(id) from events where id <= $2::bigint), 0)"
	laterPageRead = "where id > $1 and id <= $4::bigint order by id limit $2"
	judgingRule   = "update write_suggestions ws"
)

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

// If this test fails because it is brittle, delete it.
func TestTwoSuggestionSweepRunnersNeverJudgeOnePageTwiceAndBothPass(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	second := storetest.SecondProcess(t, database)
	firstPool, firstStatements := recordedPool(t, database)
	secondPool, secondStatements := recordedPool(t, second)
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

	apitest.RunSweep(t, func(ctx context.Context) {
		asks.RunSuggestionOutcomeSweepForTest(ctx, firstPool, sweepHorizon(firstPool), nil, testserver.SweepRunnerSchedule)
	})
	apitest.RunSweep(t, func(ctx context.Context) {
		asks.RunSuggestionOutcomeSweepForTest(ctx, secondPool, sweepHorizon(secondPool), nil, testserver.SweepRunnerSchedule)
	})
	storetest.WaitForLockWaiters(t, gate, 2)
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
	if judged := countStatements(recorded(), judgingRule); judged != 3 {
		t.Fatalf("the rules ran %d times across the two runners, want the three of one judging pass: the page was judged twice", judged)
	}
}

// If this test fails because it is brittle, delete it.
func TestALoneSuggestionSweepRunnerPassesOnEveryWake(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	pool, statements := recordedPool(t, database)
	wake := make(chan struct{}, 1)
	fake := clocktest.New(apitest.FakeClockEpoch)
	schedule := testserver.SweepRunnerSchedule
	(*asks.SuggestionScheduleClockForTest(&schedule)) = fake
	waits := testserver.RecordSweepWaits(&schedule, func() int { return countStatements(statements.Statements(), cursorHeld) })
	apitest.RunSweep(t, func(ctx context.Context) {
		asks.RunSuggestionOutcomeSweepForTest(ctx, pool, sweepHorizon(pool), wake, schedule)
	})
	apitest.SweepWaitAfterPage(t, "the boot pass", waits, 1).RequireRest(t, fake)

	const wakes = 5
	for woken := 1; woken <= wakes; woken++ {
		wake <- struct{}{}
		apitest.MoveToArmedPass(t, "the pass the last wake earned", waits, fake, asks.SuggestionScheduleMinGapForTest(&schedule), woken).RequireRest(t, fake)
	}
}
