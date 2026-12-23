package main

import (
	"fmt"
	"time"
)

// The deploy write family: the two routes that record a program's deployed build (deployInput),
// judged together.
var deployRoutes = []struct{ method, pattern string }{
	{"POST", "/api/v1/deploys"},
	{"POST", "/api/v2/deploys"},
}

// The deploy measures' ids and limits: the write family's p95 and p99, judged from
// deployWritesJudged writes in the window, since under it the p99 rests on one write; the copy's
// open checks over the source's, held at least to the copy's multiple; and the longest wait of one
// backend on a deploy lock, held to the write p99 with the sampler's interval added to its
// reading, judged while at most deployLockFailedShare of the sampler's reads failed, since a failed
// read can hide a wait.
const (
	measureDeployP95        = "deploy.write.p95"
	measureDeployP99        = "deploy.write.p99"
	measureDeployOpenChecks = "deploy.open_checks.ratio"
	measureDeployLockWait   = "deploy.lock_wait.max"
	deployP95Limit          = 0.5
	deployP99Limit          = 2.0
	deployWritesJudged      = 100
	deployLockWaitLimit     = 2.0
	deployLockFailedShare   = 0.05
)

func keepDeploys(labels map[string]string) bool {
	for _, r := range deployRoutes {
		if labels["method"] == r.method && labels["route"] == r.pattern {
			return true
		}
	}
	return false
}

// deployLockReading is what the run's lock sampler read over the window (summary.json's
// ungranted_locks): its samples, its failed reads, the longest wait of one backend on a deploy
// lock, and the interval it read at, by which the wait can be longer than its reading.
type deployLockReading struct {
	Samples   int     `json:"samples"`
	Errors    int     `json:"errors"`
	LongestS  float64 `json:"longest_s"`
	IntervalS float64 `json:"interval_s"`
}

// copyFacts are what the judge reads of the copy's copy.json (C2 of the load test's contracts):
// the multiple it was made at and the rule that chose it, its source's kind and snapshot time, the
// start of its build and the time it was ready, and each side's count of the open issues with a
// live production or graph result. A time or count copy.json does not hold is nil.
type copyFacts struct {
	Multiple         int        `json:"multiple"`
	MultipleRule     string     `json:"multiple_rule,omitempty"`
	SourceKind       string     `json:"source_kind,omitempty"`
	SnapshotTime     *time.Time `json:"snapshot_time,omitempty"`
	BuildStartedAt   *time.Time `json:"build_started_at,omitempty"`
	ReadyAt          *time.Time `json:"ready_at,omitempty"`
	SourceOpenChecks *int64     `json:"source_open_checks,omitempty"`
	CopyOpenChecks   *int64     `json:"copy_open_checks,omitempty"`
}

// deployMeasures are, for a run whose mix holds a deploy write, the write family's p95 and p99,
// the copy's open checks against its multiple, and the longest deploy lock wait. A run whose mix
// holds none has none of them.
func deployMeasures(in judgeInput) []measure {
	if !in.DeployMix {
		return nil
	}
	unmeasured := func(id string, limit float64, reason string) measure {
		l := limit
		return measure{ID: id, Unit: unitSeconds, Limit: &l, Comparison: compareAtMost, Gated: true, State: measureUnmeasured, Reason: reason}
	}
	var out []measure
	writes := aggregateHistogram(in.Window.Delta, httpDurationMetric, keepDeploys)
	switch {
	case in.Window.Unmeasured:
		out = append(out, unmeasured(measureDeployP95, deployP95Limit, in.Window.Reason), unmeasured(measureDeployP99, deployP99Limit, in.Window.Reason))
	case writes.Count < deployWritesJudged:
		reason := fmt.Sprintf("the run sent %d deploy writes in the window, under %d", int64(writes.Count), deployWritesJudged)
		out = append(out, unmeasured(measureDeployP95, deployP95Limit, reason), unmeasured(measureDeployP99, deployP99Limit, reason))
	default:
		out = append(out, percentileMeasure(measureDeployP95, writes, 0.95, deployP95Limit), percentileMeasure(measureDeployP99, writes, 0.99, deployP99Limit))
	}
	return append(out, openChecksMeasure(in.Copy), deployLockWaitMeasure(in.DeployLock))
}

// openChecksMeasure is the copy's open issues with a live production or graph result over the
// source's, held at least to the copy's multiple: a copy whose open checks did not grow with the
// rest of it fails, so a run at multiple 1 cannot pass as one at ten times.
func openChecksMeasure(c *copyFacts) measure {
	m := measure{ID: measureDeployOpenChecks, Unit: unitRatio, Comparison: compareAtLeast, Gated: true, State: measureUnmeasured}
	switch {
	case c == nil:
		m.Reason = "the step holds no copy.json, so the copy's open checks are unknown"
		return m
	case c.Multiple < 1:
		m.Reason = "copy.json names no multiple"
		return m
	}
	limit := float64(c.Multiple)
	m.Limit = &limit
	switch {
	case c.SourceOpenChecks == nil || c.CopyOpenChecks == nil:
		m.Reason = "copy.json's multiple_rule counts no open_checks of the source and the copy"
		return m
	case *c.SourceOpenChecks <= 0:
		m.Reason = "the source holds no open issue with a live production or graph result"
		return m
	}
	ratio := float64(*c.CopyOpenChecks) / float64(*c.SourceOpenChecks)
	m.Value = &ratio
	m.State = measurePass
	if ratio < limit {
		m.State = measureFail
	}
	m.Reason = fmt.Sprintf("the copy holds %d open checks, the source %d", *c.CopyOpenChecks, *c.SourceOpenChecks)
	return m
}

// deployLockWaitMeasure is the longest wait of one backend on a deploy lock, held to the write
// p99. The sampler reads a wait up to one interval before it ends, so the wait lies between the
// reading and the reading plus that interval: a reading over the limit fails, one whose interval
// still reaches past the limit is unmeasured, and only one whose interval stays at or under the
// limit passes. It is unmeasured too with no reading, no sample, no interval, or more than
// deployLockFailedShare of the reads failed.
func deployLockWaitMeasure(r *deployLockReading) measure {
	limit := deployLockWaitLimit
	m := measure{ID: measureDeployLockWait, Unit: unitSeconds, Limit: &limit, Comparison: compareAtMost, Gated: true, State: measureUnmeasured}
	switch {
	case r == nil:
		m.Reason = "the run holds no lock sampler's reading"
		return m
	case r.Samples == 0:
		m.Reason = fmt.Sprintf("the lock sampler read no sample (%d failed reads)", r.Errors)
		return m
	case float64(r.Errors) > deployLockFailedShare*float64(r.Samples+r.Errors):
		m.Reason = fmt.Sprintf("%d of the lock sampler's %d reads failed, above 5%%", r.Errors, r.Samples+r.Errors)
		return m
	}
	value := r.LongestS
	switch {
	case value > limit:
		m.Value, m.State = &value, measureFail
	case r.IntervalS <= 0:
		m.Reason = fmt.Sprintf("the longest wait read %g s, and the lock sampler's reading names no interval, so how much longer the wait was is not known", value)
	case value+r.IntervalS > limit:
		m.Reason = fmt.Sprintf("the longest wait read %g s, and a wait ends up to the sampler's interval of %g s after its last reading, so it may have passed %g s", value, r.IntervalS, limit)
	default:
		m.Value, m.State = &value, measurePass
		m.Reason = fmt.Sprintf("the longest wait read %g s, at most %g s with the sampler's interval of %g s", value, value+r.IntervalS, r.IntervalS)
	}
	return m
}
