package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"

	"golang.org/x/oauth2"
)

// loadgen judge reads, from judge-input.json, a run's series from each Dispatch process (the four
// load-test series, the live hub's two and the GitHub call counter, metrics.go's sampler), the
// database's CPU (the pod's db-cpu.json, podcpu.go, else cloudsql-cpu.json, cloudsqlcpu.go), its
// statements and lock waits (pgstats.go), the run's record and each part's file, and writes the
// report of named measures (K5, report.go): per family and kind and per route of more than 1,000
// requests a day its p95, p99 and 5xx share, the global 5xx share, live delivery on each path the
// server times, the results family, the GitHub budgets, the deploy write, the live hub, the load
// lines, the database's CPU, the pod restarts, Part D's effects and Part E's probe lines, and the
// ungated diagnostics beside them; with -named-changes, each route and family line of a named
// change the run's Dispatch build lacks says so (judge_changes.go). It exits 0 when every gated
// measure passes, 1 naming each that fails, 2 naming each that is unmeasured and none fails
// (reportExit), 3 for an input it could not read or write and 4 for a flag it refused
// (judgeStatus).

// httpDurationMetric, poolAcquireMetric and liveDeliveryMetric are the three histograms the judge
// reads, liveDeliveryBeforeStartMetric the count of live deliveries timed from their event's
// created_at, and oldestUnsentMetric the gauge; the server's own names (internal/dispatch).
const (
	httpDurationMetric            = accesslog.RequestDurationMetric
	poolAcquireMetric             = store.PoolAcquireMetric
	liveDeliveryMetric            = events.LiveDeliveryMetric
	liveDeliveryBeforeStartMetric = events.LiveDeliveryBeforeStartMetric
)

// routeDailyJudged is the requests a day of the named day, as the run's plan sends the route after
// its changes, above which (strictly) a route gets its own measure.
const routeDailyJudged = 1000

// errorShareLimitFamily and errorShareLimitGlobal are the 5xx-share limits: one family at most 1
// in 1,000, every family together at most 1 in 2,000.
const (
	errorShareLimitFamily = 1.0 / 1000
	errorShareLimitGlobal = 1.0 / 2000
)

// liveDeliveryLimit is the p99 limit of a live delivery, socket or bus: at most 1 s.
const liveDeliveryLimit = 1.0

// cpuP95Limit and cpuMaxLimit are the clone's CPU limits: the p95 of its 1-minute means at most
// 65%, the highest minute at most 85%.
const (
	cpuP95Limit = 0.65
	cpuMaxLimit = 0.85
)

// cpuMinuteCompleteness is the share of a window's minutes the CPU file must hold for the CPU to
// be judged; a window with fewer is unmeasured.
const cpuMinuteCompleteness = 0.90

// judgeInput is what the judge decides a run's measures from: the window's summed series, the
// (family, kind) the mix drove and the routes of more than 1,000 a day it judges alone, the
// entries the replay sent short of their offer, the database's CPU over the window, the pod
// restarts, Part E's probe lines and the lines of each part the run ran whose file the step lacks;
// and, for the ungated diagnostics R3 asks for beside the gated verdicts, the window's top
// statements, the maximum outbox oldest-unsent gauge, the lock waits, Cloud SQL's disk operations,
// the replay's per-entry offered/sent/answered/dropped counts, and the exact p95 of the copy's
// request lines per family.
type judgeInput struct {
	Window     windowSeries
	Families   []routeClass
	RouteDaily map[string]int64
	// ShortEntries are the planned entries the replay sent under mixUnmeasuredBelow of their
	// offer: every measure over their route's series is unmeasured.
	ShortEntries []shortEntry
	// CPU is the database's CPU over the window and CPUFile the step file it came from: the
	// Postgres pod's (db-cpu.json) where the step holds it, else Cloud SQL's (cloudsql-cpu.json).
	CPU                *cloudsqlCPUFile
	CPUFile            string
	CPUMinutesExpected int
	// Restarts are the restarts of the run's containers in the window (podRestartsOf), nil for a
	// run that did not read its pods at the window's start and end.
	Restarts *podRestarts
	Probe    []measure
	// Unwritten are the lines of each part the run ran whose file the step lacks
	// (unwrittenPartLines), each unmeasured, naming the file.
	Unwritten []measure
	// Effects are Part D's six effects measures (effects.lost, effects.doubled,
	// effects.number_gaps, effects.cross_project_cycles, effects.out_of_order,
	// effects.missed_frames), from the step's effects.json; empty for a run that drove no mix.
	Effects []measure
	// Diagnostics (ungated). LockWaits is nil for a step that holds no pg-statements.json.
	// OutboxOldestUnsentMax is the greatest oldest-unsent reading of an event committed in the
	// window; OutboxBeforeWindow and OutboxBeforeWindowMax count and bound those of an event
	// committed before it (outboxOldestUnsentOf).
	Statements            []rankedStatement
	StatementsPartial     bool
	OutboxOldestUnsentMax *float64
	OutboxBeforeWindow    int
	OutboxBeforeWindowMax *float64
	LockWaits             *int
	DiskReadOps           *float64
	DiskWriteOps          *float64
	Entries               []replayEntryCounts
	RequestLineP95        map[routeFamily]float64
	// IO, HotSet and MeaningGraphs are pg-statements.json's pg_stat_io window, hot set and meaning
	// graphs' readings at the window's edges, and CloudSQLIO the instance's reads, memory and data
	// cache (cloudsql-io.json); each nil where the step holds none.
	IO            *pgIOWindow
	HotSet        *pgHotSet
	MeaningGraphs *judgeMeaningGraphs
	CloudSQLIO    *cloudsqlIOFile
	// Void is judge-input's void block, nil for a judge input written without one.
	Void *voidReadings
	// BaseBuild is judge-input -base-build's: the run's build is the base's, which has none of what
	// the search's void lines and degraded shares read (searchVoidMeasures).
	BaseBuild bool
	// Fleet is the run's fleet.peers (reportFleet), carried into the report ungated; not a measure.
	Fleet *reportFleet
	// GitHubFake is the GitHub fake's counts at the window's start and end, nil for a run that
	// named no fake, whose server has no GitHub App: such a run has no per-read or budget measure.
	GitHubFake *githubFakeWindow
	// Measured is the measured window, [From, To), that the budgets scale to an hour.
	Measured reportWindow
	// ResultsMix is whether the mix the run replayed holds a results route, which decides whether
	// the results family is judged: a run that meant to drive it and served none is unmeasured.
	ResultsMix bool
	// DeployMix is whether the mix the run replayed holds a deploy write, which decides whether
	// the deploy measures are judged; DeployLock is the lock sampler's reading of the window.
	DeployMix  bool
	DeployLock *deployLockReading
	// Copy is what copy.json says of the copy's multiple, its source and its open checks; nil for
	// a step that holds no copy.json.
	Copy *copyFacts
	// Merges is the merges driver's record (merges.json), nil for a run that published no merge,
	// which has no hub measure.
	Merges *mergesRecord
	// Load is what the load lines are read from, nil for a run that drove no saved mix; Floors is
	// loadgen judge's -floors, floorsTenfold to gate them.
	Load   *loadFacts
	Floors string
	// ArtifactsLargestBytes is the largest answer of GET /api/v1/projects/{key}/artifacts in the
	// copy's request lines, nil where they hold none.
	ArtifactsLargestBytes *int64
	// Layout, Background, Rollout, Minutes and StandIns are the report's sections of a run on the
	// cluster copy (report_sections.go), and Sizing the readings the sizing applies its rule to
	// (sizing.go); each nil or empty where the run wrote none.
	Layout     *stepLayout
	Background reportBackground
	Rollout    *stepRollout
	Minutes    []minuteFailures
	StandIns   *stepStandIns
	Sizing     *sizingReadings
	// HubStore is the hub_store part's file, each hub pod's claim and peak use, nil where the step
	// holds none: its lines are then Unwritten's, for a run that ran the part.
	HubStore *hubStoreRecord
	// NamedChanges are the -named-changes the run is judged against, each with whether its
	// Dispatch build holds it (namedChangesHeld); nil for a judge given none.
	NamedChanges []heldChange
}

// replayEntryCounts is one mix entry's offered, sent, answered and dropped request counts, as the
// run's report gave them (run.go's in-flight bound).
type replayEntryCounts struct {
	Entry    string `json:"entry"`
	Offered  int64  `json:"offered"`
	Sent     int64  `json:"sent"`
	Answered int64  `json:"answered"`
	Dropped  int64  `json:"dropped"`
}

// percentileLimitsFor are the p95 and p99 limits of a request of family and kind: search has its
// own (1 and 2.5 s), a read 0.3 and 1 s, a write 0.5 and 2 s.
func percentileLimitsFor(family routeFamily, kind routeKind) (p95, p99 float64) {
	switch {
	case family == familySearch:
		return 1, 2.5
	case kind == kindRead:
		return 0.3, 1
	default:
		return 0.5, 2
	}
}

