package ratelimit

import (
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// ageBudget moves the last write of caller's budget on scope back by age, which is how these tests
// let time pass without waiting.
func ageBudget(t *testing.T, pool *store.Pool, caller, scope string, age time.Duration) {
	t.Helper()
	tag, err := pool.Exec(t.Context(), `update github_caller_budgets set at = at - make_interval(secs => $3)
		where caller = $1 and scope = $2`, caller, scope, age.Seconds())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("age the budget of %s on %s: %d rows, %v", caller, scope, tag.RowsAffected(), err)
	}
}

// takes is how many of n calls budget let through on scope.
func takes(t *testing.T, budget *CallerBudget, scope string, n int) int {
	t.Helper()
	took := 0
	for range n {
		ok, err := budget.Take(t.Context(), scope, false)
		if err != nil {
			t.Fatalf("take a call of %s: %v", scope, err)
		}
		if ok {
			took++
		}
	}
	return took
}

// A budget of 20 calls an hour lets a burst of 2 through at once and then 18 an hour, so the
// busiest sixty minutes hold 20 calls. Each installation and each caller has a budget of its own.
func TestACallerBudgetHoldsAnyHourToItsCalls(t *testing.T) {
	pool := storetest.Open(t).Pool
	const scope = "installation:7"
	bot := NewCallerBudget(pool, "merge_bot", 20)
	if got := takes(t, bot, scope, 5); got != 2 {
		t.Fatalf("a fresh budget of 20 an hour let %d of 5 calls through at once, want its burst of 2", got)
	}
	if got := takes(t, bot, "installation:8", 5); got != 2 {
		t.Fatalf("another installation's budget let %d of 5 through, want its own burst of 2", got)
	}
	if got := takes(t, NewCallerBudget(pool, "api", 20), scope, 5); got != 2 {
		t.Fatalf("another caller's budget let %d of 5 through, want its own burst of 2", got)
	}
	// Spending as fast as the budget refills, 100 seconds at a time, for an hour: 18 calls.
	spent := 2
	for range 36 {
		ageBudget(t, pool, "merge_bot", scope, 100*time.Second)
		spent += takes(t, bot, scope, 5)
	}
	if spent != 20 {
		t.Fatalf("the busiest sixty minutes let %d calls through, want 20", spent)
	}
	// A quiet hour refills no more than the burst.
	ageBudget(t, pool, "merge_bot", scope, time.Hour)
	if got := takes(t, bot, scope, 5); got != 2 {
		t.Fatalf("after a quiet hour the budget let %d of 5 through, want its burst of 2", got)
	}
	// A write goes past the empty budget and leaves it a call below zero, so the next read waits
	// for two calls of refill, 400 seconds at 18 an hour, not one.
	if ok, err := bot.Take(t.Context(), scope, true); err != nil || !ok {
		t.Fatalf("a write on the empty budget answered %t, %v; want it taken", ok, err)
	}
	ageBudget(t, pool, "merge_bot", scope, 200*time.Second)
	if got := takes(t, bot, scope, 1); got != 0 {
		t.Fatal("a read 200 seconds after a write past the empty budget went through; want it held until the write is refilled")
	}
	ageBudget(t, pool, "merge_bot", scope, 200*time.Second)
	if got := takes(t, bot, scope, 1); got != 1 {
		t.Fatal("a read 400 seconds after a write past the empty budget was held; want it through")
	}
}
