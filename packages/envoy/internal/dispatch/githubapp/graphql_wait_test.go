package githubapp

import (
	"math"
	"math/big"
	"testing"
	"time"
)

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
