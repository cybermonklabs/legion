package main

import (
	"math"
	"testing"
)

// Of two waits at a lock, one took under 2 ms and the other between 1 s and 2 s. The 99th
// percentile is in the bucket of the slower wait, so the report's p99 is that bucket's bound,
// 2,000 ms; a p99 of 2 ms would say that no wait of the window took longer than 2 ms.
func TestTheP99OfTwoLockWaitsIsTheBucketOfTheSlowerOne(t *testing.T) {
	t.Parallel()
	timer := summarizeLockTimer([]histBucket{
		{0.001, 0}, {0.002, 1}, {0.5, 1}, {1, 1}, {2, 2}, {5, 2}, {math.Inf(1), 2},
	})
	if timer.Count != 2 {
		t.Fatalf("count = %v, want 2", timer.Count)
	}
	if timer.P50Ms == nil || timer.P99Ms == nil {
		t.Fatalf("p50 = %v, p99 = %v: a window of two waits reports both percentiles", timer.P50Ms, timer.P99Ms)
	}
	if *timer.P50Ms != 2 {
		t.Errorf("p50 = %v ms, want 2 ms, the bucket of the faster wait", *timer.P50Ms)
	}
	if *timer.P99Ms != 2000 {
		t.Errorf("p99 = %v ms, want 2000 ms, the bucket of the slower wait", *timer.P99Ms)
	}
}
