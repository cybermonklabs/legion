package githubapp

import (
	"math"
	"math/bits"
	"time"
)

func GraphQLWait(took, budget time.Duration) time.Duration {
	if took <= 0 || budget >= time.Minute {
		return 0
	}
	if budget <= 0 {
		return time.Duration(math.MaxInt64)
	}
	high, low := bits.Mul64(uint64(took), uint64(time.Minute-budget))
	if high >= uint64(budget) {
		return time.Duration(math.MaxInt64)
	}
	wait, _ := bits.Div64(high, low, uint64(budget))
	if wait > math.MaxInt64 {
		return time.Duration(math.MaxInt64)
	}
	return time.Duration(wait)
}
