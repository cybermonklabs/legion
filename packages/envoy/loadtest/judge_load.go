package main

import (
	"fmt"
	"strings"
	"time"
)

// The load lines of a run (C3 of the load test's contracts): how long after its source's snapshot
// the copy's build started and how long after the copy was ready the run started, what the
// schedule offered at its peak and what it sent of that, the day's rate at the run's rate
// multiple, and the live sessions the run held. `loadgen judge -floors tenfold` holds them to the
// root's ten-times load; without it they are reported and not gated.
const (
	measureCopySnapshotToBuild   = "copy.snapshot_to_build_hours"
	measureRunReadyToStart       = "run.ready_to_start_hours"
	measureLoadRateMultiple      = "load.rate_multiple"
	measureLoadPeakOffered       = "load.peak_offered_rps"
	measureLoadSentOverOffered   = "load.sent_over_offered"
	measureLoadDayRPS            = "load.day_rps"
	measureLoadLiveSessions      = "load.live_sessions"
	measureLoadSessionsScheduled = "load.live_sessions_over_scheduled"
	floorsTenfold                = "tenfold"
	tenfoldBoundHours            = 24
	tenfoldPeakOfferedRPS        = 3340
	tenfoldSentOverOffered       = 0.95
	tenfoldDayRPS                = 1819
	tenfoldLiveSessions          = 22890
	tenfoldSessionsOverScheduled = 0.95
	unitHours                    = "h"
	unitPerSecond                = "requests/s"
	unitSessions                 = "sessions"
	unitMultiple                 = "multiple"
	floorsReportedReason         = "reported; held to its limit under loadgen judge -floors tenfold"
)

// loadFacts are what the load lines are read from: the run's start, the requests the schedule
// offered and the run sent in the measured window and its length, the kept mix's daily total, the
// run's rate multiple and -mix-hour, R2's rate multiple of the kept mix (tenfoldRateMultipleOf) with
// the busiest hour it was read at and that hour's rate at multiple 1, and the live sessions the
// listener held at the window's end beside those the run's schedule named.
type loadFacts struct {
	RunStart            time.Time `json:"run_start"`
	Offered             int64     `json:"offered"`
	Sent                int64     `json:"sent"`
	WindowSeconds       float64   `json:"window_s"`
	MixDailyTotal       float64   `json:"mix_daily_total"`
	RateMultiple        float64   `json:"rate_multiple"`
	MixHour             string    `json:"mix_hour,omitempty"`
	TenfoldRateMultiple float64   `json:"tenfold_rate_multiple,omitempty"`
	BusiestHour         int       `json:"busiest_hour"`
	BusiestHourRPS      float64   `json:"busiest_hour_rps,omitempty"`
	// SessionsHeld is the listener's envoy_active_sessions at the window's end, the count
	// production's mix reads its live sessions from; nil where it was not read, and
	// SessionsHeldReason says why.
	SessionsHeld       *int64 `json:"sessions_held,omitempty"`
	SessionsHeldReason string `json:"sessions_held_reason,omitempty"`
	SessionsScheduled  int    `json:"sessions_scheduled"`
	// Subscribers are loadgen pr-subscribers' sessions the listener held at the window's end
	// (prSubscribersHeld), which the live-sessions lines take from SessionsHeld: the mix's sessions
	// stand for production's whole population, its subscribing sessions among them, so these are
	// sessions over it. SubscribersReason says why a run that ran them has no such count, which
	// leaves both lines unmeasured.
	Subscribers       *int64 `json:"subscribers,omitempty"`
	SubscribersReason string `json:"subscribers_reason,omitempty"`
}

// prSubscribersHeld is how many of loadgen pr-subscribers' sessions rec says the listener held at
// the window's end we: every session it registered, where it ran past we, the last registration of
// each was answered consumer delivery and the listener refused none of its heartbeats. Otherwise it
// is nil and why rec cannot say.
func prSubscribersHeld(rec prSubscribersRecord, we time.Time) (*int64, string) {
	n := len(rec.Sessions)
	switch {
	case rec.Ended == nil || rec.Delivery == nil:
		return nil, fmt.Sprintf("%s holds no end of loadgen pr-subscribers, so it says nothing of its %d sessions at the window's end", prSubscribersFile, n)
	case rec.Ended.Before(we):
		return nil, fmt.Sprintf("loadgen pr-subscribers ended at %s, before the window's end at %s (%s)", rec.Ended.UTC().Format(time.RFC3339), we.UTC().Format(time.RFC3339), prSubscribersFile)
	case rec.HeartbeatErrors > 0:
		return nil, fmt.Sprintf("the listener refused %d of loadgen pr-subscribers' heartbeats, so %s cannot say how many of its %d sessions it held at the window's end", rec.HeartbeatErrors, prSubscribersFile, n)
	case rec.Delivery.ConsumerSessions != n:
		return nil, fmt.Sprintf("%s has %d of its %d sessions on consumer delivery at their last registration, so it cannot say how many the listener held at the window's end", prSubscribersFile, rec.Delivery.ConsumerSessions, n)
	}
	return new(int64(n)), ""
}

