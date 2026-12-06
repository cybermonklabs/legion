package measures

import (
	"math"
	"slices"
)

// SortedSamples is every sample of one series among a set of parts, in ascending order: the one
// list a quantile reads (MergedSamples). It is that list merged and sorted; or, where each part's
// samples already ascend and hold no -0 and no NaN (SortableSamples), the parts' lists as they
// stand, of which each rank a fold reads is selected across the lists when it is read (At); or,
// where the parts are a window of a list of parts indexed (IndexSamples), that window of the
// index, of which each rank is read by one descent of its tree (samples_index.go).
//
// The stored figures fold one series' days into many ranges, each of up to 85 days (evals,
// figures.go), so the fold sorts each day's samples once, and every range that holds the day
// reads them sorted: a range's median and 90th percentile are two selections across its days'
// lists, each of the two adjacent ranks a quantile reads (adjacent), where a merge and a sort of
// every sample is paid again for each range. k8 measured selection on the bench's busiest quantile
// series (dispatch://INFRA-2916, k8 phase C, qbench), one rank at a time: for the ranges a change
// 60 days back rewrites, selection took 19-26 ms where the merge and sort took 108-227 ms, and the
// two answered every range alike, bit for bit. A rank selected is the value the sort puts at that
// rank: the lists hold no -0 and no NaN, and of the values left no two that compare equal differ in
// their bits. The stored figures' fold reads its ranges' ranks from the index of each group's
// parts (IndexSamples), which answers the same ranks in O(log n) a rank.
type SortedSamples struct {
	// merged is the sorted merge, nil where lists or ranks answers.
	merged []float64
	// lists is the parts' sorted lists, each non-empty, read by selection; nil where merged or
	// ranks answers.
	lists [][]float64
	// ranks is the index whose parts from to to are the window s is, nil where merged or lists
	// answers.
	ranks    *rankTree
	from, to int32
	n        int
}

// Len is how many samples s holds.
func (s SortedSamples) Len() int { return s.n }

// At is the k-th smallest sample (from 0) of s; k is below Len.
func (s SortedSamples) At(k int) float64 {
	switch {
	case s.ranks != nil:
		return s.ranks.kth(s.from, s.to, k)
	case s.lists == nil:
		return s.merged[k]
	}
	if k == s.n-1 {
		largest := math.Inf(-1)
		for _, list := range s.lists {
			largest = max(largest, list[len(list)-1])
		}
		return largest
	}
	value, _ := kth(s.lists, k)
	return value
}

// Indexed reports whether s reads its ranks from an index (IndexSamples).
func (s SortedSamples) Indexed() bool { return s.ranks != nil }

// adjacent is the k-th and the (k+1)-th smallest samples (from 0) of s; k+1 is below Len. The
// merged list answers both by index, the lists by one selection (kth), where At would select each
// rank across the lists again, and the index by one descent of its tree for each.
func (s SortedSamples) adjacent(k int) (float64, float64) {
	switch {
	case s.ranks != nil:
		return s.ranks.kth(s.from, s.to, k), s.ranks.kth(s.from, s.to, k+1)
	case s.lists == nil:
		return s.merged[k], s.merged[k+1]
	}
	return kth(s.lists, k)
}

// Max is the largest sample of s, which holds at least one.
func (s SortedSamples) Max() float64 { return s.At(s.n - 1) }

// Quantile is p's quantile of s, which holds at least one sample, by Quantile's rule: linear
// between the two nearest ranks, each product converted to float64 before the sum it feeds, for
// the reason Quantile gives. It reads the two ranks together (adjacent), which across the lists is
// one selection where two reads of At would be two.
func (s SortedSamples) Quantile(p float64) float64 {
	i := float64(float64(s.n-1) * p)
	lo := int(math.Floor(i))
	if lo+1 >= s.n {
		return s.At(s.n - 1)
	}
	low, high := s.adjacent(lo)
	return interpolateQuantile(low, high, i-float64(lo))
}

