package githubreads

import (
	"context"
	"errors"
	"sync"
	"testing"
)

// A budget of n lets n requests go and refuses every one after, whatever goroutine sends it; a
// context with no budget is never refused. Mutant: Spend with no count (the 4th request goes;
// fails).
func TestABudgetLetsItsRequestsGoAndRefusesTheRest(t *testing.T) {
	t.Parallel()
	if err := Spend(context.Background()); err != nil {
		t.Fatalf("a context with no budget refused a request: %v", err)
	}
	ctx := WithBudget(context.Background(), 3)
	var wg sync.WaitGroup
	results := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results <- Spend(ctx)
		}()
	}
	wg.Wait()
	close(results)
	sent, refused := 0, 0
	for err := range results {
		switch {
		case err == nil:
			sent++
		case errors.Is(err, ErrBudgetSpent):
			refused++
		default:
			t.Fatalf("Spend answered %v, want nil or ErrBudgetSpent", err)
		}
	}
	if sent != 3 || refused != 5 {
		t.Fatalf("8 requests against a budget of 3: %d sent and %d refused, want 3 and 5", sent, refused)
	}
	if err := Spend(WithBudget(ctx, 1)); err != nil {
		t.Errorf("a new budget under a spent one refused its first request: %v", err)
	}
}

// Spent counts the requests a budget let through and none it refused: 0 before any, 2 after two of
// a budget of 3, and 3 after five; a context with no budget spent none. A budget set under another
// counts its own requests alone and leaves the other's count as it was. Mutant: Spent answering the
// budget's size (2 after two requests: 3; fails).
func TestSpentCountsTheRequestsABudgetLetThrough(t *testing.T) {
	t.Parallel()
	if got := Spent(context.Background()); got != 0 {
		t.Fatalf("a context with no budget spent %d requests, want 0", got)
	}
	ctx := WithBudget(context.Background(), 3)
	if got := Spent(ctx); got != 0 {
		t.Fatalf("a budget of 3 spent %d requests before any, want 0", got)
	}
	for range 2 {
		if err := Spend(ctx); err != nil {
			t.Fatalf("a budget of 3 refused one of its first two requests: %v", err)
		}
	}
	if got := Spent(ctx); got != 2 {
		t.Fatalf("a budget of 3 spent %d requests after two, want 2", got)
	}
	for range 3 {
		_ = Spend(ctx)
	}
	if got := Spent(ctx); got != 3 {
		t.Fatalf("a budget of 3 spent %d requests after five, two of them refused, want 3", got)
	}
	inner := WithBudget(ctx, 5)
	if err := Spend(inner); err != nil {
		t.Fatalf("a new budget under a spent one refused its first request: %v", err)
	}
	if got, outer := Spent(inner), Spent(ctx); got != 1 || outer != 3 {
		t.Fatalf("the inner budget spent %d requests and the outer %d, want 1 and 3", got, outer)
	}
}