// loadMeasures are the load lines of a run that drove a saved mix, gated under floors tenfold
// alone; a run that drove none has none.
func loadMeasures(in judgeInput) []measure {
	if in.Load == nil {
		return nil
	}
	gated := in.Floors == floorsTenfold
	line := func(id, unit string, comparison measureComparison, limit float64, value *float64, reason string) measure {
		l := limit
		m := measure{ID: id, Unit: unit, Limit: &l, Comparison: comparison, Gated: gated, State: measureUnmeasured, Value: value}
		if value != nil {
			held := *value <= limit
			if comparison == compareAtLeast {
				held = *value >= limit
			}
			m.State = measureFail
			if held {
				m.State = measurePass
			}
		}
		m.Reason = reason
		if !gated {
			m.Reason = joinReasons(reason, floorsReportedReason)
		}
		return m
	}
	f := in.Load
	var out []measure
	built, builtReason := snapshotToBuildHours(in.Copy)
	out = append(out, line(measureCopySnapshotToBuild, unitHours, compareAtMost, tenfoldBoundHours, built, builtReason))
	ready, readyReason := readyToStartHours(in.Copy, f.RunStart)
	out = append(out, line(measureRunReadyToStart, unitHours, compareAtMost, tenfoldBoundHours, ready, readyReason))
	out = append(out, rateMultipleLine(f, line))
	if f.WindowSeconds > 0 {
		peak := float64(f.Offered) / f.WindowSeconds
		out = append(out, line(measureLoadPeakOffered, unitPerSecond, compareAtLeast, tenfoldPeakOfferedRPS, &peak,
			fmt.Sprintf("%d requests offered over the %.0f s window", f.Offered, f.WindowSeconds)))
	} else {
		out = append(out, line(measureLoadPeakOffered, unitPerSecond, compareAtLeast, tenfoldPeakOfferedRPS, nil, "the run names no measured window"))
	}
	if f.Offered > 0 {
		share := float64(f.Sent) / float64(f.Offered)
		out = append(out, line(measureLoadSentOverOffered, unitRatio, compareAtLeast, tenfoldSentOverOffered, &share,
			fmt.Sprintf("%d sent of %d offered", f.Sent, f.Offered)))
	} else {
		out = append(out, line(measureLoadSentOverOffered, unitRatio, compareAtLeast, tenfoldSentOverOffered, nil, "the schedule offered no request in the window"))
	}
	if f.MixDailyTotal > 0 && f.RateMultiple > 0 {
		day := f.MixDailyTotal * f.RateMultiple / (24 * time.Hour).Seconds()
		out = append(out, line(measureLoadDayRPS, unitPerSecond, compareAtLeast, tenfoldDayRPS, &day,
			fmt.Sprintf("the kept mix's %.0f requests a day at the rate multiple %g", f.MixDailyTotal, f.RateMultiple)))
	} else {
		out = append(out, line(measureLoadDayRPS, unitPerSecond, compareAtLeast, tenfoldDayRPS, nil, "the run names no mix total or rate multiple"))
	}
	var held *float64
	var heldReason, of string
	switch {
	case f.SessionsHeld == nil:
		heldReason = joinReasons(f.SessionsHeldReason, f.SubscribersReason)
	case f.SubscribersReason != "":
		heldReason = f.SubscribersReason
	case f.Subscribers != nil:
		held = new(float64(*f.SessionsHeld - *f.Subscribers))
		of = fmt.Sprintf(" (the listener's %d live sessions at the window's end less the %d of loadgen pr-subscribers, which are no session of the mix)", *f.SessionsHeld, *f.Subscribers)
		heldReason = fmt.Sprintf("%.0f%s; the schedule named %d", *held, of, f.SessionsScheduled)
	default:
		held = new(float64(*f.SessionsHeld))
		heldReason = fmt.Sprintf("the listener's live sessions at the window's end; the schedule named %d", f.SessionsScheduled)
	}
	out = append(out, line(measureLoadLiveSessions, unitSessions, compareAtLeast, tenfoldLiveSessions, held, heldReason))
	switch {
	case f.SessionsScheduled <= 0:
		out = append(out, line(measureLoadSessionsScheduled, unitRatio, compareAtLeast, tenfoldSessionsOverScheduled, nil, "the schedule named no live session"))
	case held == nil:
		out = append(out, line(measureLoadSessionsScheduled, unitRatio, compareAtLeast, tenfoldSessionsOverScheduled, nil, heldReason))
	default:
		share := *held / float64(f.SessionsScheduled)
		out = append(out, line(measureLoadSessionsScheduled, unitRatio, compareAtLeast, tenfoldSessionsOverScheduled, &share,
			fmt.Sprintf("%.0f held%s of the %d the schedule named", *held, of, f.SessionsScheduled)))
	}
	return out
}

