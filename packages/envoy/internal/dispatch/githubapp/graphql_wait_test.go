package githubapp

import (
	"math"
	"math/big"
	"testing"
	"time"
)

// GraphQLWait is the wait that keeps a reader inside its share of GitHub's 60 seconds of GraphQL
// processing a minute: a query of d under a budget of B a minute is followed by d × (60 s − B) / B,
// rounded down to the nanosecond. The rows hold budgets whose ratio to the rest of the minute is
// whole (20 s and 30 s, the window's and the CI reconcile's) and budgets whose ratio is not (25 s,
// 45 s, 7 s), the full minute, which leaves no wait, and queries long enough that the product of a
// nanosecond duration and a budget overflows 64 bits, which saturate.
func TestGraphQLWaitIsExactForEveryBudget(t *testing.T) {
	t.Parallel()
	const maxDuration = time.Duration(math.MaxInt64)
	for _, row := range []struct {
		took, budget, want time.Duration
	}{
		{time.Second, 20 * time.Second, 2 * time.Second},
		{time.Second, 25 * time.Second, 1400 * time.Millisecond},
		{time.Second, 30 * time.Second, time.Second},
		{time.Second, 45 * time.Second, 333333333 * time.Nanosecond},
		{time.Second, 7 * time.Second, 7571428571 * time.Nanosecond},
		{time.Second, time.Minute, 0},
		{11100 * time.Millisecond / 9, 20 * time.Second, 2 * (11100 * time.Millisecond / 9)},
		{0, 20 * time.Second, 0},
		{-time.Second, 20 * time.Second, 0},
		{maxDuration, 30 * time.Second, maxDuration},
		{maxDuration, 20 * time.Second, maxDuration},
		{maxDuration, 45 * time.Second, maxDuration / 3},
		{maxDuration / 2, 10 * time.Second, maxDuration},
		{maxDuration / 2, 25 * time.Second, 6456360425798343064 * time.Nanosecond},
	} {
		if got := GraphQLWait(row.took, row.budget); got != row.want {
			t.Errorf("GraphQLWait(%s, %s) = %s, want %s", row.took, row.budget, got, row.want)
		}
	}
}

// Over every millisecond of a minute's query and every whole second of budget, GraphQLWait is the
// exact quotient, computed here in arbitrary precision rather than by the function's own steps.
func TestGraphQLWaitMatchesArbitraryPrecision(t *testing.T) {
	t.Parallel()
	for budget := time.Second; budget <= time.Minute; budget += time.Second {
		for took := time.Millisecond; took <= time.Minute; took += 997 * time.Microsecond {
			want := new(big.Int).Mul(big.NewInt(int64(took)), big.NewInt(int64(time.Minute-budget)))
			want.Quo(want, big.NewInt(int64(budget)))
			if got := GraphQLWait(took, budget); int64(got) != want.Int64() {
				t.Fatalf("GraphQLWait(%s, %s) = %s, want %s", took, budget, got, time.Duration(want.Int64()))
			}
		}
	}
}