// runJudgeMeasures is every measure of input, gated and diagnostic, in the report's order.
func runJudgeMeasures(in judgeInput) []measure {
	var measures []measure
	unmeasured := func(id, unit string, limit float64, reason string) measure {
		l := limit
		return measure{ID: id, Unit: unit, Limit: &l, Comparison: compareAtMost, Gated: true, State: measureUnmeasured, Reason: reason}
	}
	// requestMeasures are the p95, p99 and 5xx share of the requests keep accepts, each id made by
	// idOf from its statistic: unmeasured in an unmeasured window, and where the replay sent an
	// entry keep accepts short of its offer.
	requestMeasures := func(idOf func(stat string) string, keep func(map[string]string) bool, p95Limit, p99Limit float64) []measure {
		reason := in.Window.Reason
		if !in.Window.Unmeasured {
			reason = in.shortOf(keep)
		}
		if reason != "" {
			return []measure{unmeasured(idOf("p95"), unitSeconds, p95Limit, reason), unmeasured(idOf("p99"), unitSeconds, p99Limit, reason),
				unmeasured(idOf("5xx_rate"), unitRatio, errorShareLimitFamily, reason)}
		}
		h := aggregateHistogram(in.Window.Delta, httpDurationMetric, keep)
		return []measure{percentileMeasure(idOf("p95"), h, 0.95, p95Limit), percentileMeasure(idOf("p99"), h, 0.99, p99Limit),
			errorShareMeasure(idOf("5xx_rate"), in.Window.Delta, keep, errorShareLimitFamily)}
	}

	// Per family and kind (its reads, or its writes): p95, p99 and the 5xx share.
	for _, class := range in.Families {
		p95Limit, p99Limit := percentileLimitsFor(class.Family, class.Kind)
		idOf := func(stat string) string { return fmt.Sprintf(measureFamilyIDFormat, class.Family, class.Kind, stat) }
		measures = append(measures, requestMeasures(idOf, keepClass(class), p95Limit, p99Limit)...)
	}

	// Per route the run sends at more than 1,000 a day of the named day, alone against the limits
	// of its kind, but the artifacts listing, which is judged only with its family.
	for _, route := range sortedKeys(in.RouteDaily) {
		if in.RouteDaily[route] <= routeDailyJudged {
			continue
		}
		method, pattern, _ := strings.Cut(route, " ")
		if isArtifactsRoute(method, pattern) {
			continue
		}
		class := classifyRoute(method, pattern)
		p95Limit, p99Limit := percentileLimitsFor(class.Family, class.Kind)
		idOf := func(stat string) string { return fmt.Sprintf(measureRouteIDFormat, method, pattern, stat) }
		measures = append(measures, requestMeasures(idOf, keepRoute(method, pattern), p95Limit, p99Limit)...)
	}

	// The results family, and with the GitHub fake the requests of each read and the budgets.
	measures = append(measures, unmeasuredWhere(resultsMeasures(in), in.shortOf(keepResults))...)
	if in.GitHubFake != nil {
		measures = append(measures, githubBudgetMeasures(in.GitHubFake, in.Measured)...)
	}
	// The deploy write and its lock wait, the live hub, and the load lines.
	measures = append(measures, unmeasuredWhere(deployMeasures(in), in.shortOf(keepDeploys))...)
	measures = append(measures, hubMeasures(in)...)
	measures = append(measures, loadMeasures(in)...)
	measures = append(measures, artifactsRouteMeasures(in)...)

	// The global 5xx rate.
	all := func(map[string]string) bool { return true }
	switch {
	case in.Window.Unmeasured:
		measures = append(measures, unmeasured(measureErrorsAll5xx, unitRatio, errorShareLimitGlobal, in.Window.Reason))
	case in.shortOf(all) != "":
		measures = append(measures, unmeasured(measureErrorsAll5xx, unitRatio, errorShareLimitGlobal, in.shortOf(all)))
	default:
		measures = append(measures, errorShareMeasure(measureErrorsAll5xx, in.Window.Delta, all, errorShareLimitGlobal))
	}

	// Live delivery, on each path the server times.
	for _, path := range events.DeliveryPaths {
		id := fmt.Sprintf(measureLiveP99Format, path)
		if in.Window.Unmeasured {
			measures = append(measures, unmeasured(id, unitSeconds, liveDeliveryLimit, in.Window.Reason))
			continue
		}
		h := aggregateHistogram(in.Window.Delta, liveDeliveryMetric, keepDeliveryPath(path))
		measures = append(measures, percentileMeasure(id, h, 0.99, liveDeliveryLimit))
	}
	// The unstamped total, a diagnostic.
	unstamped := float64(in.Window.Unstamped)
	measures = append(measures, measure{ID: measureLiveUnstamped, Value: &unstamped, Unit: unitCount, State: measurePass})

	// The database's CPU.
	measures = append(measures, cpuMeasures(in.CPU, in.CPUFile, in.CPUMinutesExpected)...)

	// Pod restarts, for a run that read its pods at the window's start and end.
	if in.Restarts != nil {
		measures = append(measures, in.Restarts.measure())
	}
	// Each hub pod's peak use of its claim, reported.
	if in.HubStore != nil {
		measures = append(measures, hubStoreMeasures(*in.HubStore)...)
	}

	// Part D's six effects measures (effects.json, via judge-input); a run that drove no mix
	// carries none.
	measures = append(measures, in.Effects...)

	// The ungated diagnostics R3 asks for beside the gated verdicts.
	measures = append(measures, judgeDiagnostics(in)...)
	// The lines a run void for counts for nothing on, ungated (shapes-report reads them).
	measures = append(measures, voidMeasures(in.Void)...)
	measures = append(measures, searchVoidMeasures(in)...)

	// Part E's probe lines, and the lines of each part the run ran whose file the step lacks.
	measures = append(measures, in.Probe...)
	measures = append(measures, in.Unwritten...)
	return withLackedChanges(measures, in.NamedChanges)
}

// keepDeliveryPath accepts the live delivery histogram's series of path.
func keepDeliveryPath(path events.DeliveryPath) func(map[string]string) bool {
	return func(labels map[string]string) bool { return labels["path"] == string(path) }
}

// shortEntry is a planned entry the replay sent under mixUnmeasuredBelow of its offer
// (mixRecord.UnmeasuredEntries): the generator, not the server, held its load back, so no measure
// over its route's series measured the load the run planned.
type shortEntry struct {
	Entry   string `json:"entry"`
	Method  string `json:"method"`
	Route   string `json:"route"`
	Offered int64  `json:"offered"`
	Sent    int64  `json:"sent"`
}

// shortOf is why a measure over the series keep accepts is unmeasured: the entries of its routes
// the replay sent short of their offer; "" when keep accepts none of them.
func (in judgeInput) shortOf(keep func(map[string]string) bool) string {
	var named []string
	for _, e := range in.ShortEntries {
		if keep(map[string]string{"method": e.Method, "route": e.Route}) {
			named = append(named, fmt.Sprintf("%s sent %d of %d offered", e.Entry, e.Sent, e.Offered))
		}
	}
	if len(named) == 0 {
		return ""
	}
	return fmt.Sprintf("the replay sent under %.0f%% of an entry's offer: %s", mixUnmeasuredBelow*100, strings.Join(named, "; "))
}

// unmeasuredWhere is measures with each gated one unmeasured for reason, and as they are where
// reason is "".
func unmeasuredWhere(measures []measure, reason string) []measure {
	if reason == "" {
		return measures
	}
	for i := range measures {
		if measures[i].Gated {
			measures[i].State, measures[i].Reason, measures[i].Value, measures[i].Basis = measureUnmeasured, reason, nil, nil
		}
	}
	return measures
}

// diagnostic is one ungated measure: a value with no limit, so it decides no verdict.
func diagnostic(id string, value float64, unit string) measure {
	v := value
	return measure{ID: id, Value: &v, Unit: unit, State: measurePass}
}

