package embedqueue

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestTheUpkeepRecountWaitsUntilTheProcessServes(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	RunUpkeepRecount(ctx, CountsDeps{Serving: make(chan struct{}), recountRandom: func() float64 {
		t.Error("the recount drew its time before the process served")
		return 0
	}})
}

// A process recounts search upkeep only after the part of a day that it drew, then once a day. A
// recount that fails runs again after an hour, and one that finds the gate off looks again after a
// second.
func TestAProcessRecountsSearchUpkeepAfterItsDrawnTimeThenDaily(t *testing.T) {
	t.Parallel()
	db := storetest.Open(t)
	seedIssue(t, db, "DAILY", "DAILY-1", "A current issue")
	withCoverageWrite(t, db, func(tx pgx.Tx) { saveHeadIssueVector(t, tx, "DAILY-1", configuredIdentity) })
	applyMarks(t, db)

	start := time.Date(2026, 12, 28, 0, 0, 0, 0, time.UTC)
	fake := clocktest.New(start)
	waits, recounts := make(chan time.Time, 1), 0
	serving := make(chan struct{})
	close(serving)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	deps := withAfterRecountInputsLocked(t, CountsDeps{
		Store: db, Serving: serving, recountRandom: func() float64 { return 0.25 },
		Clock: waitClock{fake, func(until time.Time) { waits <- until }},
	}, func() { recounts++ })
	go func() {
		defer close(done)
		RunUpkeepRecount(ctx, deps)
	}()
	defer func() { cancel(); testwait.Receive(t, "the recount loop to stop", done) }()
	expect := func(what string, until time.Time, after int) {
		t.Helper()
		if got := testwait.Receive(t, what, waits); !got.Equal(until) || recounts != after {
			t.Fatalf("%s: the loop waits until %v after %d recounts, want %v after %d", what, got, recounts, until, after)
		}
		fake.AwaitArmedAt(t, what, until)
	}

	first := start.Add(6 * time.Hour)
	expect("the wait before the first recount", first, 0)
	fake.Set(first)
	second := first.Add(24 * time.Hour)
	expect("the wait after the first recount", second, 1)

	hold, err := db.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = hold.Rollback(context.Background()) }()
	mustExec(t, hold, `lock table handoffs in access exclusive mode`)
	fake.Set(second)
	storetest.WaitForLockWaiters(t, hold, 1)
	bound := second.Add(30 * time.Minute)
	fake.AwaitArmedAt(t, "the recount's bound", bound)
	fake.Set(bound)
	retried := bound.Add(time.Hour)
	expect("the wait after a recount that its bound ended", retried, 1)
	if err := hold.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the server to end the recount that its bound cut", func() bool {
		var free bool
		if err := db.Pool.QueryRow(ctx, upkeepRecountLock).Scan(&free); err != nil {
			t.Fatal(err)
		}
		return free
	})
	fake.Set(retried)
	third := retried.Add(24 * time.Hour)
	expect("the wait after the recount that ran again", third, 2)

	mustExec(t, db.Pool, `update search_upkeep_state set marking = false, activated_at = null where id`)
	fake.Set(third)
	expect("the wait with the gate off", third.Add(time.Second), 2)
}
