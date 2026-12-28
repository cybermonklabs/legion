package main

import (
	"fmt"
	"math"
	"slices"
)

type report struct {
	prefix string
	failed int
}

func (r *report) result(format string, args ...any) {
	fmt.Printf("RESULT "+r.prefix+" "+format+"\n", args...)
}

func (r *report) fail(format string, args ...any) {
	r.failed++
	fmt.Printf("FAIL "+r.prefix+" "+format+"\n", args...)
}

func median(values []float64) float64 {
	if len(values) == 0 {
		return -1
	}
	sorted := slices.Sorted(slices.Values(values))
	middle := len(sorted) / 2
	if len(sorted)%2 == 0 {
		return (sorted[middle-1] + sorted[middle]) / 2
	}
	return sorted[middle]
}

func percentile(values []float64, p float64) float64 {
	if len(values) == 0 {
		return -1
	}
	sorted := slices.Sorted(slices.Values(values))
	rank := int(math.Ceil(p*float64(len(sorted)))) - 1
	return sorted[min(max(rank, 0), len(sorted)-1)]
}
