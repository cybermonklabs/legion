package measures

import (
	"math"
	"math/rand/v2"
	"slices"
	"sync"
	"testing"
	"time"
)

// unindexed is a copy of parts that carries no index, read by selection across its lists or by a
// merge and a sort (MergedSamples' other two answers).
func unindexed(parts []DayPart) []DayPart {
	copied := slices.Clone(parts)
	for index := range copied {
		copied[index].samples, copied[index].ordinal = nil, 0
	}
	return copied
}

// sameSamples reports where got, an index's answer, and want, the selection's or the sort's, differ:
// their length, any rank, the largest sample, or a quantile of any of ps, each compared by its bits.
func sameSamples(got, want SortedSamples) (string, bool) {
	if got.Len() != want.Len() {
		return "the count", false
	}
	for k := range want.Len() {
		if math.Float64bits(got.At(k)) != math.Float64bits(want.At(k)) {
			return "a rank", false
		}
	}
	if want.Len() == 0 {
		return "", true
	}
	if math.Float64bits(got.Max()) != math.Float64bits(want.Max()) {
		return "the largest", false
	}
	for _, p := range []float64{0, 0.1, 0.25, 0.5, 0.75, 0.9, 0.99, 1} {
		if math.Float64bits(got.Quantile(p)) != math.Float64bits(want.Quantile(p)) {
			return "a quantile", false
		}
	}
	return "", true
}

// TestAnIndexedWindowReadsEveryRankTheSortDoes (dispatch://INFRA-2918, T33's recompute): over lists
// of parts drawn at random, a series' days interleaved with another series' (empty days, a day of
// one sample, days of one value repeated, values drawn from a few so ties stand at every rank, the
// two infinities beside finite values), each day's samples sorted as the stored figures' fold sorts
// them, the index (IndexSamples) answers every window of consecutive parts (every first and last
// part, each window one range of the fold, so each rank of each range in turn loses a day that
// held it and gains one) as the selection across the window's lists answers it: its count, every
// rank, its largest and its quantiles, bit for bit. Each window that holds a sample reads the
// index, and one of none answers no sample.
func TestAnIndexedWindowReadsEveryRankTheSortDoes(t *testing.T) {
	t.Parallel()
	random := rand.New(rand.NewPCG(2918, 33))
	day := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	pools := [][]float64{{3}, {0, 1}, {0, 1, 2, 5, 5.5}, {math.Inf(-1), -2, 0, 7, math.Inf(1)}, {0.1, 0.2, 0.30000000000000004, 0.3, 1e-300, 1e300}}
	windows := 0
	for trial := range 400 {
		pool := pools[trial%len(pools)]
		var parts []DayPart
		for at := range 1 + random.IntN(24) {
			when := day.AddDate(0, 0, at)
			var samples []float64
			switch random.IntN(6) {
			case 0:
			case 1:
				samples = []float64{pool[random.IntN(len(pool))]}
			case 2:
				value := pool[random.IntN(len(pool))]
				for range 1 + random.IntN(5) {
					samples = append(samples, value)
				}
			default:
				for range 1 + random.IntN(9) {
					samples = append(samples, pool[random.IntN(len(pool))])
				}
			}
			slices.Sort(samples)
			parts = append(parts, DayPart{Series: SeriesMinutes, Day: when, N: len(samples), Samples: samples})
			if random.IntN(2) == 0 {
				parts = append(parts, DayPart{Series: SeriesDeploys, Day: when, N: 1})
			}
		}
		plain := unindexed(parts)
		IndexSamples(parts)
		for first := range len(parts) + 1 {
			for last := first; last <= len(parts); last++ {
				got, want := MergedSamples(parts[first:last], SeriesMinutes), MergedSamples(plain[first:last], SeriesMinutes)
				if what, same := sameSamples(got, want); !same {
					t.Fatalf("trial %d, parts %d to %d of %d: the index answers %s otherwise than the selection", trial, first, last, len(parts), what)
				}
				if got.Indexed() != (want.Len() > 0) {
					t.Fatalf("trial %d, parts %d to %d: the window of %d samples reads the index %t", trial, first, last, want.Len(), got.Indexed())
				}
				windows++
			}
		}
	}
	t.Logf("%d windows of 400 lists of parts read alike", windows)
}