// judgeDiagnostics are the ungated measures R3 asks for beside the gated verdicts: the count and
// p50 and 5xx count of each family/kind and qualifying route, the pool-acquire p99 by pool, the
// outbox's oldest-unsent maximum, the top statements of the window, the lock waits, Cloud SQL's
// disk operations, the replay's offered/sent/answered/dropped per entry, series.agreement, the
// series' p95 beside the copy's own request lines' p95 for each family, and, but for a base build,
// the share of the window's search answers marked degraded, by reason (searchDegradedMeasures).
func judgeDiagnostics(in judgeInput) []measure {
	var out []measure
	if !in.Window.Unmeasured {
		for _, class := range in.Families {
			h := aggregateHistogram(in.Window.Delta, httpDurationMetric, keepClass(class))
			if h.Count <= 0 {
				continue
			}
			base := fmt.Sprintf("family.%s.%s", class.Family, class.Kind)
			out = append(out, countP50Fives(base, in.Window.Delta, h, keepClass(class))...)
		}
		for _, route := range sortedKeys(in.RouteDaily) {
			if in.RouteDaily[route] <= routeDailyJudged {
				continue
			}
			method, pattern, _ := strings.Cut(route, " ")
			h := aggregateHistogram(in.Window.Delta, httpDurationMetric, keepRoute(method, pattern))
			if h.Count <= 0 {
				continue
			}
			out = append(out, countP50Fives(fmt.Sprintf("route.%s %s", method, pattern), in.Window.Delta, h, keepRoute(method, pattern))...)
		}
		// Pool acquire p99 by pool.
		for _, pool := range distinctLabel(in.Window.Delta, poolAcquireMetric+"_count", "pool") {
			h := aggregateHistogram(in.Window.Delta, poolAcquireMetric, func(labels map[string]string) bool { return labels["pool"] == pool })
			if p99, ok := h.interpolatedPercentile(0.99); ok {
				out = append(out, diagnostic(fmt.Sprintf("db.pool.%s.acquire_p99", pool), p99, unitSeconds))
			}
		}
		// The p50 of each live delivery path, and how many of its deliveries the server timed from
		// their event's created_at, its stamp having been sent before the process listened: each
		// is in the path's lines all the same.
		for _, path := range events.DeliveryPaths {
			h := aggregateHistogram(in.Window.Delta, liveDeliveryMetric, keepDeliveryPath(path))
			if p50, ok := h.interpolatedPercentile(0.5); ok {
				out = append(out, diagnostic(fmt.Sprintf("live.%s.p50", path), p50, unitSeconds))
			}
			if n, ok := in.Window.Delta[metricKey(liveDeliveryBeforeStartMetric, map[string]string{"path": string(path)})]; ok {
				out = append(out, diagnostic(fmt.Sprintf(measureLiveBeforeStartFormat, path), n, unitCount))
			}
		}
	}
	if in.OutboxOldestUnsentMax != nil {
		out = append(out, diagnostic("outbox.oldest_unsent.max", *in.OutboxOldestUnsentMax, unitSeconds))
	}
	if in.OutboxBeforeWindowMax != nil {
		out = append(out, diagnostic(measureOutboxBeforeWindow, float64(in.OutboxBeforeWindow), unitCount),
			diagnostic(measureOutboxBeforeWindowMax, *in.OutboxBeforeWindowMax, unitSeconds))
	}
	if in.LockWaits != nil {
		out = append(out, diagnostic(measureDBLockWaits, float64(*in.LockWaits), unitCount))
	}
	out = append(out, pgIOMeasures(in.IO)...)
	if in.DiskReadOps != nil {
		out = append(out, diagnostic("db.disk.read_ops", *in.DiskReadOps, unitCount))
	}
	if in.DiskWriteOps != nil {
		out = append(out, diagnostic("db.disk.write_ops", *in.DiskWriteOps, unitCount))
	}
	out = append(out, readingsMeasures(in.CloudSQLIO, in.HotSet)...)
	// The window's top statements by their increase, each with its time a block read.
	for _, s := range in.Statements {
		m := diagnostic(fmt.Sprintf("db.statement.%d.total_exec_time_increase", s.QueryID), s.TotalExecTimeIncrease, "ms")
		if in.StatementsPartial {
			m.Reason = "partial: pg_stat_statements evicted a statement in the window (dealloc rose)"
		}
		out = append(out, m, statementReadMeasure(s, in.IO))
	}
	// The replay's offered, sent, answered and dropped per mix entry.
	for _, e := range in.Entries {
		for _, c := range []struct {
			suffix string
			value  int64
		}{{"offered", e.Offered}, {"sent", e.Sent}, {"answered", e.Answered}, {"dropped", e.Dropped}} {
			out = append(out, diagnostic(fmt.Sprintf("replay.%s.%s", e.Entry, c.suffix), float64(c.value), unitCount))
		}
	}
	// series.agreement: the series' p95 beside the copy's request lines' p95, per family.
	for _, family := range slices.Sorted(maps.Keys(in.RequestLineP95)) {
		if in.Window.Unmeasured {
			continue
		}
		h := aggregateHistogram(in.Window.Delta, httpDurationMetric, keepFamily(family))
		seriesP95, ok := h.interpolatedPercentile(0.95)
		if !ok {
			continue
		}
		m := diagnostic(fmt.Sprintf(measureAgreementFormat, family), seriesP95, unitSeconds)
		m.ValueKind = valueInterpolated
		m.Reason = fmt.Sprintf("request-line p95 %.3f s, agreement %.1f%%", in.RequestLineP95[family], 100*agreement(seriesP95, in.RequestLineP95[family]))
		out = append(out, m)
	}
	if in.BaseBuild {
		return out
	}
	return append(out, searchDegradedMeasures(in.Void)...)
}

// The ids and units of the database's reads, all diagnostics.
const (
	measureDBIOReads           = "db.io.reads"
	measureDBIOReadTime        = "db.io.read_time_ms"
	measureDBIOReadMean        = "db.io.read_ms_mean"
	measureStatementReadFormat = "db.statement.%d.read_ms_per_block"
	measureDiskReadIOPSMean    = "db.disk.read_iops.mean"
	measureDiskReadIOPSMax     = "db.disk.read_iops.max_1m"
	measureDiskReadBytesPerS   = "db.disk.read_bytes_per_s.mean"
	measureMemoryTotalUsageMax = "db.memory.total_usage_max"
	measureMemoryQuota         = "db.memory.quota"
	measureHotSetBytes         = "db.hot_set.bytes"
	measureDataCacheUsedMax    = "db.data_cache.bytes_used_max"
	measureDataCacheQuota      = "db.data_cache.quota"
	measureDataCacheHitRatio   = "db.data_cache.hit_ratio"

	unitMilliseconds   = "ms"
	unitBytes          = "bytes"
	unitReadsPerSecond = "reads/s"
	unitBytesPerSecond = "bytes/s"
)

// trackIOTimingOff is why a read time is unmeasured where track_io_timing was off.
const trackIOTimingOff = "track_io_timing was off at an edge of the window, so Postgres timed no read"

// unmeasuredDiagnostic is an ungated measure the run did not read, with why.
func unmeasuredDiagnostic(id, unit, reason string) measure {
	return measure{ID: id, Unit: unit, State: measureUnmeasured, Reason: reason}
}

// pgIOMeasures are pg_stat_io's reads over the window: every backend's reads, their time and its
// mean, each with the client backends' in its reason; the time and the mean are unmeasured with
// track_io_timing off, and the mean with no read. None for a step without the reading.
func pgIOMeasures(io *pgIOWindow) []measure {
	if io == nil {
		return nil
	}
	all, client := io.Totals, io.ClientBackend
	reads := diagnostic(measureDBIOReads, float64(all.Reads), unitCount)
	reads.Reason = fmt.Sprintf("pg_stat_io's reads over the window of every backend; client backends %d", client.Reads)
	if all.ReadBytes != nil && all.Reads > 0 {
		// Postgres 18's pg_stat_io counts one read of several adjacent blocks as one read.
		reads.Reason += fmt.Sprintf("; %d bytes, %.0f a read", *all.ReadBytes, float64(*all.ReadBytes)/float64(all.Reads))
	}
	if !io.TrackIOTiming {
		return []measure{reads, unmeasuredDiagnostic(measureDBIOReadTime, unitMilliseconds, trackIOTimingOff),
			unmeasuredDiagnostic(measureDBIOReadMean, unitMilliseconds, trackIOTimingOff)}
	}
	readTime := diagnostic(measureDBIOReadTime, all.ReadTimeMs, unitMilliseconds)
	readTime.Reason = fmt.Sprintf("client backends %.3f ms", client.ReadTimeMs)
	if all.Reads == 0 {
		return []measure{reads, readTime, unmeasuredDiagnostic(measureDBIOReadMean, unitMilliseconds, "pg_stat_io counted no read in the window")}
	}
	mean := diagnostic(measureDBIOReadMean, all.ReadTimeMs/float64(all.Reads), unitMilliseconds)
	if client.Reads > 0 {
		mean.Reason = fmt.Sprintf("client backends %.3f ms", client.ReadTimeMs/float64(client.Reads))
	}
	return []measure{reads, readTime, mean}
}

// statementReadMeasure is the milliseconds statement s waited for each block it read from outside
// shared buffers in the window.
func statementReadMeasure(s rankedStatement, io *pgIOWindow) measure {
	id := fmt.Sprintf(measureStatementReadFormat, s.QueryID)
	switch {
	case io == nil:
		return unmeasuredDiagnostic(id, unitMilliseconds, pgStatementsFileName+" holds no io, so whether track_io_timing was on is not known")
	case !io.TrackIOTiming:
		return unmeasuredDiagnostic(id, unitMilliseconds, trackIOTimingOff)
	case s.SharedBlksReadIncrease <= 0:
		return unmeasuredDiagnostic(id, unitMilliseconds, "the statement read no block from outside shared buffers in the window")
	}
	m := diagnostic(id, s.SharedBlkReadTimeIncrease/float64(s.SharedBlksReadIncrease), unitMilliseconds)
	m.Reason = fmt.Sprintf("%g ms over %d blocks read", s.SharedBlkReadTimeIncrease, s.SharedBlksReadIncrease)
	return m
}

// readingsMeasures are the instance's disk reads a second and its memory from f, the hot set's
// bytes beside its memory quota, and its data cache; each line of f only where the step holds f.
func readingsMeasures(f *cloudsqlIOFile, hot *pgHotSet) []measure {
	var out []measure
	if f != nil {
		out = append(out,
			cloudsqlMeasure(measureDiskReadIOPSMean, f.ReadOps.PerSMean, unitReadsPerSecond, f.ReadOps.Metric),
			cloudsqlMeasure(measureDiskReadIOPSMax, f.ReadOps.PerSMax1m, unitReadsPerSecond, f.ReadOps.Metric),
			cloudsqlMeasure(measureDiskReadBytesPerS, f.ReadBytes.PerSMean, unitBytesPerSecond, f.ReadBytes.Metric),
			diagnostic(measureMemoryTotalUsageMax, f.Memory.TotalUsageMaxBytes, unitBytes),
			cloudsqlMeasure(measureMemoryQuota, f.Memory.QuotaBytes, unitBytes, f.Memory.QuotaMetric))
	}
	if hot != nil {
		out = append(out, hotSetMeasure(*hot))
	}
	if f != nil {
		out = append(out, dataCacheMeasures(f.DataCache)...)
	}
	return out
}

// cloudsqlMeasure is a diagnostic of value, unmeasured where Cloud Monitoring held no point of
// metric for the window.
func cloudsqlMeasure(id string, value *float64, unit, metric string) measure {
	if value == nil {
		return unmeasuredDiagnostic(id, unit, fmt.Sprintf("Cloud Monitoring holds no point of %s for the window", metric))
	}
	return diagnostic(id, *value, unit)
}

