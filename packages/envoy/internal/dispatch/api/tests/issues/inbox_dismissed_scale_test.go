//go:build testhooks

package issues_test

import (
	"math"
	"time"
)

func nearestRank(sorted []time.Duration, quantile float64) time.Duration {
	rank := int(math.Ceil(quantile*float64(len(sorted)))) - 1
	return sorted[max(rank, 0)]
}

func msOf(taken time.Duration) float64 {
	return float64(taken.Microseconds()) / 1000
}