// TestAListThatCannotBeIndexedReadsAsItDid: a series whose parts hold a -0, a NaN or samples out of
// order is not indexed, nor are parts that are not consecutive parts of one indexed list (one
// left out between them, or two lists' parts), nor a part no list indexed beside indexed ones: each
// answers what the selection or the merge and sort answer, and reads no index. Another series of
// the same list is indexed all the same.
func TestAListThatCannotBeIndexedReadsAsItDid(t *testing.T) {
	t.Parallel()
	day := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	part := func(at int, series string, samples ...float64) DayPart {
		return DayPart{Series: series, Day: day.AddDate(0, 0, at), N: len(samples), Samples: samples}
	}
	for _, held := range [][]float64{{math.Copysign(0, -1), 1}, {math.NaN(), 1}, {2, 1}} {
		parts := []DayPart{part(0, SeriesMinutes, 0, 3), part(1, SeriesMinutes, held...), part(2, SeriesMinutes, 1, 1, 4), part(0, "other", 1, 2), part(1, "other", 2)}
		plain := unindexed(parts)
		IndexSamples(parts)
		for first := range 3 {
			for last := first + 1; last <= 3; last++ {
				got, want := MergedSamples(parts[first:last], SeriesMinutes), MergedSamples(plain[first:last], SeriesMinutes)
				if what, same := sameSamples(got, want); got.Indexed() || !same {
					t.Errorf("a series holding %v, parts %d to %d: indexed %t, %s differs", held, first, last, got.Indexed(), what)
				}
			}
		}
		if other := MergedSamples(parts[3:], "other"); !other.Indexed() || other.Len() != 3 {
			t.Errorf("beside a series holding %v, the other series reads the index %t and %d samples, want true and 3", held, other.Indexed(), other.Len())
		}
	}
	parts := []DayPart{part(0, SeriesMinutes, 1, 2), part(1, SeriesMinutes, 3), part(2, SeriesMinutes, 0, 9)}
	again := slices.Clone(parts)
	IndexSamples(parts)
	IndexSamples(again)
	for _, mixed := range [][]DayPart{
		{parts[0], parts[2]},
		{parts[0], again[1]},
		{parts[1], parts[0]},
		{parts[0], unindexed(parts)[1]},
	} {
		got, want := MergedSamples(mixed, SeriesMinutes), MergedSamples(unindexed(mixed), SeriesMinutes)
		if what, same := sameSamples(got, want); got.Indexed() || !same {
			t.Errorf("parts that are no window of one list: indexed %t, %s differs", got.Indexed(), what)
		}
	}
}

// TestAnIndexIsBuiltOnceForEveryGoroutineThatReadsIt: the stored figures' fold reads one group's
// parts on several goroutines at once (figureFoldWorkers), so the first reads of a series' index
// race to build it; every one reads the index the one build made, each window's answer the
// selection's (run with -race).
func TestAnIndexIsBuiltOnceForEveryGoroutineThatReadsIt(t *testing.T) {
	t.Parallel()
	random := rand.New(rand.NewPCG(2918, 34))
	day := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	var parts []DayPart
	for at := range 60 {
		samples := make([]float64, random.IntN(12))
		for index := range samples {
			samples[index] = float64(random.IntN(40))
		}
		slices.Sort(samples)
		parts = append(parts, DayPart{Series: SeriesMinutes, Day: day.AddDate(0, 0, at), N: len(samples), Samples: samples})
	}
	plain := unindexed(parts)
	IndexSamples(parts)
	var group sync.WaitGroup
	failed := make(chan string, 8)
	for worker := range 8 {
		group.Go(func() {
			for first := worker; first < len(parts); first += 8 {
				for last := first + 1; last <= len(parts); last++ {
					if what, same := sameSamples(MergedSamples(parts[first:last], SeriesMinutes), MergedSamples(plain[first:last], SeriesMinutes)); !same {
						failed <- what
						return
					}
				}
			}
		})
	}
	group.Wait()
	close(failed)
	for what := range failed {
		t.Errorf("a window read on one of 8 goroutines answers %s otherwise than the selection", what)
	}
}