// interpolateQuantile is the point frac of the way from low to high, frac in [0, 1). Where
// high-low is a finite number it is Quantile's arithmetic and no other: the step is converted to
// float64 before the sum it feeds, so a build that fuses them answers what one that does not
// answers. Where high-low is not finite the plain step is wrong: it overflows to ±Inf for finite
// samples of opposite sign near the float64 limit, and it is NaN for two equal infinities or, with
// frac 0, for an infinity beside any other sample (±Inf × 0). There the rank itself decides:
// frac 0 or two equal samples read low, an infinity beside a finite sample reads that infinity,
// two opposite infinities read NaN, and finite samples whose difference overflowed are weighed
// one by one.
func interpolateQuantile(low, high, frac float64) float64 {
	diff := high - low
	if !math.IsInf(diff, 0) && !math.IsNaN(diff) {
		return low + float64(diff*frac)
	}
	switch {
	case frac == 0 || low == high:
		return low
	case math.IsInf(low, 0) && math.IsInf(high, 0):
		return math.NaN()
	case math.IsInf(low, 0):
		return low
	case math.IsInf(high, 0):
		return high
	}
	return float64(low*(1-frac)) + float64(high*frac)
}

// MergedSamples is every sample of series among parts in ascending order: the one list a quantile
// reads. Where the parts of series among parts are consecutive parts of a list indexed
// (IndexSamples), it reads them from the index; where each part of series among parts holds
// samples that already ascend and hold no -0 and no NaN (as the stored figures' fold leaves them),
// it reads their lists as they stand (SortedSamples); each of the two answers every rank as the
// sort would. Else it merges them, in the parts' order, and sorts the merge. A part read for a
// request holds its samples in the order they were stored, whose first descent ends the check.
func MergedSamples(parts []DayPart, series string) SortedSamples {
	if indexed, ok := indexedSamples(parts, series); ok {
		return indexed
	}
	var lists [][]float64
	n, ascending := 0, true
	for _, part := range parts {
		if part.Series != series || len(part.Samples) == 0 {
			continue
		}
		lists = append(lists, part.Samples)
		n += len(part.Samples)
		ascending = ascending && ascends(part.Samples)
	}
	switch {
	case len(lists) == 0:
		return SortedSamples{}
	case ascending && len(lists) == 1:
		return SortedSamples{merged: lists[0], n: n}
	case ascending:
		return SortedSamples{lists: lists, n: n}
	}
	merged := slices.Concat(lists...)
	slices.Sort(merged)
	return SortedSamples{merged: merged, n: n}
}

// ascends reports whether samples are in ascending order and hold no -0 and no NaN
// (SortableSamples): over samples with no NaN, which SortableSamples refuses, slices.IsSorted's
// order is <.
func ascends(samples []float64) bool {
	return slices.IsSorted(samples) && SortableSamples(samples)
}

// SortableSamples reports whether samples hold no -0 and no NaN, the lists MergedSamples reads as
// they stand once sorted: sorted, such a list holds each value at the one rank selection finds it
// at. A -0 beside a 0, which the sort holds equal, may stand on either side of it after a sort,
// and a quantile that reads the two would differ in its sign of zero between the sort and a
// selection.
func SortableSamples(samples []float64) bool {
	for _, value := range samples {
		if math.IsNaN(value) || value == 0 && math.Signbit(value) {
			return false
		}
	}
	return true
}

