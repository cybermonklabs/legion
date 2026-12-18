package main

import (
	"fmt"
	"strings"
	"time"
)

// The load lines of a run (C3 of the load test's contracts): how old the dump under the copy was
// at the run's start, what the schedule offered at its peak and what it sent of that, the day's
// rate at the run's rate multiple, and the live sessions the run held. `loadgen judge -floors
// tenfold` holds them to the root's ten-times load; without it they are reported and not gated.
const (
	measureRunDumpAge            = "run.dump_age_hours"
	measureLoadPeakOffered       = "load.peak_offered_rps"
	measureLoadSentOverOffered   = "load.sent_over_offered"
	measureLoadDayRPS            = "load.day_rps"
	measureLoadLiveSessions      = "load.live_sessions"
	measureLoadSessionsScheduled = "load.live_sessions_over_scheduled"
	floorsTenfold                = "tenfold"
	tenfoldDumpAgeHours          = 24
	tenfoldPeakOfferedRPS        = 3340
	tenfoldSentOverOffered       = 0.95
	tenfoldDayRPS                = 1819
	tenfoldLiveSessions          = 22890
	tenfoldSessionsOverScheduled = 0.95
	unitHours                    = "h"
	unitPerSecond                = "requests/s"
	unitSessions                 = "sessions"
	floorsReportedReason         = "reported; held to its limit under loadgen judge -floors tenfold"
)

// loadFacts are what the load lines are read from: the run's start, the requests the schedule
// offered and the run sent in the measured window and its length, the kept mix's daily total and
// the run's rate multiple, and the live sessions the run held beside those its schedule named.
type loadFacts struct {
	RunStart          time.Time `json:"run_start"`
	Offered           int64     `json:"offered"`
	Sent              int64     `json:"sent"`
	WindowSeconds     float64   `json:"window_s"`
	MixDailyTotal     float64   `json:"mix_daily_total"`
	RateMultiple      float64   `json:"rate_multiple"`
	SessionsHeld      int       `json:"sessions_held"`
	SessionsScheduled int       `json:"sessions_scheduled"`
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
	age, ageReason := dumpAgeHours(in.Copy, f.RunStart)
	out = append(out, line(measureRunDumpAge, unitHours, compareAtMost, tenfoldDumpAgeHours, age, ageReason))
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
	held := float64(f.SessionsHeld)
	out = append(out, line(measureLoadLiveSessions, unitSessions, compareAtLeast, tenfoldLiveSessions, &held,
		fmt.Sprintf("the schedule named %d", f.SessionsScheduled)))
	if f.SessionsScheduled > 0 {
		share := held / float64(f.SessionsScheduled)
		out = append(out, line(measureLoadSessionsScheduled, unitRatio, compareAtLeast, tenfoldSessionsOverScheduled, &share,
			fmt.Sprintf("%d held of the %d the schedule named", f.SessionsHeld, f.SessionsScheduled)))
	} else {
		out = append(out, line(measureLoadSessionsScheduled, unitRatio, compareAtLeast, tenfoldSessionsOverScheduled, nil, "the schedule named no live session"))
	}
	return out
}

// dumpAgeHours is the run's start minus the snapshot time of the dump under the copy, in hours,
// or nil and why when copy.json names no snapshot or the run no start.
func dumpAgeHours(c *copyFacts, start time.Time) (*float64, string) {
	switch {
	case c == nil:
		return nil, "the step holds no copy.json, so the dump's snapshot time is unknown"
	case c.SnapshotTime == nil:
		return nil, "copy.json names no source snapshot time"
	case start.IsZero():
		return nil, "the run names no start"
	}
	hours := start.Sub(*c.SnapshotTime).Hours()
	return &hours, fmt.Sprintf("the %s snapshot at %s, the run's start at %s", c.SourceKind,
		c.SnapshotTime.UTC().Format(time.RFC3339), start.UTC().Format(time.RFC3339))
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
