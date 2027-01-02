package main

import (
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
)

const (
	advisoryLockWaitMetric = advisoryLockPrefix + "wait_seconds"
	advisoryLockHoldMetric = advisoryLockPrefix + "hold_seconds"
)

type advisoryLockTimes struct {
	Wait lockTimer `json:"wait"`
	Hold lockTimer `json:"hold"`
}

type lockTimer struct {
	Count   float64  `json:"count"`
	P50Ms   *float64 `json:"p50_ms"`
	P99Ms   *float64 `json:"p99_ms"`
	AboveMs *float64 `json:"above_ms,omitempty"`
}

type lockScrapes struct {
	latest, increase map[string]float64
	restarted        bool
}

func (l *lockScrapes) add(series map[string]float64) {
	restarted := l.restarted
	l.restarted = false
	if l.latest == nil && !restarted {
		l.latest, l.increase = series, map[string]float64{}
		return
	}
	if l.increase == nil {
		l.increase = map[string]float64{}
	}
	for key, before := range l.latest {
		if v, ok := series[key]; !ok || v < before {
			restarted = true
			break
		}
	}
	for key, v := range series {
		if !restarted {
			v -= l.latest[key]
		}
		l.increase[key] += v
	}
	l.latest = series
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

func summarizeAdvisoryLocks(l lockScrapes) map[string]advisoryLockTimes {
	type histograms struct{ wait, hold []histBucket }
	byLock := map[string]*histograms{}
	for key, v := range l.increase {
		name, labels := splitMetricKey(key)
		metric, isBucket := strings.CutSuffix(name, "_bucket")
		if !isBucket || (metric != advisoryLockWaitMetric && metric != advisoryLockHoldMetric) {
			continue
		}
		le, err := strconv.ParseFloat(labels["le"], 64)
		if err != nil {
			continue
		}
		lock := labels["lock"]
		h := byLock[lock]
		if h == nil {
			h = &histograms{}
			byLock[lock] = h
		}
		bucket := histBucket{le: le, count: v}
		if metric == advisoryLockWaitMetric {
			h.wait = append(h.wait, bucket)
		} else {
			h.hold = append(h.hold, bucket)
		}
	}
	out := map[string]advisoryLockTimes{}
	for lock, h := range byLock {
		times := advisoryLockTimes{Wait: summarizeLockTimer(h.wait), Hold: summarizeLockTimer(h.hold)}
		if times.Wait.Count > 0 || times.Hold.Count > 0 {
			out[lock] = times
		}
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func summarizeLockTimer(buckets []histBucket) lockTimer {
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
		le, found := histogramPct(buckets, p)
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
	md.line("From Dispatch's /metrics (summary.json `advisory_locks`): each advisory lock whose waits or holds moved over the in-window scrapes that worked, which the sampler keeps apart from its samples, by its registry row: each bucket's increase from one scrape to the next, summed, with a restarted Dispatch's histograms counted from 0. A wait runs from the take's start to its answer (its grant, a lone try's refusal or the take's failure), as the registry times it (see internal/dispatch/store/advisorystore/README.md); a hold runs from the grant to the end of its transaction, to the rollback of the savepoint it was taken under, to the unlock of a session lock, or to the close of its connection. ms are the upper bounds of the buckets that hold each percentile. A step whose Dispatch serves no lock timers has one empty row.\n")
	columns := []string{"step", "lock", "waits", "wait ms p50 / p99", "holds", "hold ms p50 / p99"}
	md.header(columns...)
	for _, s := range steps {
		if len(s.sum.AdvisoryLocks) == 0 {
			md.emptyRow(s.label(), len(columns))
			continue
		}
		for _, lock := range slices.Sorted(maps.Keys(s.sum.AdvisoryLocks)) {
			l := s.sum.AdvisoryLocks[lock]
			md.row(s.label(), mdEscape(lock), num(l.Wait.Count, 0), l.Wait.percentiles(), num(l.Hold.Count, 0), l.Hold.percentiles())
		}
	}
}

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
