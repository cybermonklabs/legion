package main

import (
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
)

// Dispatch's advisory-lock registry times each lock its Go code takes, by the lock's registry row:
// envoy_dispatch_advisory_lock_wait_seconds is the time of the lock statement, and
// envoy_dispatch_advisory_lock_hold_seconds the time from the grant to the end of its transaction,
// to the rollback of the savepoint it was taken under, to the unlock of a session lock, or to the
// close of its connection (internal/dispatch/store/advisorystore). The sampler keeps both from the first and the latest
// in-window scrape of /metrics alone (lockScrapes), and summarizeAdvisoryLocks reads the window's
// waits and holds of each lock from the histograms' deltas between the two.

const (
	advisoryLockWaitMetric = advisoryLockPrefix + "wait_seconds"
	advisoryLockHoldMetric = advisoryLockPrefix + "hold_seconds"
)

// advisoryLockTimes is one advisory lock's waits and holds over the window. The optional
// wait-bound fields give the count and share of waits at most lockWaitBound. They are absent
// when there were no waits or no bucket with that bound.
type advisoryLockTimes struct {
	Wait                lockTimer `json:"wait"`
	Hold                lockTimer `json:"hold"`
	WaitsAtMost50Ms     *float64  `json:"waits_at_most_50ms,omitempty"`
	WaitShareAtMost50Ms *float64  `json:"wait_share_at_most_50ms,omitempty"`
}

// lockWaitBound is the 50 ms bound on one wait for a lock, in seconds. The reading held to it is
// the share of a lock's waits at most this long, which the wait histogram's bucket of this upper
// bound counts (advisorystore's buckets hold 0.05).
const lockWaitBound = 0.05

// lockTimer is one histogram of one lock over the window: the count of observations and the upper
// bounds, in ms, of the buckets that hold the 50th and the 99th percentile. A percentile is null
// with no observation, or when its bucket is +Inf: AboveMs is then the last finite bound, in ms.
type lockTimer struct {
	Count   float64  `json:"count"`
	P50Ms   *float64 `json:"p50_ms"`
	P99Ms   *float64 `json:"p99_ms"`
	AboveMs *float64 `json:"above_ms,omitempty"`
}

// lockScrapes keeps only the first and latest successful in-window scrapes.
// A restart or counter reset makes the whole window unavailable: scrapes cannot
// recover the observations between the last scrape and the old process's exit.
// add keeps a reason already set, so a Dispatch restart the sampler saw (setRestarting,
// refreshPIDs) is not reported as the counter reset that follows it.
type lockScrapes struct {
	first, last map[string]float64
	unavailable string
}

func (l *lockScrapes) add(series map[string]float64) {
	if l.first == nil {
		l.first = series
		return
	}
	previous := l.last
	if previous == nil {
		previous = l.first
	}
	if l.unavailable == "" {
		for key, before := range previous {
			if after, ok := series[key]; !ok || after < before {
				l.unavailable = "advisory-lock counters reset or disappeared within the window; the process boundary was not scraped"
				break
			}
		}
	}
	l.last = series
}

func takeLockSeries(m map[string]float64) map[string]float64 {
	locks := map[string]float64{}
	for key, v := range m {
		if strings.HasPrefix(key, advisoryLockPrefix) {
			locks[key] = v
			delete(m, key)
		}
	}
	return locks
}