// dataCacheMeasures are the data cache's highest use, its quota and its hit ratio, each unmeasured
// on an instance with no data cache, and the ratio where no read reached the cache.
func dataCacheMeasures(c cloudsqlDataCache) []measure {
	if c.Absent != "" {
		return []measure{unmeasuredDiagnostic(measureDataCacheUsedMax, unitBytes, c.Absent),
			unmeasuredDiagnostic(measureDataCacheQuota, unitBytes, c.Absent),
			unmeasuredDiagnostic(measureDataCacheHitRatio, unitRatio, c.Absent)}
	}
	ratio := unmeasuredDiagnostic(measureDataCacheHitRatio, unitRatio,
		fmt.Sprintf("Cloud Monitoring holds no point of %s or %s for the window", c.HitsMetric, c.MissesMetric))
	switch {
	case c.HitRatio != nil:
		ratio = diagnostic(measureDataCacheHitRatio, *c.HitRatio, unitRatio)
		ratio.Reason = fmt.Sprintf("%g hits, %g misses", derefFloat(c.Hits), derefFloat(c.Misses))
	case c.Hits != nil:
		ratio.Reason = "no read reached the data cache in the window: its hits and misses are 0"
	}
	return []measure{cloudsqlMeasure(measureDataCacheUsedMax, c.BytesUsedMax, unitBytes, c.BytesUsedMetric),
		cloudsqlMeasure(measureDataCacheQuota, c.QuotaBytes, unitBytes, c.QuotaMetric), ratio}
}

// derefFloat is *p, or 0 for nil.
func derefFloat(p *float64) float64 {
	if p == nil {
		return 0
	}
	return *p
}

// hotSetMeasure is the hot set's bytes at the window's start, naming each listed relation the
// database did not hold; unmeasured where it held none of them.
func hotSetMeasure(h pgHotSet) measure {
	missing := ""
	if len(h.Missing) > 0 {
		missing = "; not in the database: " + strings.Join(h.Missing, ", ")
	}
	if len(h.Relations) == 0 {
		return unmeasuredDiagnostic(measureHotSetBytes, unitBytes, "none of the listed relations is in the database"+missing)
	}
	m := diagnostic(measureHotSetBytes, float64(h.TotalBytes), unitBytes)
	m.Reason = fmt.Sprintf("pg_total_relation_size of the %d listed relations at the window's start%s", len(h.Relations), missing)
	return m
}

// The void lines' limits: the stub embedder's query answer times at most 10% from production's at
// each quantile, each Dispatch pod's p95 minute of CPU below 90% of its limit, no search answer
// without a warm meaning graph, and no edge of the window with a large meaning graph not walkable.
const (
	voidEmbedLimit       = 0.10
	voidPodCPU           = 0.90
	voidColdGraphAnswers = 0.0
	voidNotWalkableEdges = 0.0
)

// measureVoidPodCPUFormat is a Dispatch pod's void line; measureVoidNoPodCPU stands for every pod
// where the run names none.
const (
	measureVoidPodCPUFormat     = "void.dispatch.%s.cpu_p95"
	measureVoidNoPodCPU         = "void.dispatch.cpu_p95"
	measureVoidSearchColdGraph  = "void.search.cold_graph"
	measureVoidGraphNotWalkable = "void.search.graph_not_walkable"
)

// compareBelow holds a value under its limit, the limit itself not passing.
const compareBelow measureComparison = "<"

// voidMeasures are the lines a run void for counts for nothing on, each ungated and each pass,
// fail or unmeasured with why: void.embed.query.p50, .p95 and .p99, |drawn / production - 1| at
// most 0.10, and void.dispatch.<pod>.cpu_p95, the pod's p95 minute of CPU over its limit below
// 0.90. A run with no reading of either has its lines unmeasured, never passed. The search's void
// lines are searchVoidMeasures'.
func voidMeasures(v *voidReadings) []measure {
	unmeasured := func(id, unit string, limit float64, comparison measureComparison, reason string) measure {
		return measure{ID: id, Unit: unit, Limit: new(limit), Comparison: comparison, State: measureUnmeasured, Reason: reason}
	}
	if v == nil {
		reason := judgeInputFile + " holds no void block, so the run's stub embedder and its Dispatch pods' CPU were not read"
		return []measure{
			unmeasured("void.embed.query.p50", unitRatio, voidEmbedLimit, compareAtMost, reason),
			unmeasured("void.embed.query.p95", unitRatio, voidEmbedLimit, compareAtMost, reason),
			unmeasured("void.embed.query.p99", unitRatio, voidEmbedLimit, compareAtMost, reason),
			unmeasured(measureVoidNoPodCPU, unitRatio, voidPodCPU, compareBelow, reason),
		}
	}
	var out []measure
	e := v.EmbedQuery
	for _, q := range []struct {
		name string
		of   func(*delayQuantiles) int64
	}{
		{"p50", func(d *delayQuantiles) int64 { return d.P50Us }},
		{"p95", func(d *delayQuantiles) int64 { return d.P95Us }},
		{"p99", func(d *delayQuantiles) int64 { return d.P99Us }},
	} {
		id := "void.embed.query." + q.name
		switch {
		case e.Unmeasured != "" || e.Production == nil || e.Drawn == nil:
			out = append(out, unmeasured(id, unitRatio, voidEmbedLimit, compareAtMost, e.Unmeasured))
			continue
		case q.of(e.Production) == 0:
			out = append(out, unmeasured(id, unitRatio, voidEmbedLimit, compareAtMost, "production's "+q.name+" is 0 µs, which no share is of"))
			continue
		}
		production, drawn := q.of(e.Production), q.of(e.Drawn)
		m := atMostMeasure(id, math.Abs(float64(drawn)/float64(production)-1), voidEmbedLimit, unitRatio)
		m.Gated = false
		m.Reason = fmt.Sprintf("drawn %d µs over %d query calls, production %d µs over %d answers", drawn, e.Drawn.Count, production, e.Production.Count)
		out = append(out, m)
	}
	if len(v.DispatchCPU) == 0 {
		return append(out, unmeasured(measureVoidNoPodCPU, unitRatio, voidPodCPU, compareBelow, "the run names no Dispatch pod of the window, in cgroup.jsonl or envoy-processes.jsonl"))
	}
	for _, p := range v.DispatchCPU {
		id := fmt.Sprintf(measureVoidPodCPUFormat, p.Pod)
		if p.Unmeasured != "" || p.CoresP95 == nil || p.LimitCores == nil {
			out = append(out, unmeasured(id, unitRatio, voidPodCPU, compareBelow, p.Pod+": "+p.Unmeasured))
			continue
		}
		share := *p.CoresP95 / *p.LimitCores
		state := measurePass
		if share >= voidPodCPU {
			state = measureFail
		}
		out = append(out, measure{ID: id, Value: new(share), Unit: unitRatio, Limit: new(voidPodCPU), Comparison: compareBelow, State: state,
			Reason: fmt.Sprintf("p95 minute %.3f cores of a %.3f-core limit over %d minutes", *p.CoresP95, *p.LimitCores, p.Minutes)})
	}
	return out
}

// measureRunBaseBuild is the line of a base build's run, in place of the search's void lines and
// degraded shares, and baseBuildNote why they do not apply to it.
const (
	measureRunBaseBuild = "run.base_build"
	baseBuildNote       = "the base's build has no meaning-vector reach, prewarm or degraded mark, so the void and walkable rules of the search do not apply"
)

// searchVoidMeasures are the search's void lines, void.search.cold_graph and
// void.search.graph_not_walkable, or, for a base build, which has neither its meaning graphs' reach
// nor their marks, run.base_build in their place.
func searchVoidMeasures(in judgeInput) []measure {
	if in.BaseBuild {
		m := diagnostic(measureRunBaseBuild, 1, unitCount)
		m.Reason = baseBuildNote
		return []measure{m}
	}
	return []measure{searchColdGraphMeasure(in.Void), graphNotWalkableMeasure(in.MeaningGraphs)}
}

// searchColdGraphMeasure is void.search.cold_graph, the window's search answers marked
// meaning_partial for a missing or cold meaning graph, at most 0; unmeasured, naming why, where the
// run has no reading of its search answers.
func searchColdGraphMeasure(v *voidReadings) measure {
	s, reason := searchDegradedOf(v)
	if s == nil {
		return measure{ID: measureVoidSearchColdGraph, Unit: unitCount, Limit: new(voidColdGraphAnswers), Comparison: compareAtMost,
			State: measureUnmeasured, Reason: reason}
	}
	cold := 0
	for cause, n := range s.MeaningPartialByCause {
		if searchColdGraph(searchDegradedMeaningPartial, cause) {
			cold += n
		}
	}
	m := atMostMeasure(measureVoidSearchColdGraph, float64(cold), voidColdGraphAnswers, unitCount)
	m.Gated = false
	m.Reason = fmt.Sprintf("%d of the window's %d search answers marked %s=%s with %s %s", cold, s.Answers,
		searchDegradedField, searchDegradedMeaningPartial, searchMeaningPartialField, strings.Join(searchColdGraphCauses, " or "))
	return m
}

// searchDegradedOf is v's reading of the measured window's search answers, or nil with why the run
// has none to judge.
func searchDegradedOf(v *voidReadings) (*searchDegradedReading, string) {
	switch {
	case v == nil:
		return nil, judgeInputFile + " holds no void block, so its search answers were not read"
	case v.SearchDegraded == nil:
		return nil, judgeInputFile + "'s void block holds no reading of the search answers"
	case v.SearchDegraded.Unmeasured != "":
		return nil, v.SearchDegraded.Unmeasured
	}
	return v.SearchDegraded, ""
}

