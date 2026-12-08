package cijobs

import "cmp"

const PercentileRule = "nearest rank: sorted value at rank ceil(p*n/100)"

// NearestRank returns an observed value from an ascending sample, without copying or sorting.
// The empty sample returns zero; p must be between 1 and 100, inclusive.
func NearestRank[T cmp.Ordered](sorted []T, p int) T {
	if p < 1 || p > 100 {
		panic("percentile must be between 1 and 100")
	}
	if len(sorted) == 0 {
		var zero T
		return zero
	}
	rank := len(sorted)/100*p + (len(sorted)%100*p+99)/100
	return sorted[rank-1]
}