// summarizeAdvisoryLocks is each lock whose waits or holds moved between the first and the latest
// in-window scrape of l, by its row's name; nil with fewer than two such scrapes, or when no lock
// moved. A series the first scrape lacks counts from 0 (a lock first taken in the window).
func summarizeAdvisoryLocks(l lockScrapes) map[string]advisoryLockTimes {
	if l.last == nil || l.unavailable != "" {
		return nil
	}
	out := map[string]advisoryLockTimes{}
	for lock, h := range lockHistogramWindows(l.first, l.last) {
		times := advisoryLockTimes{Wait: summarizeLockTimer(h.wait), Hold: summarizeLockTimer(h.hold)}
		if within, share, ok := waitsWithinBound(h.wait); ok {
			times.WaitsAtMost50Ms, times.WaitShareAtMost50Ms = &within, &share
		}
		if times.Wait.Count > 0 || times.Hold.Count > 0 {
			out[lock] = times
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

// lockHistograms holds cumulative bucket deltas for one lock. Invalid bounds are retained for
// lockHoldReading's strict validation; the report ignores unparseable and NaN bounds.
type lockHistograms struct {
	wait, hold []histBucket

	badWaitBound, badHoldBound *string
}

// lockHistogramWindows groups the wait and hold bucket deltas by lock name. A series missing
// from first counts from zero. Both report summaries and bracket readings use these deltas.
func lockHistogramWindows(first, last map[string]float64) map[string]*lockHistograms {
	byLock := map[string]*lockHistograms{}
	for key, v := range last {
		name, labels := splitMetricKey(key)
		metric, isBucket := strings.CutSuffix(name, "_bucket")
		if !isBucket || (metric != advisoryLockWaitMetric && metric != advisoryLockHoldMetric) {
			continue
		}
		lock := labels["lock"]
		h := byLock[lock]
		if h == nil {
			h = &lockHistograms{}
			byLock[lock] = h
		}
		bound := labels["le"]
		le, err := strconv.ParseFloat(bound, 64)
		if err != nil || math.IsNaN(le) {
			if metric == advisoryLockWaitMetric {
				h.badWaitBound = &bound
			} else {
				h.badHoldBound = &bound
			}
			continue
		}
		bucket := histBucket{le: le, count: v - first[key]}
		if metric == advisoryLockWaitMetric {
			h.wait = append(h.wait, bucket)
		} else {
			h.hold = append(h.hold, bucket)
		}
	}
	return byLock
}

// waitsWithinBound is how many of a wait histogram's window, its cumulative bucket deltas sorted by
// upper bound, took at most lockWaitBound, and their share of the window: the delta of the bucket
// of that bound, and that delta over the +Inf bucket's. ok is false with no wait, or when the
// histogram holds no bucket of that bound, since no other bucket says how many waits it took.
func waitsWithinBound(buckets []histBucket) (within, share float64, ok bool) {
	bound := slices.IndexFunc(buckets, func(b histBucket) bool { return b.le == lockWaitBound })
	if bound < 0 {
		return 0, 0, false
	}
	total := buckets[len(buckets)-1]
	if !math.IsInf(total.le, 1) || total.count <= 0 {
		return 0, 0, false
	}
	within = buckets[bound].count
	return within, within / total.count, true
}

// summarizeLockTimer reads a histogram's window from its bucket deltas, +Inf among them.
func summarizeLockTimer(buckets []histBucket) lockTimer {
	sortBuckets(buckets)
	var t lockTimer
	finite := 0.0
	for _, b := range buckets {
		if math.IsInf(b.le, 1) {
			t.Count = b.count
		} else {
			finite = max(finite, b.le)
		}
	}
	pct := func(p float64) *float64 {
		le, found := histogramPctSorted(buckets, p)
		if !found {
			return nil
		}
		if math.IsInf(le, 1) {
			above := finite * 1000
			t.AboveMs = &above
			return nil
		}
		ms := le * 1000
		return &ms
	}
	t.P50Ms, t.P99Ms = pct(50), pct(99)
	return t
}

func advisoryLocksTable(md *markdown, steps []stepData) {
	md.line("\n## Advisory locks\n")
	md.line("From Dispatch's /metrics (summary.json `advisory_locks`): each advisory lock whose waits or holds moved from the first to the latest in-window scrape that worked, which the sampler keeps apart from its samples, by its registry row. A wait is the time of the lock statement; a hold runs from the grant to the end of its transaction, to the rollback of the savepoint it was taken under, to the unlock of a session lock, or to the close of its connection. ms are the upper bounds of the buckets that hold each percentile. A step whose Dispatch serves no lock timers has one empty row.\n")
	md.line("A restart or counter reset makes the window unavailable (`advisory_locks_unavailable`): the missing process boundary prevents a complete delta.\n")
	md.line("`waits ≤ 50 ms` is the share of the window's waits that took at most 50 ms: the wait histogram's 50 ms bucket over its `+Inf` bucket (`waits_at_most_50ms`, `wait_share_at_most_50ms`), in %% rounded down to two decimals, so a share short of a threshold never reads as reaching it. `-` with no wait.\n")
	columns := []string{"step", "lock", "waits", "wait ms p50 / p99", "waits ≤ 50 ms", "holds", "hold ms p50 / p99"}
	md.header(columns...)
	for _, s := range steps {
		if s.sum.AdvisoryLocksUnavailable != "" {
			md.row(s.label(), "unavailable: "+mdEscape(s.sum.AdvisoryLocksUnavailable), "-", "-", "-", "-", "-")
			continue
		}
		if len(s.sum.AdvisoryLocks) == 0 {
			md.emptyRow(s.label(), len(columns))
			continue
		}
		for _, lock := range slices.Sorted(maps.Keys(s.sum.AdvisoryLocks)) {
			l := s.sum.AdvisoryLocks[lock]
			md.row(s.label(), mdEscape(lock), num(l.Wait.Count, 0), l.Wait.percentiles(), l.waitShareCell(), num(l.Hold.Count, 0), l.Hold.percentiles())
		}
	}
}

// waitShareCell is the share of the waits that took at most lockWaitBound, in % rounded down to
// two decimals from the two counts, so that no rounding lifts a share to a threshold it misses;
// "-" with no such reading.
func (l advisoryLockTimes) waitShareCell() string {
	if l.WaitsAtMost50Ms == nil || l.Wait.Count <= 0 {
		return "-"
	}
	return num(math.Floor(*l.WaitsAtMost50Ms*10000/l.Wait.Count)/100, 2) + "%"
}

// percentiles is "p50 / p99" in ms, ">bound" for one above the last finite bound, "-" with no
// observation.
func (t lockTimer) percentiles() string {
	cell := func(v *float64) string {
		switch {
		case v != nil:
			return num(*v, 0)
		case t.AboveMs != nil:
			return ">" + num(*t.AboveMs, 0)
		default:
			return "-"
		}
	}
	if t.Count == 0 {
		return "-"
	}
	return cell(t.P50Ms) + " / " + cell(t.P99Ms)
}