// graphNotWalkableMeasure is void.search.graph_not_walkable, the edges of the window at which
// graph-walkable read a large meaning graph not walkable, at most 0: it fails naming each such graph
// and its edge, and where no edge read one it is unmeasured, naming why, while either edge is
// missing or unmeasured.
func graphNotWalkableMeasure(g *judgeMeaningGraphs) measure {
	unmeasured := func(reason string) measure {
		return measure{ID: measureVoidGraphNotWalkable, Unit: unitCount, Limit: new(voidNotWalkableEdges), Comparison: compareAtMost,
			State: measureUnmeasured, Reason: reason}
	}
	if g == nil {
		return unmeasured(judgeInputFile + " holds no meaning_graphs: the step's " + pgStatementsFileName + " held none, as pg-statements writes without -meaning-graphs")
	}
	var notWalkable, unread []string
	for _, e := range []struct {
		name    string
		reading *judgeMeaningGraphsReading
	}{{"start", g.Start}, {"end", g.End}} {
		switch {
		case e.reading == nil:
			unread = append(unread, "meaning_graphs holds no reading at the window's "+e.name)
		case e.reading.Unmeasured != "":
			unread = append(unread, "the reading at the window's "+e.name+" is unmeasured: "+e.reading.Unmeasured)
		case !e.reading.AllLargeWalkable:
			var names []string
			for _, graph := range e.reading.Graphs {
				if graph.Large && !graph.Walkable {
					names = append(names, graph.Graph)
				}
			}
			if len(names) == 0 {
				names = []string{"none named"}
			}
			notWalkable = append(notWalkable, fmt.Sprintf("at the window's %s, %s", e.name, strings.Join(names, ", ")))
		}
	}
	if len(notWalkable) == 0 && len(unread) > 0 {
		return unmeasured(strings.Join(unread, "; "))
	}
	m := atMostMeasure(measureVoidGraphNotWalkable, float64(len(notWalkable)), voidNotWalkableEdges, unitCount)
	m.Gated = false
	m.Reason = "every meaning graph above the bound walkable at the window's start and end"
	if len(notWalkable) > 0 {
		m.Reason = "large meaning graphs not walkable " + strings.Join(append(notWalkable, unread...), "; ")
	}
	return m
}

// measureSearchDegraded is the share of the window's search answers marked degraded; each reason's
// share is its id and the reason, and each meaning_partial cause's the reason's id and the cause.
const measureSearchDegraded = "search.degraded"

// searchDegradedMeasures are search.degraded, the share of the measured window's search answers
// marked degraded, search.degraded.<reason>, each reason's share, and
// search.degraded.meaning_partial.<cause>, each named cause's share; each ungated with its count
// over the answers as its basis. With no answer in the window the share is unmeasured, never 0, and
// no reason has a line.
func searchDegradedMeasures(v *voidReadings) []measure {
	s, reason := searchDegradedOf(v)
	switch {
	case s == nil:
		return []measure{unmeasuredDiagnostic(measureSearchDegraded, unitRatio, reason)}
	case s.Answers == 0:
		return []measure{unmeasuredDiagnostic(measureSearchDegraded, unitRatio, "no search answer in the measured window")}
	}
	share := func(id string, n int) measure {
		m := diagnostic(id, float64(n)/float64(s.Answers), unitRatio)
		m.Basis = &measureBasis{AtOrBelow: int64(n), Total: int64(s.Answers)}
		return m
	}
	degraded := 0
	for _, n := range s.ByReason {
		degraded += n
	}
	all := share(measureSearchDegraded, degraded)
	all.Reason = fmt.Sprintf("%d of the window's %d search answers, every status, marked %s", degraded, s.Answers, searchDegradedField)
	out := []measure{all}
	for _, r := range sortedKeys(s.ByReason) {
		out = append(out, share(measureSearchDegraded+"."+r, s.ByReason[r]))
		if r != searchDegradedMeaningPartial {
			continue
		}
		for _, cause := range sortedKeys(s.MeaningPartialByCause) {
			m := share(measureSearchDegraded+"."+r+"."+cause, s.MeaningPartialByCause[cause])
			m.Reason = "marked " + searchMeaningPartialField + "=" + cause
			out = append(out, m)
		}
	}
	return out
}

// countP50Fives are the count, p50 and 5xx count of one family/kind or route.
func countP50Fives(base string, delta map[string]float64, h seriesHist, keep func(map[string]string) bool) []measure {
	fives := aggregateHistogram(delta, httpDurationMetric, func(labels map[string]string) bool {
		return keep(labels) && labels["code"] == "5xx"
	}).Count
	out := []measure{diagnostic(base+".count", h.Count, unitCount)}
	if p50, ok := h.interpolatedPercentile(0.5); ok {
		m := diagnostic(base+".p50", p50, unitSeconds)
		m.ValueKind = valueInterpolated
		out = append(out, m)
	}
	out = append(out, diagnostic(base+".5xx_count", fives, unitCount))
	return out
}

// distinctLabel are the distinct values of label in every series of metric in the delta, sorted.
func distinctLabel(delta map[string]float64, metric, label string) []string {
	seen := map[string]bool{}
	for key := range delta {
		name, labels := splitMetricKey(key)
		if name == metric {
			seen[labels[label]] = true
		}
	}
	return sortedKeys(seen)
}

// requestLines is what judge-input reads of the copy's request lines: each family's elapsed times
// (ms), the largest answer of the artifacts listing, which the report gives on a line of its own,
// and the search family's answers in window by their degraded marks, with searchLines the step's
// search lines at any time. The Dispatch pods' logs the run followed (final-metrics-<pod>.log) hold
// the request lines as slog text, scanned across pods.
type requestLines struct {
	byFamily         map[routeFamily][]int64
	artifactsLargest *int64
	window           reportWindow
	search           searchDegradedReading
	searchLines      int
}

// read adds each request line of r: a line that is not a request line is skipped, and one whose
// family is none counts for no family.
func (rl *requestLines) read(r io.Reader) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<16), 1<<20)
	for sc.Scan() {
		line, ok := parseRequestLine(time.Time{}, strings.TrimSpace(sc.Text()))
		if !ok {
			continue
		}
		if class := classifyRoute(line.Method, line.Route); class.Family != familyNone {
			rl.byFamily[class.Family] = append(rl.byFamily[class.Family], line.ElapsedMS)
			if class.Family == familySearch {
				rl.addSearch(line)
			}
		}
		if isArtifactsRoute(line.Method, line.Route) && (rl.artifactsLargest == nil || line.Bytes > *rl.artifactsLargest) {
			largest := line.Bytes
			rl.artifactsLargest = &largest
		}
	}
	return sc.Err()
}

// addSearch counts a search line: among the answers when it is in the window, and there under its
// degraded reason and, for meaning_partial, its cause where it names one.
func (rl *requestLines) addSearch(line requestLine) {
	rl.searchLines++
	if line.At.Before(rl.window.From) || !line.At.Before(rl.window.To) {
		return
	}
	s := &rl.search
	s.Answers++
	if line.SearchDegraded == "" {
		return
	}
	if s.ByReason == nil {
		s.ByReason = map[string]int{}
	}
	s.ByReason[line.SearchDegraded]++
	if line.SearchDegraded != searchDegradedMeaningPartial || line.SearchMeaningPartial == "" {
		return
	}
	if s.MeaningPartialByCause == nil {
		s.MeaningPartialByCause = map[string]int{}
	}
	s.MeaningPartialByCause[line.SearchMeaningPartial]++
}

// searchDegraded is the reading of the window's search answers, unmeasured where the step holds
// no search line at all: a window with none of them, of a step that holds some, answered none
// degraded.
func (rl *requestLines) searchDegraded() *searchDegradedReading {
	if rl.searchLines == 0 {
		return &searchDegradedReading{Unmeasured: "the step's Dispatch pod logs (final-metrics-<pod>.log) hold no request line of the search family"}
	}
	s := rl.search
	return &s
}

// requestLineP95OfFamilies is each family's nearest-rank p95, in seconds, over its request lines'
// elapsed times; a family with no line is dropped. series.agreement reads it beside the series' own
// p95.
func requestLineP95OfFamilies(byFamily map[routeFamily][]int64) map[routeFamily]float64 {
	out := map[routeFamily]float64{}
	for family, ms := range byFamily {
		if p95, ok := requestLineP95Seconds(ms, 0.95); ok {
			out[family] = p95
		}
	}
	return out
}

// requestLineP95ByFamily is the exact p95 of the copy's own request lines, in seconds, for each
// family, read from one reader of the Dispatch pods' request lines (slog text).
func requestLineP95ByFamily(r io.Reader) (map[routeFamily]float64, error) {
	rl := requestLines{byFamily: map[routeFamily][]int64{}}
	if err := rl.read(r); err != nil {
		return nil, err
	}
	return requestLineP95OfFamilies(rl.byFamily), nil
}

// keepClass accepts a histogram series of the class (family and kind); keepFamily any kind of the
// family; keepRoute the one route.
func keepClass(class routeClass) func(map[string]string) bool {
	return func(labels map[string]string) bool {
		return classifyRoute(labels["method"], labels["route"]) == class
	}
}

func keepFamily(family routeFamily) func(map[string]string) bool {
	return func(labels map[string]string) bool {
		return classifyRoute(labels["method"], labels["route"]).Family == family
	}
}

func keepRoute(method, pattern string) func(map[string]string) bool {
	return func(labels map[string]string) bool {
		return labels["method"] == method && labels["route"] == pattern
	}
}

// percentileMeasure is one percentile verdict: the count at or below the limit's bucket over the
// total (inclusive) decides it, and the shown value is the interpolated estimate, labelled so. A
// histogram with no observation is unmeasured.
func percentileMeasure(id string, h seriesHist, quantile, limit float64) measure {
	l := limit
	if h.Count <= 0 {
		return measure{ID: id, Unit: unitSeconds, Limit: &l, Comparison: compareAtMost, Gated: true, State: measureUnmeasured, Reason: "no request in the window"}
	}
	atOrBelow := h.atOrBelow(limit)
	state := measureFail
	if atOrBelow/h.Count >= quantile {
		state = measurePass
	}
	value, _ := h.interpolatedPercentile(quantile)
	return measure{
		ID: id, Value: &value, ValueKind: valueInterpolated, Unit: unitSeconds,
		Limit: &l, Comparison: compareAtMost, Gated: true, State: state,
		Basis: &measureBasis{AtOrBelow: int64(atOrBelow), Total: int64(h.Count)},
	}
}