// rateMultipleLine is load.rate_multiple: the run's rate multiple held at least to R2's of the kept
// mix, which its record states, or unmeasured where the record states none.
func rateMultipleLine(f *loadFacts, line func(id, unit string, comparison measureComparison, limit float64, value *float64, reason string) measure) measure {
	if f.TenfoldRateMultiple <= 0 {
		return line(measureLoadRateMultiple, unitMultiple, compareAtLeast, 0, nil, "the run's record states no rate multiple of the kept mix")
	}
	return line(measureLoadRateMultiple, unitMultiple, compareAtLeast, f.TenfoldRateMultiple, new(f.RateMultiple),
		fmt.Sprintf("R2's rate multiple of the kept mix: its busiest hour of the lines the replay offers, %02d:00Z, offers %.1f requests a second at multiple 1, and %d over that, rounded up to one decimal, is %g",
			f.BusiestHour, f.BusiestHourRPS, tenfoldPeakOfferedRPS, f.TenfoldRateMultiple))
}

// seedHoldsNoDump is why neither bound is measured on a copy of a seed: the bounds keep a copy of
// production's data fresh, and a seed's data is made, not copied, so a seed's run cannot earn them.
const seedHoldsNoDump = "the copy is of a seed, which holds no dump of production, so the copy's freshness bounds do not apply"

// snapshotToBuildHours is the start of the copy's build minus its source's snapshot time, in
// hours, or nil and why when the source is a seed or copy.json lacks either time.
func snapshotToBuildHours(c *copyFacts) (*float64, string) {
	switch {
	case c == nil:
		return nil, "the step holds no copy.json, so the source's snapshot and the copy's build start are unknown"
	case c.SourceKind == copySourceSeed:
		return nil, seedHoldsNoDump
	case c.SnapshotTime == nil:
		return nil, "copy.json names no source snapshot time"
	case c.BuildStartedAt == nil:
		return nil, "copy.json names no start of the copy's build"
	}
	hours := c.BuildStartedAt.Sub(*c.SnapshotTime).Hours()
	return &hours, fmt.Sprintf("the %s snapshot at %s, the copy's build started at %s", c.SourceKind,
		c.SnapshotTime.UTC().Format(time.RFC3339), c.BuildStartedAt.UTC().Format(time.RFC3339))
}

// readyToStartHours is the run's start, when its replay began to send load, minus the time its
// copy was ready, in hours, or nil and why when the source is a seed, copy.json names no ready
// time or the run no start.
func readyToStartHours(c *copyFacts, start time.Time) (*float64, string) {
	switch {
	case c == nil:
		return nil, "the step holds no copy.json, so the time the copy was ready is unknown"
	case c.SourceKind == copySourceSeed:
		return nil, seedHoldsNoDump
	case c.ReadyAt == nil:
		return nil, "copy.json names no time the copy was ready"
	case start.IsZero():
		return nil, "the run names no start"
	}
	hours := start.Sub(*c.ReadyAt).Hours()
	return &hours, fmt.Sprintf("the copy ready at %s, the run's start at %s", c.ReadyAt.UTC().Format(time.RFC3339), start.UTC().Format(time.RFC3339))
}

// joinReasons is the reasons that are not empty, in order, joined by "; ".
func joinReasons(reasons ...string) string {
	out := ""
	for _, r := range reasons {
		switch {
		case r == "":
		case out == "":
			out = r
		default:
			out += "; " + r
		}
	}
	return out
}

