package metrics

import (
	"fmt"
	"slices"
	"time"
)

// buffersNotBelow describes each plan that does not read fewer shared buffers.
// Each pair holds the custom plan's count first and the generic plan's second.
func buffersNotBelow(name string, main, head [2]int64) []string {
	var failures []string
	for i, plan := range [...]string{"custom", "generic"} {
		if head[i] >= main[i] {
			failures = append(failures, fmt.Sprintf("%s: under the %s plan the new statement reads %d shared buffers at its top node, not below main's %d",
				name, plan, head[i], main[i]))
		}
	}
	return failures
}

// medianTime is the median of times, the mean of the two in the middle where their number is even.
func medianTime(times []time.Duration) time.Duration {
	sorted := slices.Clone(times)
	slices.Sort(sorted)
	middle := len(sorted) / 2
	if len(sorted)%2 == 1 {
		return sorted[middle]
	}
	return (sorted[middle-1] + sorted[middle]) / 2
}

// percentileTime is the nearest-rank percentile of times: the smallest time at or above percent of
// them.
func percentileTime(times []time.Duration, percent int) time.Duration {
	sorted := slices.Clone(times)
	slices.Sort(sorted)
	rank := (percent*len(sorted) + 99) / 100
	return sorted[max(rank, 1)-1]
}