// errorShareMeasure is the 5xx share of the series keep accepts over their total, held at limit.
func errorShareMeasure(id string, delta map[string]float64, keep func(map[string]string) bool, limit float64) measure {
	total := aggregateHistogram(delta, httpDurationMetric, keep).Count
	fives := aggregateHistogram(delta, httpDurationMetric, func(labels map[string]string) bool {
		return keep(labels) && labels["code"] == "5xx"
	}).Count
	l := limit
	if total <= 0 {
		return measure{ID: id, Unit: unitRatio, Limit: &l, Comparison: compareAtMost, Gated: true, State: measureUnmeasured, Reason: "no request in the window"}
	}
	share := fives / total
	state := measurePass
	if share > limit {
		state = measureFail
	}
	return measure{ID: id, Value: &share, Unit: unitRatio, Limit: &l, Comparison: compareAtMost, Gated: true, State: state,
		Basis: &measureBasis{AtOrBelow: int64(fives), Total: int64(total)}}
}

// cpuMeasures are db.cpu.p95_1m and db.cpu.max_1m: the database's CPU over the window, from file,
// each naming its source; unmeasured when no file was read, it holds no sample, or it holds fewer
// than 90% of the window's minutes.
func cpuMeasures(cpu *cloudsqlCPUFile, file string, minutesExpected int) []measure {
	p95Limit, maxLimit := cpuP95Limit, cpuMaxLimit
	unmeasured := func(reason string) []measure {
		return []measure{
			{ID: measureDBCPUP95, Unit: unitRatio, Limit: &p95Limit, Comparison: compareAtMost, Gated: true, State: measureUnmeasured, Reason: reason},
			{ID: measureDBCPUMax, Unit: unitRatio, Limit: &maxLimit, Comparison: compareAtMost, Gated: true, State: measureUnmeasured, Reason: reason},
		}
	}
	switch {
	case cpu == nil:
		return unmeasured("the step holds no database CPU (" + podCPUFileName + " or " + cloudsqlCPUFileName + ")")
	case cpu.Samples == 0:
		return unmeasured(fmt.Sprintf("%s holds no CPU sample", file))
	case minutesExpected > 0 && float64(cpu.Samples) < cpuMinuteCompleteness*float64(minutesExpected):
		return unmeasured(fmt.Sprintf("%s held %d of the window's %d minutes, below 90%%", file, cpu.Samples, minutesExpected))
	}
	source := fmt.Sprintf("source %s: %s, %s (%s)", cpu.Source, cpu.Instance, cpu.Metric, file)
	out := []measure{
		atMostMeasure(measureDBCPUP95, cpu.UtilizationP95, p95Limit, unitRatio),
		atMostMeasure(measureDBCPUMax, cpu.UtilizationMax, maxLimit, unitRatio),
	}
	for i := range out {
		out[i].Reason = source
	}
	return out
}

// atMostMeasure is a gated measure whose value passes at or below limit.
func atMostMeasure(id string, value, limit float64, unit string) measure {
	v, l := value, limit
	state := measurePass
	if value > limit {
		state = measureFail
	}
	return measure{ID: id, Value: &v, Unit: unit, Limit: &l, Comparison: compareAtMost, Gated: true, State: state}
}

// renderReportMarkdown writes REPORT.md: the run's identity, the named changes it was judged
// against, and a table of its measures, each with its state, value, limit, basis and reason.
func renderReportMarkdown(r report) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Load test report\n\nRun %s, image %s, commit %s.\n\n", r.Run.RunID, r.Run.ServerImageDigest, r.Run.ServerCommit)
	renderNamedChangesMarkdown(&b, r.Run.NamedChanges)
	fmt.Fprintln(&b, "| measure | state | value | limit | basis | reason |")
	fmt.Fprintln(&b, "| --- | --- | --- | --- | --- | --- |")
	for _, m := range r.Measures {
		value := "—"
		if m.Value != nil {
			value = fmt.Sprintf("%g %s", *m.Value, m.Unit)
			if m.ValueKind == valueInterpolated {
				value += " (interpolated)"
			}
		}
		limit := "—"
		if m.Limit != nil {
			limit = fmt.Sprintf("%s %g", m.Comparison, *m.Limit)
		}
		basis := ""
		if m.Basis != nil {
			basis = fmt.Sprintf("%d / %d", m.Basis.AtOrBelow, m.Basis.Total)
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %s |\n", m.ID, m.State, value, limit, basis, strings.ReplaceAll(m.Reason, "|", "\\|"))
	}
	renderFleetMarkdown(&b, r.Fleet)
	renderCPUMarkdown(&b, r.CPU)
	renderArtifactsMarkdown(&b, r.Measures)
	renderLayoutMarkdown(&b, r.Layout)
	renderBackgroundMarkdown(&b, r.Background)
	renderMinutesMarkdown(&b, r.Minutes)
	renderRolloutMarkdown(&b, r.Rollout)
	renderStandInsMarkdown(&b, r.StandIns)
	renderSizingMarkdown(&b, r.Sizing)
	return b.String()
}

// The judge's exit statuses beside its verdict's (exitAllPass, exitFailed, exitUnmeasured), so no
// status of a judge that judged nothing reads as a verdict: an input it could not read or write,
// and a flag it refused.
const (
	exitJudgeInputError = 3
	exitJudgeUsage      = 4
)

func runJudge(args []string) error {
	return judgeStatus(judgeCommand(context.Background(), args, googleTokenSource, loggingQuota))
}

// judgeStatus is err under the judge's exit status: its verdict's, the usage's for a flag the
// parser refused, and the input error's for any other error.
func judgeStatus(err error) error {
	var withStatus exitStatusError
	var help commandHelp
	var badFlags commandFlagError
	switch {
	case err == nil, errors.As(err, &withStatus), errors.As(err, &help):
		return err
	case errors.As(err, &badFlags):
		return exitStatusError{status: exitJudgeUsage, err: err}
	}
	return exitStatusError{status: exitJudgeInputError, err: err}
}

