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

// Remaining reports what a budget has left, never below 0, and Raise adds to it for every holder
// of the context: a budget of 2 spent 3 times has 0 left, and raised by 2 lets 2 more go and
// refuses the next. A context with no budget reports none and ignores Raise. Mutant: Raise adding
// to a refused count below 0 (one request goes, not two; fails).
func TestABudgetReportsWhatIsLeftAndRaisesForEveryHolder(t *testing.T) {
	t.Parallel()
	if _, ok := Remaining(context.Background()); ok {
		t.Fatal("a context with no budget reported one")
	}
	Raise(context.Background(), 5)
	ctx := WithBudget(context.Background(), 2)
	for range 3 {
		_ = Spend(ctx)
	}
	if left, ok := Remaining(ctx); !ok || left != 0 {
		t.Fatalf("a budget of 2 spent 3 times has %d left (%t), want 0", left, ok)
	}
	holder := context.WithValue(ctx, struct{}{}, "holder")
	Raise(ctx, 2)
	if left, _ := Remaining(holder); left != 2 {
		t.Fatalf("raised by 2, another holder sees %d left, want 2", left)
	}
	if Spend(holder) != nil || Spend(ctx) != nil || !errors.Is(Spend(holder), ErrBudgetSpent) {
		t.Errorf("a budget raised by 2 must let 2 requests go and refuse the third")
	}
}

// A reservation takes its requests from the budget when it is made, so later requests cannot spend
// them: with a budget of 4, a reservation of 2 leaves 2. A request under the reservation's ctx but
// outside a read attempt, as a token mint, spends from the budget, leaving 1; a request without the
// reservation spends that 1 and the next is refused; the read attempt's first two requests use the
// reservation and its third spends from the budget, which is refused. A reservation of 2 with 1 left
// takes the 1, and one that needs at least 2 is refused. Release gives back what a reservation holds
// unused, and only once. Mutants: Reserve not taking from the budget (the fifth request goes;
// fails); a mint using the reservation (the attempt's second request is refused; fails); Release
// giving back used requests (more than 1 left at the end; fails); Reserve ignoring its least (the
// reservation that needs 2 goes; fails).
func TestAReservationKeepsItsRequestsForTheWorkThatMadeIt(t *testing.T) {
	t.Parallel()
	ctx := WithBudget(context.Background(), 4)
	reserved, ok := Reserve(ctx, 2, 2)
	if left, _ := Remaining(ctx); !ok || left != 2 {
		t.Fatalf("a reservation of 2 of a budget of 4 left %d (%t), want 2", left, ok)
	}
	if err := Spend(reserved); err != nil {
		t.Fatalf("a request outside the read attempt was refused: %v", err)
	}
	if Spend(ctx) != nil || !errors.Is(Spend(ctx), ErrBudgetSpent) {
		t.Errorf("requests without the reservation must spend the 1 left and be refused after it")
	}
	read, _ := Begin(reserved, DeliveryReconcile)
	if Spend(read) != nil || Spend(read) != nil {
		t.Errorf("the read attempt's first two requests under a reservation of 2 must go")
	}
	if err := Spend(read); !errors.Is(err, ErrBudgetSpent) {
		t.Errorf("a third request of the attempt answered %v, want ErrBudgetSpent", err)
	}
	Release(reserved)
	if left, _ := Remaining(ctx); left != 0 {
		t.Errorf("releasing a used reservation left %d, want 0", left)
	}
	Raise(ctx, 1)
	if _, ok := Reserve(ctx, 2, 2); ok {
		t.Fatalf("a reservation that needs 2 went with 1 left")
	}
	partial, ok := Reserve(ctx, 2, 1)
	if left, _ := Remaining(ctx); !ok || left != 0 {
		t.Fatalf("a reservation of 2 with 1 left left %d (%t), want 0", left, ok)
	}
	Release(partial)
	Release(partial)
	if left, _ := Remaining(ctx); left != 1 {
		t.Errorf("an unused reservation of 1 released twice left %d, want 1", left)
	}
}

// A reservation's least holds against a spend that lands between Reserve's reading of the budget
// and its taking: with 11 left, a reservation of up to 11 that needs at least 11 reads 11, a
// competing request then spends 1, and the reservation is refused and leaves the 10 for others.
// The test is not parallel, as it sets the seam every Reserve passes. The control: a Reserve that
// checks its least once, before it retries a take that another spend raced, takes 10.
func TestAReservationsLeastHoldsAgainstACompetingSpend(t *testing.T) {
	ctx := WithBudget(context.Background(), 11)
	raced := false
	reserveRace = func() {
		if !raced {
			raced = true
			if err := Spend(ctx); err != nil {
				t.Errorf("the competing request was refused: %v", err)
			}
		}
	}
	t.Cleanup(func() { reserveRace = nil })
	held, ok := Reserve(ctx, 11, 11)
	if !raced {
		t.Fatal("the competing spend never ran between Reserve's reading and its taking")
	}
	if ok {
		Release(held)
		t.Fatalf("a reservation that needs 11 went after a competing spend left 10")
	}
	if left, _ := Remaining(ctx); left != 10 {
		t.Errorf("after the refused reservation %d are left, want 10", left)
	}
}