// kth is the k-th and the (k+1)-th smallest values (from 0) of the union of lists, each sorted
// ascending and non-empty, k+1 below their total length, exactly: each round counts every list's
// values below and equal to a pivot, the weighted median of the lists' middle values (so a round
// leaves at least a quarter of what remains behind; weightedMiddle), by binary search, and keeps
// the side that holds rank k, until the pivot's values hold it.
//
// That round answers rank k+1 too. The windows' values equal to the pivot hold their ranks less to
// less+equal-1, so where k+1 < less+equal rank k+1 is the pivot again. Otherwise it is the smallest
// value of the lists above the pivot: the smallest list[through] of the lists whose through is
// below their length, since the values of each list before through are at most the pivot and
// those from through on are above it. Within the list's window (lo to hi) that is what through
// counts. A value before lo was dropped by a round that raised lo, as at most that round's pivot,
// and that round left only values above its pivot in the windows, this pivot among them. A value
// at hi or beyond was dropped by a round that lowered hi, as at least that round's pivot, and that
// round left only values below its pivot in the windows, this pivot among them. The value at rank
// k+1 is the one the sort puts there, bit for bit, for the reason SortedSamples gives.
func kth(lists [][]float64, k int) (float64, float64) {
	// One allocation holds every list's window, which a round orders by its middle value: a fold
	// of a range's quantiles selects for each of them, and garbage collection was 13 % of the CPU
	// of a pass that rewrites the stored figures (dispatch://INFRA-2916, phase H). A window names
	// its list by index and holds no pointer, so the collector has nothing to scan in it and a
	// swap moves it without a write barrier.
	windows := make([]listWindow, len(lists))
	for i, list := range lists {
		windows[i] = listWindow{list: i, hi: len(list)}
	}
	for {
		// The windows that hold values come first.
		live, total := 0, 0
		for i := range windows {
			if w := windows[i]; w.hi > w.lo {
				w.middle = lists[w.list][w.lo+(w.hi-w.lo)/2]
				windows[i], windows[live] = windows[live], w
				live, total = live+1, total+w.hi-w.lo
			}
		}
		pivot := weightedMiddle(windows[:live], (total+1)/2)
		less, equal := 0, 0
		for i := range windows {
			w := &windows[i]
			values := lists[w.list][w.lo:w.hi]
			below := firstAtLeast(values, pivot)
			through := below + firstAbove(values[below:], pivot)
			w.below, w.through = w.lo+below, w.lo+through
			less += below
			equal += through - below
		}
		switch {
		case k < less:
			for i := range windows {
				windows[i].hi = windows[i].below
			}
		case k+1 < less+equal:
			return pivot, pivot
		case k < less+equal:
			next := math.Inf(1)
			for _, w := range windows {
				if list := lists[w.list]; w.through < len(list) {
					next = min(next, list[w.through])
				}
			}
			return pivot, next
		default:
			k -= less + equal
			for i := range windows {
				windows[i].lo = windows[i].through
			}
		}
	}
}

// weightedMiddle is the smallest middle value m of windows (each holding values, at least one
// window) whose windows with a middle value at most m hold at least need of their values: the
// middle value at which the windows, ordered by it, first hold half of every value they hold, the
// round's pivot (kth). It selects it as a quickselect does, in time linear in the windows on
// average, with no sort of every window each round (dispatch://INFRA-2918, T33). The value is one
// and the same whatever order windows are in, so each round's pivot, and with it every rank kth
// answers, is the sort's. It reorders windows.
func weightedMiddle(windows []listWindow, need int) float64 {
	for {
		if len(windows) == 1 {
			return windows[0].middle
		}
		pivot := middleOfThree(windows)
		// Three parts, in place: the middle values below the pivot, those equal to it, and those
		// above it (windows[:lt], windows[lt:gt], windows[gt:]).
		lt, i, gt := 0, 0, len(windows)
		below, equal := 0, 0
		for i < gt {
			w := windows[i]
			switch {
			case w.middle < pivot:
				windows[i], windows[lt] = windows[lt], w
				below += w.hi - w.lo
				lt, i = lt+1, i+1
			case w.middle > pivot:
				gt--
				windows[i], windows[gt] = windows[gt], w
			default:
				equal += w.hi - w.lo
				i++
			}
		}
		switch {
		case below >= need:
			windows = windows[:lt]
		case below+equal >= need:
			return pivot
		default:
			need -= below + equal
			windows = windows[gt:]
		}
	}
}

// middleOfThree is the median of the middle values of the first, the middle and the last of
// windows: a quickselect's pivot that sorted or reversed windows do not drive to its worst case.
func middleOfThree(windows []listWindow) float64 {
	a, b, c := windows[0].middle, windows[len(windows)/2].middle, windows[len(windows)-1].middle
	if a > b {
		a, b = b, a
	}
	if b > c {
		b = c
	}
	return max(a, b)
}

// firstAtLeast is the index of the first of values, which ascend, that is at least x, or
// len(values) where none is: sort.SearchFloat64s, with no function call per probe.
func firstAtLeast(values []float64, x float64) int {
	lo, hi := 0, len(values)
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		if values[mid] < x {
			lo = mid + 1
		} else {
			hi = mid
		}
	}
	return lo
}

// firstAbove is the index of the first of values, which ascend, that is above x, or len(values)
// where none is.
func firstAbove(values []float64, x float64) int {
	lo, hi := 0, len(values)
	for lo < hi {
		mid := int(uint(lo+hi) >> 1)
		if values[mid] > x {
			hi = mid
		} else {
			lo = mid + 1
		}
	}
	return lo
}

// listWindow is one list of a selection (kth), by its index among the lists: the values it still
// holds (lo to hi), the ends of those below and up to the round's pivot (below, through), and its
// middle value.
type listWindow struct {
	list, lo, hi, below, through int
	middle                       float64
}