// judgeCommand is loadgen judge with where its Google access tokens come from and how far apart its
// Cloud Logging reads go: the command reads with googleTokenSource at loggingQuota, a test with a
// static source and no wait. Without -job it judges the step as it is (today's judge -step). With
// -job it first fetches the Job's files from the Job's log over [-from, -to) into -step (as
// job-files-fetch does); for a step whose files hold no db-cpu.json (a database outside the pod)
// it reads the Cloud SQL instance's CPU over the measured window (the window from
// judge-input.json's run) into cloudsql-cpu.json (as cloudsql-cpu does); and then judges. It ends
// with the run's verdict as an exitStatusError (1 a fail, 2 an unmeasured), nil when every gated
// measure passed, and a refused flag under exitJudgeUsage.
func judgeCommand(ctx context.Context, args []string, tokenSource func(context.Context) (oauth2.TokenSource, error), pacing loggingPacing) error {
	usage := func(err error) error { return exitStatusError{status: exitJudgeUsage, err: err} }
	fs := newCommandFlagSet("judge", "", "")
	step := fs.String("step", "", "the step directory holding the sampler's series, the CPU and the probe report (required)")
	out := fs.String("out", "", "where report.json and REPORT.md are written (default <step>)")
	floors := fs.String("floors", "", "the floors the load lines are held to: "+floorsTenfold+" holds the dump's age, the peak's offered rate, the sent share, the day's rate and the live sessions to the root's ten-times load (default: reported and not gated)")
	job := fs.String("job", "", "the Job's name; with -job, judge first fetches the step's files from the Job's log and, for a database outside the pod, reads its CPU, then judges (the run's second step)")
	namespace := fs.String("namespace", "", "the Job pod's namespace (with -job)")
	project := fs.String("project", "", "the Google project of the Job's log and the Cloud SQL instance's CPU (with -job)")
	run := fs.String("run", "", "the run id the framed lines carry (with -job)")
	instance := fs.String("instance", "", "the Cloud SQL instance whose CPU is read over the window (with -job, for a step whose files hold no "+podCPUFileName+")")
	vcpus := fs.Float64("vcpus", cloudsqlDefaultVCPUs, "the instance's vCPUs, which the utilization fraction is of (with -job)")
	fromFlag := fs.String("from", "", "the start of the Job log's time range, RFC3339 (with -job)")
	toFlag := fs.String("to", "", "the end of the Job log's time range, RFC3339 (with -job)")
	loggingAPI := fs.String("logging-api", loggingBase, "Cloud Logging's base URL, for a test server (with -job)")
	monitoringAPI := fs.String("monitoring-api", cloudsqlMonitoringBase, "Cloud Monitoring's base URL, for a test server (with -job)")
	namedChanges := fs.String("named-changes", "", "a JSON list of named changes the run's Dispatch build may lack, each "+
		`{"name": "cybermonklabs/legion#7011", "link": "<its pull request>", "commit": "<its merge commit, or its branch head before it merges>", `+
		`"summary": "<what it changes, one sentence>", "routes": ["POST /api/v1/issues", "<method and pattern, as the report names a route>"]}: `+
		"git merge-base --is-ancestor <commit> <judge-input.json's run.server_commit>, run in -repo, decides whether the build holds each; "+
		"the report's header and its sizing name each change, both commits and that answer, and each line of a lacked change's routes and of "+
		"their families says in its reason: the build's commit lacks <name> (<link>): <summary>. Any other answer of git, or a run with no "+
		"server commit, refuses the run, naming the change and git's words (default: none)")
	repo := fs.String("repo", "", "the git repository holding the -named-changes commits and the run's Dispatch commit (with -named-changes; default: the one the current directory is in)")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen judge -step <step dir> [-out <dir>] [-floors tenfold] [-named-changes <file> [-repo <dir>]]")
		_, _ = fmt.Fprintln(fs.Output(), "       loadgen judge -step <dir> -job <name> -namespace <ns> -project <p> -run <id> [-instance <name>] -from <t> -to <t> [-floors tenfold] [-named-changes <file> [-repo <dir>]]")
		_, _ = fmt.Fprintln(fs.Output(), "Reads the run's series, the database's CPU (the pod's "+podCPUFileName+", else "+cloudsqlCPUFileName+") and the probe report")
		_, _ = fmt.Fprintln(fs.Output(), "from the step and writes report.json and REPORT.md; exits 0 all pass, 1 naming each fail, 2 naming each")
		_, _ = fmt.Fprintln(fs.Output(), "unmeasured, 3 for an input it could not read or write and 4 for a flag it refused, having judged nothing.")
		_, _ = fmt.Fprintln(fs.Output(), "With -job it first reads the Job's files from its log (Cloud Logging), and for a step with no")
		_, _ = fmt.Fprintln(fs.Output(), podCPUFileName+" the Cloud SQL instance's CPU into "+cloudsqlCPUFileName+", and its disk reads, memory and data")
		_, _ = fmt.Fprintln(fs.Output(), "cache into "+cloudsqlIOFileName+" (Cloud Monitoring); the report gives these and pg_stat_io's reads ungated,")
		_, _ = fmt.Fprintln(fs.Output(), "each unmeasured with its reason where the run has no reading, such as an instance with no data cache.")
		_, _ = fmt.Fprintln(fs.Output(), "From judge-input's reading of the search family's request lines in the measured window it reports, ungated,")
		_, _ = fmt.Fprintln(fs.Output(), measureSearchDegraded+", the share of the answers marked "+searchDegradedField+", "+measureSearchDegraded+".<reason>, each")
		_, _ = fmt.Fprintln(fs.Output(), "reason's share, and "+measureSearchDegraded+"."+searchDegradedMeaningPartial+".<cause>, each "+searchMeaningPartialField+" cause's,")
		_, _ = fmt.Fprintln(fs.Output(), "unmeasured with no answer in the window; and "+measureVoidSearchColdGraph+", the answers marked "+searchDegradedMeaningPartial+" for")
		_, _ = fmt.Fprintln(fs.Output(), "a missing or cold meaning graph ("+strings.Join(searchColdGraphCauses, ", ")+"), at most 0 or the run is void, unmeasured only")
		_, _ = fmt.Fprintln(fs.Output(), "where the step holds no request line of the search family. "+measureVoidGraphNotWalkable+", from pg-statements.json's")
		_, _ = fmt.Fprintln(fs.Output(), "meaning_graphs (graph-walkable's reading at each edge of the window), passes where both edges read every")
		_, _ = fmt.Fprintln(fs.Output(), "large meaning graph walkable, fails naming each large graph not walkable and its edge, and is unmeasured,")
		_, _ = fmt.Fprintln(fs.Output(), "naming why, where an edge is missing or unmeasured. For a judge input of judge-input -base-build it writes none")
		_, _ = fmt.Fprintln(fs.Output(), "of these search lines and "+measureRunBaseBuild+" in their place, ungated: "+baseBuildNote+".")
		_, _ = fmt.Fprintln(fs.Output(), "With -named-changes it asks git whether the run's Dispatch build holds each named change, names each in the")
		_, _ = fmt.Fprintln(fs.Output(), "report's header and says on each line of a lacked change's routes and families that the build lacks it.")
		fs.PrintDefaults()
	}
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	switch {
	case fs.NArg() > 0:
		return usage(fmt.Errorf("unexpected argument %q", fs.Arg(0)))
	case *step == "":
		return usage(errors.New("-step is required: the step directory the run wrote its series into"))
	case *floors != "" && *floors != floorsTenfold:
		return usage(fmt.Errorf("-floors %q is not %s", *floors, floorsTenfold))
	}
	if *out == "" {
		*out = *step
	}
	var changes []namedChange
	if *namedChanges != "" {
		var err error
		if changes, err = readNamedChanges(*namedChanges); err != nil {
			return err
		}
	}
	var tokens oauth2.TokenSource
	if *job != "" {
		switch {
		case *namespace == "":
			return usage(errors.New("-namespace is required with -job: the Job pod's namespace"))
		case *project == "":
			return usage(errors.New("-project is required with -job: the Google project of the Job's log and the Cloud SQL instance's CPU"))
		case *run == "":
			return usage(errors.New("-run is required with -job: the run id the framed lines carry"))
		case *fromFlag == "" || *toFlag == "":
			return usage(errors.New("-from and -to are required with -job: the Job log's time range, RFC3339"))
		case *vcpus <= 0:
			return usage(fmt.Errorf("-vcpus must be above 0, not %g", *vcpus))
		}
		from, err := time.Parse(time.RFC3339, *fromFlag)
		if err != nil {
			return usage(fmt.Errorf("-from: %w", err))
		}
		to, err := time.Parse(time.RFC3339, *toFlag)
		if err != nil {
			return usage(fmt.Errorf("-to: %w", err))
		}
		tokens, err = tokenSource(ctx)
		if err != nil {
			return err
		}
		if err := fetchJobFiles(ctx, *loggingAPI, tokens, pacing, *project, *namespace, *job, *run, from, to, *step); err != nil {
			return err
		}
	}
	in, run2, err := readJudgeInput(*step)
	if err != nil {
		return err
	}
	in.Floors = *floors
	if in.NamedChanges, err = namedChangesHeld(ctx, *repo, run2.ServerCommit, changes); err != nil {
		return err
	}
	if *job != "" && in.CPUFile != podCPUFileName {
		if *instance == "" {
			return usage(errors.New("-instance is required with -job for a step whose files hold no " + podCPUFileName + ": the Cloud SQL instance whose CPU is read"))
		}
		cpu, err := readCloudSQLCPUForWindow(ctx, *monitoringAPI, tokens, *project, *instance, *vcpus, run2.Window.From, run2.Window.To)
		if err != nil {
			return err
		}
		if err := writeIndentedJSON(filepath.Join(*step, cloudsqlCPUFileName), cpu); err != nil {
			return err
		}
		in.CPU, in.CPUFile = &cpu, cloudsqlCPUFileName
		cio, err := readCloudSQLIOForWindow(ctx, *monitoringAPI, tokens, *project, *instance, run2.Window.From, run2.Window.To, cpu)
		if err != nil {
			return err
		}
		if err := writeIndentedJSON(filepath.Join(*step, cloudsqlIOFileName), cio); err != nil {
			return err
		}
		in.CloudSQLIO = &cio
		writeOps, err := writeDiskOpsIntoJudgeInput(ctx, *monitoringAPI, tokens, *project, *instance, *step, run2.Window.From, run2.Window.To, cio.ReadOps.Total)
		if err != nil {
			return err
		}
		in.DiskReadOps, in.DiskWriteOps = &cio.ReadOps.Total, &writeOps
	}
	measures := runJudgeMeasures(in)
	rep := reportOf(in, run2, measures)
	b, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(*out, reportFile), append(b, '\n'), 0o644); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(*out, reportMarkdownFile), []byte(renderReportMarkdown(rep)), 0o644); err != nil {
		return err
	}
	code, named := reportExit(measures)
	logger := newLogger("judge")
	switch code {
	case exitAllPass:
		logger.Printf("every gated measure passed; wrote %s", filepath.Join(*out, reportFile))
		return nil
	case exitFailed:
		for _, id := range named {
			logger.Printf("FAIL %s", id)
		}
		return exitStatusError{status: code, err: fmt.Errorf("%d gated measures failed: %s", len(named), strings.Join(named, ", "))}
	default:
		for _, id := range named {
			logger.Printf("UNMEASURED %s", id)
		}
		return exitStatusError{status: code, err: fmt.Errorf("%d gated measures are unmeasured: %s", len(named), strings.Join(named, ", "))}
	}
}

// reportOf is report.json of a run judged from in: its identity, its measures, and the sections
// in carries beside them, the sizing made from its readings and measures.
func reportOf(in judgeInput, run reportRun, measures []measure) report {
	run.FamiliesVersion, run.NamedChanges = familiesVersion, in.NamedChanges
	return report{Schema: reportSchema, Run: run, Measures: measures, Fleet: in.Fleet, CPU: reportCPUOf(in.CPU, in.CPUFile),
		Layout: in.Layout, Background: in.Background, Rollout: in.Rollout, Minutes: in.Minutes, StandIns: in.StandIns,
		Sizing: sizingOf(in, measures)}
}

// cloudsqlDiskReadOpsMetric and cloudsqlDiskWriteOpsMetric are Cloud Monitoring's delta counts of
// the instance's disk read and write operations. judge -job sums each over the window for R3's
// disk-operations diagnostic (the plan, P-195 item 1: "CPU, disk operations, lock waits").
const (
	cloudsqlDiskReadOpsMetric  = "cloudsql.googleapis.com/database/disk/read_ops_count"
	cloudsqlDiskWriteOpsMetric = "cloudsql.googleapis.com/database/disk/write_ops_count"
)

// writeDiskOpsIntoJudgeInput reads the instance's disk write operations over [ws, we) from Cloud
// Monitoring (cloudsqlcpu.go's reader), sums them over the window, writes the sum and readOps, the
// read operations' sum of cloudsql-io.json, into judge-input.json's disk_write_ops and
// disk_read_ops so the file's R3 diagnostics hold them, and returns the write sum so the judge need
// not decode the file again. It runs before the judge judges.
func writeDiskOpsIntoJudgeInput(ctx context.Context, api string, tokens oauth2.TokenSource, project, instance, step string, ws, we time.Time, readOps float64) (float64, error) {
	writePts, err := readCloudSQLSeries(ctx, shortClient, api, tokens, project, cloudsqlDiskWriteOpsMetric, cloudsqlAlignSum, cloudsqlDatabaseID(project, instance), ws, we)
	if err != nil {
		return 0, err
	}
	path := filepath.Join(step, judgeInputFile)
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, fmt.Errorf("the run's judge input: %w", err)
	}
	var j judgeInputJSON
	if err := json.Unmarshal(b, &j); err != nil {
		return 0, fmt.Errorf("%s is not %s: %w", path, judgeInputFile, err)
	}
	writeOps := sumCloudSQLPoints(writePts)
	j.DiskReadOps, j.DiskWriteOps = &readOps, &writeOps
	if err := writeIndentedJSON(path, j); err != nil {
		return 0, err
	}
	return writeOps, nil
}