// The route the root's response-time requirement judges only with its family: its p95, p99 and
// largest answer are reported on lines of their own that judge nothing.
const (
	artifactsRouteMethod  = "GET"
	artifactsRoutePattern = "/api/v1/projects/{key}/artifacts"
	artifactsReason       = "judged only with its family; reported here and not gated"
)

func isArtifactsRoute(method, pattern string) bool {
	return method == artifactsRouteMethod && pattern == artifactsRoutePattern
}

// artifactsRouteMeasures are the artifacts listing's p95 and p99 over the window and the largest
// answer the copy's request lines gave it, each ungated; none for a run that served it nothing.
func artifactsRouteMeasures(in judgeInput) []measure {
	if in.Window.Unmeasured {
		return nil
	}
	h := aggregateHistogram(in.Window.Delta, httpDurationMetric, keepRoute(artifactsRouteMethod, artifactsRoutePattern))
	if h.Count <= 0 && in.ArtifactsLargestBytes == nil {
		return nil
	}
	base := fmt.Sprintf("route.%s %s", artifactsRouteMethod, artifactsRoutePattern)
	var out []measure
	for _, p := range []struct {
		stat     string
		quantile float64
	}{{"p95", 0.95}, {"p99", 0.99}} {
		if v, ok := h.interpolatedPercentile(p.quantile); ok {
			m := diagnostic(base+"."+p.stat, v, unitSeconds)
			m.ValueKind, m.Reason = valueInterpolated, artifactsReason
			out = append(out, m)
		}
	}
	if in.ArtifactsLargestBytes != nil {
		m := diagnostic(base+".largest_answer_bytes", float64(*in.ArtifactsLargestBytes), "bytes")
		m.Reason = artifactsReason
		out = append(out, m)
	}
	return out
}

// cpuJudgesPod and cpuJudgesCloudSQL say what each source's CPU lines judge.
const (
	cpuJudgesPod = "The CPU lines judge Dispatch on a database of its own at production's tier: the case of the root's " +
		"database requirement where the instance's other databases are moved to an instance of their own. The database is " +
		"a Postgres pod with the CPU and memory of production's Cloud SQL tier; it has no Cloud SQL storage layer and none " +
		"of Cloud SQL's agents."
	cpuJudgesCloudSQL = "The CPU lines judge the Cloud SQL instance the run named, from Cloud Monitoring."
)

// reportCPUOf is the report's account of the CPU lines' source, nil when no CPU file was read.
func reportCPUOf(cpu *cloudsqlCPUFile, file string) *reportCPU {
	if cpu == nil {
		return nil
	}
	r := &reportCPU{Source: cpu.Source, File: file, Instance: cpu.Instance, Metric: cpu.Metric, Judges: cpuJudgesCloudSQL}
	if cpu.Source == podCPUSource {
		r.Judges = cpuJudgesPod
	}
	return r
}

// renderCPUMarkdown appends the section that says where the database's CPU lines came from and
// what they judge; nothing for a report with no CPU file.
func renderCPUMarkdown(b *strings.Builder, c *reportCPU) {
	if c == nil {
		return
	}
	fmt.Fprintf(b, "\n## Database CPU\n\nThe CPU lines (%s, %s) read %s: source %s, %s, %s.\n\n%s\n",
		measureDBCPUP95, measureDBCPUMax, c.File, c.Source, c.Instance, c.Metric, c.Judges)
}

// renderArtifactsMarkdown appends the one line of the artifacts listing's p95, p99 and largest
// answer, which judges nothing; nothing for a report without them.
func renderArtifactsMarkdown(b *strings.Builder, measures []measure) {
	base := fmt.Sprintf("route.%s %s.", artifactsRouteMethod, artifactsRoutePattern)
	var parts []string
	for _, m := range measures {
		stat, ok := strings.CutPrefix(m.ID, base)
		if !ok || m.Gated || m.Value == nil || (stat != "p95" && stat != "p99" && stat != "largest_answer_bytes") {
			continue
		}
		parts = append(parts, fmt.Sprintf("%s %g %s", strings.ReplaceAll(stat, "_", " "), *m.Value, m.Unit))
	}
	if len(parts) == 0 {
		return
	}
	fmt.Fprintf(b, "\n%s %s, judged only with its family: %s.\n", artifactsRouteMethod, artifactsRoutePattern, strings.Join(parts, ", "))
}