// sumCloudSQLPoints is the sum of the aligned points' values: each disk-ops point is a window-
// minute delta, so their sum over the window is the total operations.
func sumCloudSQLPoints(points []cloudsqlPoint) float64 {
	var total float64
	for _, p := range points {
		total += p.Value
	}
	return total
}

// judgeInputFile is the assembled input a run writes into the step directory for the judge: the
// window's series, the families the mix drove, the routes of more than 1,000 a day, the pod
// restarts and the probe lines. The CPU is db-cpu.json or cloudsql-cpu.json beside it.
const judgeInputFile = "judge-input.json"

// judgeInputJSON is judgeInputFile on disk, with the report's run identity.
type judgeInputJSON struct {
	Run                reportRun        `json:"run"`
	Window             windowSeries     `json:"window"`
	Families           []routeClass     `json:"families"`
	RouteDaily         map[string]int64 `json:"route_daily"`
	ShortEntries       []shortEntry     `json:"short_entries,omitempty"`
	CPUMinutesExpected int              `json:"cpu_minutes_expected"`
	// Restarts are the restarts of the run's containers in the window, absent for a run that did
	// not read its pods at the window's start and end.
	Restarts *podRestarts `json:"restarts,omitempty"`
	Probe    []measure    `json:"probe"`
	// Unwritten are the lines of each part the run ran whose file the step lacks.
	Unwritten []measure `json:"unwritten,omitempty"`
	// Effects are Part D's six effects measures, which judge-input reads from effects.json
	// (evaluateEffects); absent for a run that drove no mix.
	Effects               []measure           `json:"effects,omitempty"`
	Statements            []rankedStatement   `json:"statements"`
	StatementsPartial     bool                `json:"statements_partial"`
	OutboxOldestUnsentMax *float64            `json:"outbox_oldest_unsent_max"`
	OutboxBeforeWindow    int                 `json:"outbox_before_window,omitempty"`
	OutboxBeforeWindowMax *float64            `json:"outbox_before_window_max,omitempty"`
	LockWaits             *int                `json:"lock_waits"`
	DiskReadOps           *float64            `json:"disk_read_ops"`
	DiskWriteOps          *float64            `json:"disk_write_ops"`
	Entries               []replayEntryCounts `json:"entries"`
	// IO, HotSet and MeaningGraphs are pg-statements.json's io, hot_set and meaning_graphs, each
	// absent where the step holds none.
	IO            *pgIOWindow         `json:"io,omitempty"`
	HotSet        *pgHotSet           `json:"hot_set,omitempty"`
	MeaningGraphs *judgeMeaningGraphs `json:"meaning_graphs,omitempty"`
	// Void is what a run void for counts for nothing on (voidReadings), absent from a judge input
	// written before judge-input read it.
	Void *voidReadings `json:"void,omitempty"`
	// BaseBuild is judge-input -base-build's, absent for any other build.
	BaseBuild bool `json:"base_build,omitempty"`
	// RequestLineP95 is the exact p95 of the copy's request lines per family (series.agreement),
	// which judge-input computes from the Dispatch pods' logs (final-metrics-<pod>.log) and writes
	// here so the Job need not ship those logs to the issue pod.
	RequestLineP95 map[routeFamily]float64 `json:"request_line_p95,omitempty"`
	// Fleet is the run's fleet.peers (reportFleet), read from fleet.json (loadgen fleet-peers)
	// when the step holds one; absent for a run with no fleet.json, when the report carries none.
	// judge-input assembles it and the report carries it ungated, beside the run's identity.
	Fleet *reportFleet `json:"fleet,omitempty"`
	// GitHubFake is the run's github-fake.json, absent for a run that named no GitHub fake.
	GitHubFake *githubFakeWindow `json:"github_fake,omitempty"`
	// ResultsMix is whether the mix the run replayed holds a results route (mixHoldsResults), and
	// DeployMix whether it holds a deploy write.
	ResultsMix bool `json:"results_mix,omitempty"`
	DeployMix  bool `json:"deploy_mix,omitempty"`
	// DeployLock is the lock sampler's reading of the window (summary.json's ungranted_locks).
	DeployLock *deployLockReading `json:"deploy_lock,omitempty"`
	// Copy is what the step's copy.json says of the copy; absent for a step with none.
	Copy *copyFacts `json:"copy,omitempty"`
	// Merges is the step's merges.json, absent for a run that published no merge.
	Merges *mergesRecord `json:"merges,omitempty"`
	// Load is what the load lines read, absent for a run that drove no saved mix.
	Load *loadFacts `json:"load,omitempty"`
	// ArtifactsLargestBytes is the largest answer of the artifacts listing in the copy's request
	// lines (final-metrics-<pod>.log), absent where they hold none.
	ArtifactsLargestBytes *int64 `json:"artifacts_largest_bytes,omitempty"`
	// Layout is the step's layout.json, Background its background-start.json and
	// background-end.json, Rollout its rollout.json, Minutes summary.json's minutes, StandIns its
	// stand-ins.json, and Sizing the sizing's readings of a run of layout split (sizingReadingsOf);
	// each absent where the step holds none.
	Layout     *stepLayout      `json:"layout,omitempty"`
	Background reportBackground `json:"background"`
	Rollout    *stepRollout     `json:"rollout,omitempty"`
	Minutes    []minuteFailures `json:"minutes,omitempty"`
	StandIns   *stepStandIns    `json:"stand_ins,omitempty"`
	Sizing     *sizingReadings  `json:"sizing,omitempty"`
	// HubStore is the step's hub-store.json, absent where the step holds none.
	HubStore *hubStoreRecord `json:"hub_store,omitempty"`
}

// readJudgeInput reads judge-input.json and the database's CPU from step into a judgeInput: the
// Postgres pod's db-cpu.json where the step holds it, else cloudsql-cpu.json; and the Cloud SQL
// instance's reads, cloudsql-io.json, where the step holds it.
func readJudgeInput(step string) (judgeInput, reportRun, error) {
	b, err := os.ReadFile(filepath.Join(step, judgeInputFile))
	if err != nil {
		return judgeInput{}, reportRun{}, fmt.Errorf("the run's judge input: %w", err)
	}
	var j judgeInputJSON
	if err := json.Unmarshal(b, &j); err != nil {
		return judgeInput{}, reportRun{}, fmt.Errorf("%s is not %s: %w", filepath.Join(step, judgeInputFile), judgeInputFile, err)
	}
	in := judgeInput{
		Window:                j.Window,
		Families:              j.Families,
		RouteDaily:            j.RouteDaily,
		ShortEntries:          j.ShortEntries,
		CPUMinutesExpected:    j.CPUMinutesExpected,
		Restarts:              j.Restarts,
		Probe:                 j.Probe,
		Unwritten:             j.Unwritten,
		Effects:               j.Effects,
		Statements:            j.Statements,
		StatementsPartial:     j.StatementsPartial,
		OutboxOldestUnsentMax: j.OutboxOldestUnsentMax,
		OutboxBeforeWindow:    j.OutboxBeforeWindow,
		OutboxBeforeWindowMax: j.OutboxBeforeWindowMax,
		LockWaits:             j.LockWaits,
		DiskReadOps:           j.DiskReadOps,
		DiskWriteOps:          j.DiskWriteOps,
		Entries:               j.Entries,
		IO:                    j.IO,
		HotSet:                j.HotSet,
		MeaningGraphs:         j.MeaningGraphs,
		Void:                  j.Void,
		BaseBuild:             j.BaseBuild,
		Fleet:                 j.Fleet,
		RequestLineP95:        j.RequestLineP95,
		GitHubFake:            j.GitHubFake,
		Measured:              j.Run.Window,
		ResultsMix:            j.ResultsMix,
		DeployMix:             j.DeployMix,
		DeployLock:            j.DeployLock,
		Copy:                  j.Copy,
		Merges:                j.Merges,
		Load:                  j.Load,
		ArtifactsLargestBytes: j.ArtifactsLargestBytes,
		Layout:                j.Layout,
		Background:            j.Background,
		Rollout:               j.Rollout,
		Minutes:               j.Minutes,
		StandIns:              j.StandIns,
		Sizing:                j.Sizing,
		HubStore:              j.HubStore,
	}
	for _, c := range []struct{ file, source string }{{podCPUFileName, podCPUSource}, {cloudsqlCPUFileName, cloudsqlCPUSource}} {
		cpu, found, err := readStepFile[cloudsqlCPUFile](filepath.Join(step, c.file), "database CPU", "a CPU file", true)
		if err != nil {
			return judgeInput{}, reportRun{}, err
		}
		if found {
			if cpu.Source == "" {
				cpu.Source = c.source
			}
			in.CPU, in.CPUFile = &cpu, c.file
			break
		}
	}
	cio, found, err := readStepFile[cloudsqlIOFile](filepath.Join(step, cloudsqlIOFileName), "Cloud SQL reads", "a Cloud SQL reads file", true)
	if err != nil {
		return judgeInput{}, reportRun{}, err
	}
	if found {
		in.CloudSQLIO = &cio
	}
	return in, j.Run, nil
}
