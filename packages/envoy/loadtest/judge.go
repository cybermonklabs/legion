package main

import (
	"bufio"
	"cmp"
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
	"sort"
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
	// cache (cloudsql-io.json); each nil where the step holds none. MeaningGraphsUnmeasured is why
	// the run read no meaning graph, "" where it did or did not say.
	IO                      *pgIOWindow
	HotSet                  *pgHotSet
	MeaningGraphs           *judgeMeaningGraphs
	MeaningGraphsUnmeasured string
	CloudSQLIO              *cloudsqlIOFile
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
	// DatabaseBytes, SharedBuffersBytes, Extensions, Activity and SearchStatements are
	// pg-statements.json's, each nil where the step holds none: the database's size and
	// shared_buffers at the window's start, its extensions, the active backends by wait-event type
	// by minute, and the search route's statements.
	DatabaseBytes      *int64
	SharedBuffersBytes *int64
	Extensions         []pgExtension
	Activity           *pgActivityWindow
	SearchStatements   *pgSearchStatements
	// SearchMinutes are the window's minutes of search answers and SearchFound the replay's search
	// answers that found an item, from judge-input.
	SearchMinutes []searchMinute
	SearchFound   *searchFoundReading
	// DiskLimits and ProjectionBytes are the judge's flags, and DiskType the step's instance.json's
	// dataDiskType, "" where the step holds none; RelatedChecks is the step's related-checks.json,
	// nil where it holds none.
	DiskLimits      diskLimits
	ProjectionBytes int64
	DiskType        string
	RelatedChecks   *relatedChecks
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
	// entry keep accepts short of its offer. A search line counts each 2xx answer marked degraded
	// above every limit (searchDegradedAtInf), so a fast degraded answer cannot hold a percentile
	// under its limit, and its p95 and p99 are unmeasured where no reading of the search answers
	// names them; the degraded counts by class and cause follow it, ungated.
	requestMeasures := func(idOf func(stat string) string, keep func(map[string]string) bool, search bool, p95Limit, p99Limit float64) []measure {
		reason := in.Window.Reason
		if !in.Window.Unmeasured {
			reason = in.shortOf(keep)
		}
		if reason != "" {
			return []measure{unmeasured(idOf("p95"), unitSeconds, p95Limit, reason), unmeasured(idOf("p99"), unitSeconds, p99Limit, reason),
				unmeasured(idOf("5xx_rate"), unitRatio, errorShareLimitFamily, reason)}
		}
		h := aggregateHistogram(in.Window.Delta, httpDurationMetric, keep)
		fives := errorShareMeasure(idOf("5xx_rate"), in.Window.Delta, keep, errorShareLimitFamily)
		if !search {
			return []measure{percentileMeasure(idOf("p95"), h, 0.95, p95Limit), percentileMeasure(idOf("p99"), h, 0.99, p99Limit), fives}
		}
		atInf, counts, why := searchDegradedAtInf(h, in.Void, keep)
		if why != "" && h.Count > 0 {
			why = "the search answers marked degraded cannot be counted above every limit: " + why
			return []measure{unmeasured(idOf("p95"), unitSeconds, p95Limit, why), unmeasured(idOf("p99"), unitSeconds, p99Limit, why), fives}
		}
		out := []measure{percentileMeasure(idOf("p95"), atInf, 0.95, p95Limit), percentileMeasure(idOf("p99"), atInf, 0.99, p99Limit)}
		if why != "" {
			return append(out, fives)
		}
		for i := range out {
			if out[i].State != measureUnmeasured {
				out[i].Reason = searchDegradedText(counts)
			}
		}
		return append(append(out, fives), searchDegradedCountMeasures(idOf, counts)...)
	}

	// Per family and kind (its reads, or its writes): p95, p99 and the 5xx share.
	for _, class := range in.Families {
		p95Limit, p99Limit := percentileLimitsFor(class.Family, class.Kind)
		idOf := func(stat string) string { return fmt.Sprintf(measureFamilyIDFormat, class.Family, class.Kind, stat) }
		measures = append(measures, requestMeasures(idOf, keepClass(class), class.Family == familySearch, p95Limit, p99Limit)...)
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
		measures = append(measures, requestMeasures(idOf, keepRoute(method, pattern), class.Family == familySearch, p95Limit, p99Limit)...)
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
	measures = append(measures, writeLimitVoidMeasure(in.CloudSQLIO, in.DiskLimits))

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
// disk operations, the database's reads and writes, memory, hot set and data cache
// (readingsMeasures), the disk at ten times, the resource that limits it by minute, the search
// route's statements, the run's extensions and named changes, the replay's
// offered/sent/answered/dropped per entry, series.agreement, the series' p95 beside the copy's own
// request lines' p95 for each family, the share of the replay's searches that found an item, and
// the share of the window's search answers marked degraded, by class (searchDegradedMeasures), a
// base build's too, read from its lines' shapes and fallbacks.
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
	out = append(out, readingsMeasures(in)...)
	out = append(out, diskAtTenfoldMeasures(in.DatabaseBytes, in.ProjectionBytes, in.DiskType)...)
	out = append(out, limitingMeasures(limitingMinutesOf(in), in.Activity)...)
	// The window's top statements by their increase, each with its time a block read.
	for _, s := range in.Statements {
		m := diagnostic(fmt.Sprintf("db.statement.%d.total_exec_time_increase", s.QueryID), s.TotalExecTimeIncrease, "ms")
		if in.StatementsPartial {
			m.Reason = "partial: pg_stat_statements evicted a statement in the window (dealloc rose)"
		}
		out = append(out, m, statementReadMeasure(fmt.Sprintf(measureStatementReadFormat, s.QueryID), s, in.IO))
	}
	out = append(out, searchStatementMeasures(in.SearchStatements, in.IO)...)
	out = append(out, recordMeasures(in.Extensions, in.NamedChanges)...)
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
	out = append(out, searchFoundMeasures(in.SearchFound)...)
	out = append(out, relatedLegMeasures(in.RelatedChecks)...)
	return append(out, searchDegradedMeasures(in.Void)...)
}

// The ids and units of the database's reads, all diagnostics. A disk rate's lines are its base
// and .mean, .p95_1m, .max_1m and .max_1m_of_limit (rateMeasures).
const (
	measureDBIOReads                 = "db.io.reads"
	measureDBIOReadTime              = "db.io.read_time_ms"
	measureDBIOReadMean              = "db.io.read_ms_mean"
	measureDBIORelationReads         = "db.io.relation.reads"
	measureDBIORelationReadTime      = "db.io.relation.read_time_ms"
	measureDBIORelationReadMean      = "db.io.relation.read_ms_mean"
	measureStatementReadFormat       = "db.statement.%d.read_ms_per_block"
	measureSearchReadMean            = "db.search.read_ms_per_block"
	measureSearchStatementReadFormat = "db.search.statement.%d.read_ms_per_block"
	measureDiskReadIOPS              = "db.disk.read_iops"
	measureDiskReadBytes             = "db.disk.read_bytes_per_s"
	measureDiskWriteIOPS             = "db.disk.write_iops"
	measureDiskWriteBytes            = "db.disk.write_bytes_per_s"
	measureMemoryTotalUsageMax       = "db.memory.total_usage_max"
	measureMemoryQuota               = "db.memory.quota"
	measureMemoryComponents          = "db.memory.components"
	measureHotSetBytes               = "db.hot_set.bytes"
	measureHotSetOfMemory            = "db.hot_set.share_of_memory"
	measureHotSetOfSharedBuffers     = "db.hot_set.share_of_shared_buffers"
	measureSharedBuffers             = "db.shared_buffers.bytes"
	measureDataCacheUsedMax          = "db.data_cache.bytes_used_max"
	measureDataCacheQuota            = "db.data_cache.quota"
	measureDataCacheHitRatio         = "db.data_cache.hit_ratio"

	unitMilliseconds    = "ms"
	unitBytes           = "bytes"
	unitPercent         = "%"
	unitReadsPerSecond  = "reads/s"
	unitWritesPerSecond = "writes/s"
	unitBytesPerSecond  = "bytes/s"
)

// mibBytes is the bytes of one MiB, the unit the disk's throughput limits are given in.
const mibBytes = 1 << 20

// trackIOTimingOff is why a read time is unmeasured where track_io_timing was off.
const trackIOTimingOff = "track_io_timing was off at an edge of the window, so Postgres timed no read"

// unmeasuredDiagnostic is an ungated measure the run did not read, with why.
func unmeasuredDiagnostic(id, unit, reason string) measure {
	return measure{ID: id, Unit: unit, State: measureUnmeasured, Reason: reason}
}

// pgIOMeasures are pg_stat_io's reads over the window: every backend's reads, their time and its
// mean, each with the client backends' in its reason, and the same three of the relations' reads,
// whose mean is the mean read latency; the times and the means are unmeasured with
// track_io_timing off, and a mean with no read. None for a step without the reading.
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
	rel := io.Relation
	relReads := diagnostic(measureDBIORelationReads, float64(rel.Reads), unitCount)
	relReads.Reason = "pg_stat_io's reads over the window of object relation, every backend's"
	if !io.TrackIOTiming {
		return []measure{reads, unmeasuredDiagnostic(measureDBIOReadTime, unitMilliseconds, trackIOTimingOff),
			unmeasuredDiagnostic(measureDBIOReadMean, unitMilliseconds, trackIOTimingOff),
			relReads, unmeasuredDiagnostic(measureDBIORelationReadTime, unitMilliseconds, trackIOTimingOff),
			unmeasuredDiagnostic(measureDBIORelationReadMean, unitMilliseconds, trackIOTimingOff)}
	}
	readTime := diagnostic(measureDBIOReadTime, all.ReadTimeMs, unitMilliseconds)
	readTime.Reason = fmt.Sprintf("client backends %.3f ms", client.ReadTimeMs)
	mean := unmeasuredDiagnostic(measureDBIOReadMean, unitMilliseconds, "pg_stat_io counted no read in the window")
	if all.Reads > 0 {
		mean = diagnostic(measureDBIOReadMean, all.ReadTimeMs/float64(all.Reads), unitMilliseconds)
		if client.Reads > 0 {
			mean.Reason = fmt.Sprintf("client backends %.3f ms", client.ReadTimeMs/float64(client.Reads))
		}
	}
	relMean := unmeasuredDiagnostic(measureDBIORelationReadMean, unitMilliseconds, "pg_stat_io counted no read of a relation in the window")
	if rel.Reads > 0 {
		relMean = diagnostic(measureDBIORelationReadMean, rel.ReadTimeMs/float64(rel.Reads), unitMilliseconds)
		relMean.Reason = "read_time over reads of pg_stat_io's relation rows over the window; with Postgres 18's I/O workers read_time can leave out part of an I/O, so the instance's read IOPS stand beside it"
	}
	return []measure{reads, readTime, mean, relReads, diagnostic(measureDBIORelationReadTime, rel.ReadTimeMs, unitMilliseconds), relMean}
}

// statementReadMeasure is id, the milliseconds statement s waited for each block it read from
// outside shared buffers in the window.
func statementReadMeasure(id string, s rankedStatement, io *pgIOWindow) measure {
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

// searchStatementMeasures are db.search.read_ms_per_block, the milliseconds the search route's
// statements waited for each block they read from outside shared buffers in the window, summed
// over them, and each statement's own; unmeasured, naming why, for a watcher given no list of them.
func searchStatementMeasures(s *pgSearchStatements, io *pgIOWindow) []measure {
	if s == nil {
		return []measure{unmeasuredDiagnostic(measureSearchReadMean, unitMilliseconds,
			pgStatementsFileName+" holds no search_statements: pg-statements was given no -search-statements, the search route's statements")}
	}
	var all rankedStatement
	var each []measure
	for _, st := range s.Statements {
		all.SharedBlksReadIncrease += st.SharedBlksReadIncrease
		all.SharedBlkReadTimeIncrease += st.SharedBlkReadTimeIncrease
		each = append(each, statementReadMeasure(fmt.Sprintf(measureSearchStatementReadFormat, st.QueryID), st, io))
	}
	m := statementReadMeasure(measureSearchReadMean, all, io)
	if len(s.Statements) == 0 {
		m = unmeasuredDiagnostic(measureSearchReadMean, unitMilliseconds, "no statement of the window matches -search-statements: "+strings.Join(s.Patterns, ", "))
	} else if m.Value != nil {
		m.Reason += fmt.Sprintf(", over the %d statements -search-statements matches", len(s.Statements))
	}
	return append([]measure{m}, each...)
}

// readingsMeasures are the instance's disk reads and writes a second, by minute against the
// shape's limits, its memory, the hot set's bytes beside its memory quota and its shared_buffers,
// its memory's components and its data cache; each line of the Cloud SQL reads only where the step
// holds them.
func readingsMeasures(in judgeInput) []measure {
	var out []measure
	f, l := in.CloudSQLIO, in.DiskLimits
	if f != nil {
		out = append(out, rateMeasures(measureDiskReadIOPS, unitReadsPerSecond, f.ReadOps, l.ReadIOPS, "-read-limit-iops")...)
		out = append(out, rateMeasures(measureDiskReadBytes, unitBytesPerSecond, f.ReadBytes, l.ReadMiBps*mibBytes, "-read-limit-mibps")...)
		out = append(out, rateMeasures(measureDiskWriteIOPS, unitWritesPerSecond, f.WriteOps, l.WriteIOPS, "-write-limit-iops")...)
		out = append(out, rateMeasures(measureDiskWriteBytes, unitBytesPerSecond, f.WriteBytes, l.WriteMiBps*mibBytes, "-write-limit-mibps")...)
		out = append(out, diagnostic(measureMemoryTotalUsageMax, f.Memory.TotalUsageMaxBytes, unitBytes),
			cloudsqlMeasure(measureMemoryQuota, f.Memory.QuotaBytes, unitBytes, f.Memory.QuotaMetric))
	}
	if in.HotSet != nil {
		out = append(out, hotSetMeasure(*in.HotSet))
		out = append(out, hotSetShares(*in.HotSet, f, in.SharedBuffersBytes)...)
	}
	if in.SharedBuffersBytes != nil {
		out = append(out, diagnostic(measureSharedBuffers, float64(*in.SharedBuffersBytes), unitBytes))
	}
	if f != nil {
		out = append(out, memoryComponentMeasures(f.MemoryComponents)...)
		out = append(out, dataCacheMeasures(f.DataCache)...)
	}
	return out
}

// rateMeasures are a disk rate's lines: its mean, the nearest-rank p95 of its minutes and its
// highest minute, a rate a second, and that highest minute's share of limit, a rate a second given
// by the judge's flag, unmeasured where the flag was not given.
func rateMeasures(base, unit string, r cloudsqlRate, limit float64, flag string) []measure {
	out := []measure{
		cloudsqlMeasure(base+".mean", r.PerSMean, unit, r.Metric),
		cloudsqlMeasure(base+".p95_1m", r.PerSP95, unit, r.Metric),
		cloudsqlMeasure(base+".max_1m", r.PerSMax1m, unit, r.Metric),
	}
	id := base + ".max_1m_of_limit"
	switch {
	case limit <= 0:
		return append(out, unmeasuredDiagnostic(id, unitRatio, "the judge was given no "+flag+", the shape's disk limit, which the judge cannot know"))
	case r.PerSMax1m == nil:
		return append(out, unmeasuredDiagnostic(id, unitRatio, fmt.Sprintf("Cloud Monitoring holds no point of %s for the window", r.Metric)))
	}
	m := diagnostic(id, *r.PerSMax1m/limit, unitRatio)
	m.Reason = fmt.Sprintf("the highest minute's %g %s against %s's %g %s", *r.PerSMax1m, unit, flag, limit, unit)
	return append(out, m)
}

// hotSetShares are the hot set's total bytes as a share of the instance's memory and of its
// shared_buffers, each unmeasured where the step holds no reading of it or the hot set none.
func hotSetShares(h pgHotSet, f *cloudsqlIOFile, sharedBuffers *int64) []measure {
	memory := unmeasuredDiagnostic(measureHotSetOfMemory, unitRatio, "the step holds no "+cloudsqlIOFileName+" with the instance's memory quota")
	buffers := unmeasuredDiagnostic(measureHotSetOfSharedBuffers, unitRatio, pgStatementsFileName+" holds no shared_buffers_bytes")
	if len(h.Relations) == 0 {
		memory.Reason, buffers.Reason = "none of the listed relations is in the database", "none of the listed relations is in the database"
		return []measure{memory, buffers}
	}
	if f != nil && f.Memory.QuotaBytes != nil && *f.Memory.QuotaBytes > 0 {
		memory = diagnostic(measureHotSetOfMemory, float64(h.TotalBytes) / *f.Memory.QuotaBytes, unitRatio)
		memory.Reason = fmt.Sprintf("%d bytes of the instance's %g", h.TotalBytes, *f.Memory.QuotaBytes)
	}
	if sharedBuffers != nil && *sharedBuffers > 0 {
		buffers = diagnostic(measureHotSetOfSharedBuffers, float64(h.TotalBytes)/float64(*sharedBuffers), unitRatio)
		buffers.Reason = fmt.Sprintf("%d bytes of shared_buffers' %d", h.TotalBytes, *sharedBuffers)
	}
	return []measure{memory, buffers}
}

// memoryComponentMeasures are each of the memory's components' mean and highest minute, in percent
// of the instance's memory, or one line unmeasured where Cloud Monitoring held none.
func memoryComponentMeasures(c cloudsqlMemoryComponents) []measure {
	if len(c.Components) == 0 {
		return []measure{unmeasuredDiagnostic(measureMemoryComponents, unitPercent, fmt.Sprintf("Cloud Monitoring holds no point of %s for the window", cmp.Or(c.Metric, cloudsqlMemoryComponentsMetric)))}
	}
	var out []measure
	for _, comp := range c.Components {
		base := measureMemoryComponents + "." + strings.ToLower(comp.Component)
		out = append(out, diagnostic(base+".mean", comp.MeanPct, unitPercent), diagnostic(base+".max_1m", comp.MaxPct, unitPercent))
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

// diskLimits are the shape's disk limits the judge is given, each a rate a second and 0 where not
// given: the read IOPS and MiB/s its disk's type and size allow, and the regional write IOPS and
// MiB/s of its disk type and vCPUs (Cloud SQL's storage page), which a zonal run's writes must stay
// under, since production runs regional. The judge cannot know the shape, so each is a flag.
type diskLimits struct {
	ReadIOPS   float64 `json:"read_iops,omitempty"`
	ReadMiBps  float64 `json:"read_mibps,omitempty"`
	WriteIOPS  float64 `json:"write_iops,omitempty"`
	WriteMiBps float64 `json:"write_mibps,omitempty"`
}

// measureVoidDiskWriteLimit is the void line of a run whose writes passed the regional write limit
// in a minute, and voidWriteLimitMinutes how many such minutes a counted run may hold.
const (
	measureVoidDiskWriteLimit = "void.disk.write_limit"
	voidWriteLimitMinutes     = 0.0
)

// writeLimitVoidMeasure is void.disk.write_limit, the window's minutes whose write IOPS or write
// throughput is above the shape's regional write limit, at most 0: production's regional instance
// could not have taken such a minute's writes. It is unmeasured, naming why, where the judge was
// given no write limit, the step holds no Cloud SQL reads, or Cloud Monitoring held no write point.
func writeLimitVoidMeasure(f *cloudsqlIOFile, l diskLimits) measure {
	unmeasured := func(reason string) measure {
		return measure{ID: measureVoidDiskWriteLimit, Unit: unitCount, Limit: new(voidWriteLimitMinutes), Comparison: compareAtMost,
			State: measureUnmeasured, Reason: reason}
	}
	switch {
	case l.WriteIOPS <= 0 || l.WriteMiBps <= 0:
		return unmeasured("the judge was given no -write-limit-iops and -write-limit-mibps, the regional write limit of the shape's disk type and vCPUs, so whether a minute's writes passed it is not known")
	case f == nil:
		return unmeasured("the step holds no " + cloudsqlIOFileName + ", the instance's disk writes by minute, which judge -job reads")
	case len(f.WriteOps.Points) == 0 && len(f.WriteBytes.Points) == 0:
		return unmeasured(fmt.Sprintf("Cloud Monitoring holds no point of %s or %s for the window", cloudsqlDiskWriteOpsMetric, cloudsqlDiskWriteBytesMetric))
	}
	period := cloudsqlAlignment.Seconds()
	over := map[time.Time][]string{}
	for _, p := range f.WriteOps.Points {
		if iops := p.Delta / period; iops > l.WriteIOPS {
			over[p.At] = append(over[p.At], fmt.Sprintf("%.0f writes/s", iops))
		}
	}
	for _, p := range f.WriteBytes.Points {
		if mibps := p.Delta / period / mibBytes; mibps > l.WriteMiBps {
			over[p.At] = append(over[p.At], fmt.Sprintf("%.1f MiB/s", mibps))
		}
	}
	m := atMostMeasure(measureVoidDiskWriteLimit, float64(len(over)), voidWriteLimitMinutes, unitCount)
	m.Gated = false
	m.Reason = fmt.Sprintf("no minute's writes above the regional limit of %g IOPS and %g MiB/s", l.WriteIOPS, l.WriteMiBps)
	if len(over) > 0 {
		var minutes []string
		for _, at := range slices.SortedFunc(maps.Keys(over), time.Time.Compare) {
			minutes = append(minutes, fmt.Sprintf("the minute to %s at %s", at.UTC().Format(time.RFC3339), strings.Join(over[at], " and ")))
		}
		m.Reason = fmt.Sprintf("writes above the regional limit of %g IOPS and %g MiB/s in %s", l.WriteIOPS, l.WriteMiBps, strings.Join(minutes, "; "))
	}
	return m
}

// The disk at ten times: the copy's size, the projection's at ten times, and the disk that holds
// the larger of the two with diskTenfoldFreeTenths of it free, in whole GiB.
const (
	measureDiskCopyBytes       = "db.disk.copy_bytes"
	measureDiskProjectionBytes = "db.disk.projection_bytes"
	measureDiskTenfoldGiB      = "db.disk.tenfold_gib"
	diskTenfoldFreeTenths      = 3
)

// diskAtTenfold is the disk at ten times as the report holds it: the copy's bytes, the projection's,
// which of the two is larger, the disk that holds it with 30% free, and the shape's disk type.
type diskAtTenfold struct {
	CopyBytes       *int64 `json:"copy_bytes"`
	ProjectionBytes *int64 `json:"projection_bytes"`
	Larger          string `json:"larger"`
	GiB             int64  `json:"gib"`
	DiskType        string `json:"disk_type"`
}

// diskAtTenfoldOf is the disk that holds the larger of copyBytes, the database's size at the
// window's start, and projection (0 for none) with 30% free; nil where neither is known.
func diskAtTenfoldOf(copyBytes *int64, projection int64, diskType string) *diskAtTenfold {
	d := &diskAtTenfold{CopyBytes: copyBytes, DiskType: diskType}
	var larger int64
	if copyBytes != nil {
		larger, d.Larger = *copyBytes, "copy"
	}
	if projection > 0 {
		d.ProjectionBytes = &projection
		if projection > larger {
			larger, d.Larger = projection, "projection"
		}
	}
	if d.Larger == "" {
		return nil
	}
	used := int64(10-diskTenfoldFreeTenths) << 30
	d.GiB = (larger*10 + used - 1) / used
	return d
}

// diskAtTenfoldMeasures are the copy's bytes, the projection's and the disk at ten times, each
// unmeasured, naming why, where its reading is missing.
func diskAtTenfoldMeasures(copyBytes *int64, projection int64, diskType string) []measure {
	copyLine := unmeasuredDiagnostic(measureDiskCopyBytes, unitBytes, pgStatementsFileName+" holds no database_bytes, the database's size at the window's start")
	if copyBytes != nil {
		copyLine = diagnostic(measureDiskCopyBytes, float64(*copyBytes), unitBytes)
		copyLine.Reason = "pg_database_size of the copy at the window's start"
	}
	projectionLine := unmeasuredDiagnostic(measureDiskProjectionBytes, unitBytes, "the judge was given no -projection-bytes, the projection of the database's size at ten times")
	if projection > 0 {
		projectionLine = diagnostic(measureDiskProjectionBytes, float64(projection), unitBytes)
		projectionLine.Reason = "-projection-bytes"
	}
	d := diskAtTenfoldOf(copyBytes, projection, diskType)
	if d == nil {
		return []measure{copyLine, projectionLine, unmeasuredDiagnostic(measureDiskTenfoldGiB, unitGiB, "neither the copy's size nor the projection is known")}
	}
	disk := diagnostic(measureDiskTenfoldGiB, float64(d.GiB), unitGiB)
	larger := projection
	if d.Larger == "copy" {
		larger = *copyBytes
	}
	disk.Reason = fmt.Sprintf("the %s's %d bytes, the larger, with 30%% free, on %s", d.Larger, larger,
		cmp.Or(diskType, "a disk type the step does not name: it holds no "+shapeInstanceFile))
	if projection <= 0 {
		disk.Reason += "; no projection was given"
	}
	return []measure{copyLine, projectionLine, disk}
}

// limitingMinute is one minute of the window and what limits the shape in it: the CPU's share of the
// instance's vCPUs, the disk's highest share of a limit the judge was given and which limit it is,
// the active backends and those waiting by wait-event type, and the larger of the two shares.
type limitingMinute struct {
	Minute      time.Time      `json:"minute"`
	CPU         *float64       `json:"cpu"`
	DiskShare   *float64       `json:"disk_share"`
	DiskShareOf string         `json:"disk_share_of,omitempty"`
	Active      *int           `json:"active"`
	Waiting     map[string]int `json:"waiting,omitempty"`
	Limiting    string         `json:"limiting,omitempty"`
}

// limitingMinutesOf is the resource that limits the shape by minute of the measured window, oldest
// first: a Cloud Monitoring point stands for the minute that ends at its time, and an activity
// sample for the minute it was read in. Limiting names cpu or disk, the larger share, where the
// minute holds both.
func limitingMinutesOf(in judgeInput) []limitingMinute {
	ws, we := in.Measured.From, in.Measured.To
	rows := map[time.Time]*limitingMinute{}
	row := func(at time.Time) *limitingMinute {
		if at.Before(ws) || !at.Before(we) {
			return nil
		}
		minute := ws.Add(at.Sub(ws).Truncate(time.Minute))
		r := rows[minute]
		if r == nil {
			r = &limitingMinute{Minute: minute}
			rows[minute] = r
		}
		return r
	}
	if in.CPU != nil {
		for _, p := range in.CPU.Points {
			if r := row(p.At.Add(-cloudsqlAlignment)); r != nil {
				r.CPU = new(p.Utilization)
			}
		}
	}
	if f := in.CloudSQLIO; f != nil {
		l := in.DiskLimits
		for _, d := range []struct {
			name  string
			rate  cloudsqlRate
			limit float64
		}{
			{"read_iops", f.ReadOps, l.ReadIOPS}, {"read_throughput", f.ReadBytes, l.ReadMiBps * mibBytes},
			{"write_iops", f.WriteOps, l.WriteIOPS}, {"write_throughput", f.WriteBytes, l.WriteMiBps * mibBytes},
		} {
			if d.limit <= 0 {
				continue
			}
			for _, p := range d.rate.Points {
				r := row(p.At.Add(-cloudsqlAlignment))
				if r == nil {
					continue
				}
				if share := p.Delta / cloudsqlAlignment.Seconds() / d.limit; r.DiskShare == nil || share > *r.DiskShare {
					r.DiskShare, r.DiskShareOf = new(share), d.name
				}
			}
		}
	}
	if in.Activity != nil {
		for _, s := range in.Activity.Samples {
			if r := row(s.At); r != nil {
				r.Active, r.Waiting = new(s.Active), s.Waiting
			}
		}
	}
	out := make([]limitingMinute, 0, len(rows))
	for _, minute := range slices.SortedFunc(maps.Keys(rows), time.Time.Compare) {
		r := rows[minute]
		if r.CPU != nil && r.DiskShare != nil {
			r.Limiting = "disk"
			if *r.CPU >= *r.DiskShare {
				r.Limiting = "cpu"
			}
		}
		out = append(out, *r)
	}
	return out
}

// The lines of the resource that limits the shape: the minutes the CPU's share is the larger and
// those the disk's is, the most active backends a sample saw and the most waiting on each type.
const (
	measureLimitingCPUMinutes  = "db.limiting.cpu_minutes"
	measureLimitingDiskMinutes = "db.limiting.disk_minutes"
	measureBackendsActiveMax   = "db.backends.active.max_1m"
	measureBackendsWaitingMax  = "db.backends.waiting.%s.max_1m"
)

// limitingMeasures are the minutes the CPU limits the shape and those its disk does, unmeasured
// where no minute holds both shares, and the most active backends and the most waiting on each
// wait-event type in a sample, unmeasured where the step holds no sample.
func limitingMeasures(rows []limitingMinute, activity *pgActivityWindow) []measure {
	cpu, disk := 0, 0
	for _, r := range rows {
		switch r.Limiting {
		case "cpu":
			cpu++
		case "disk":
			disk++
		}
	}
	var out []measure
	if cpu+disk == 0 {
		why := "no minute of the window holds both the CPU and the disk's share of a limit the judge was given (-read-limit-iops, -read-limit-mibps, -write-limit-iops, -write-limit-mibps)"
		out = append(out, unmeasuredDiagnostic(measureLimitingCPUMinutes, unitCount, why), unmeasuredDiagnostic(measureLimitingDiskMinutes, unitCount, why))
	} else {
		c, d := diagnostic(measureLimitingCPUMinutes, float64(cpu), unitCount), diagnostic(measureLimitingDiskMinutes, float64(disk), unitCount)
		c.Reason = fmt.Sprintf("the minutes of the %d holding both shares in which the CPU's share of the instance's vCPUs is at least the disk's highest share of its limits", cpu+disk)
		d.Reason = fmt.Sprintf("the minutes of the %d holding both shares in which the disk's highest share of its limits is above the CPU's", cpu+disk)
		out = append(out, c, d)
	}
	switch {
	case activity == nil:
		return append(out, unmeasuredDiagnostic(measureBackendsActiveMax, unitCount, pgStatementsFileName+" holds no activity, the active backends by wait-event type"))
	case len(activity.Samples) == 0:
		return append(out, unmeasuredDiagnostic(measureBackendsActiveMax, unitCount, fmt.Sprintf("pg-statements took no sample of pg_stat_activity (%d reads failed)", activity.Failures)))
	}
	active, waiting := 0, map[string]int{}
	for _, s := range activity.Samples {
		active = max(active, s.Active)
		for kind, n := range s.Waiting {
			waiting[kind] = max(waiting[kind], n)
		}
	}
	m := diagnostic(measureBackendsActiveMax, float64(active), unitCount)
	m.Reason = fmt.Sprintf("the most backends in state active in one of %d samples of pg_stat_activity, one every %g s", len(activity.Samples), activity.IntervalS)
	out = append(out, m)
	for _, kind := range sortedKeys(waiting) {
		out = append(out, diagnostic(fmt.Sprintf(measureBackendsWaitingMax, kind), float64(waiting[kind]), unitCount))
	}
	return out
}

// The record's lines: each extension of the database with its version, and the named changes the
// run's server build was judged against.
const (
	measureRunExtensionFormat = "run.extension.%s"
	measureRunNamedChanges    = "run.named_changes"
)

// recordMeasures are run.extension.<name>, each extension of the database at the window's start, 1
// with its version as the reason, and run.named_changes, how many named changes the server build
// carries, unmeasured for a judge given no -named-changes. That line names no change: a line names
// one only where its route is of a change the build lacks (withLackedChanges), and the report's
// named changes name each.
func recordMeasures(extensions []pgExtension, named []heldChange) []measure {
	var out []measure
	for _, e := range extensions {
		m := diagnostic(fmt.Sprintf(measureRunExtensionFormat, e.Name), 1, unitCount)
		m.Reason = "version " + e.Version
		out = append(out, m)
	}
	if named == nil {
		return append(out, unmeasuredDiagnostic(measureRunNamedChanges, unitCount,
			"the judge was given no -named-changes, so the record names none of the cuts the server build carries or lacks"))
	}
	carries := 0
	for _, c := range named {
		if c.Held {
			carries++
		}
	}
	m := diagnostic(measureRunNamedChanges, float64(carries), unitCount)
	m.Reason = fmt.Sprintf("the server build carries %d of the %d named changes, which the report's named changes name", carries, len(named))
	return append(out, m)
}

// measureSearchFound is the share of the replay's search answers that found at least one item.
const measureSearchFound = "search.found_share"

// searchFoundMeasures are search.found_share, the replay's 2xx search answers in the window that
// list at least one item over those that list their items, ungated with that count as its basis;
// none for a run that drove no saved mix, and unmeasured, naming why, with no such answer.
func searchFoundMeasures(r *searchFoundReading) []measure {
	switch {
	case r == nil:
		return nil
	case r.Unmeasured != "":
		return []measure{unmeasuredDiagnostic(measureSearchFound, unitRatio, r.Unmeasured)}
	case r.Answers == 0:
		return []measure{unmeasuredDiagnostic(measureSearchFound, unitRatio,
			fmt.Sprintf("the replay had no 2xx search answer in the window that lists its items (%d listed none at all)", r.Unlisted))}
	}
	m := diagnostic(measureSearchFound, float64(r.Found)/float64(r.Answers), unitRatio)
	m.Basis = &measureBasis{AtOrBelow: r.Found, Total: r.Answers}
	m.Reason = fmt.Sprintf("%d of the replay's %d 2xx search answers in the window that list their items list at least one; %d more list none at all",
		r.Found, r.Answers, r.Unlisted)
	return []measure{m}
}

// relatedChecksFile is the step's related_checks rows written in the measured window, which the
// run stores before it deletes the instance: each column's name and the rows, as relatedChecks.
const relatedChecksFile = "related-checks.json"

type relatedChecks struct {
	Columns []string `json:"columns"`
	Rows    [][]any  `json:"rows"`
}

// The related_checks columns of the cross-project leg: its read time, null where no leg ran or the
// pool refused the connection; whether it was dropped, null where no leg ran; and why, null unless
// dropped. relatedDropReasons are the reasons the server writes.
const (
	relatedLegMSColumn      = "cross_project_ms"
	relatedDroppedColumn    = "cross_project_dropped"
	relatedDropReasonColumn = "cross_project_drop_reason"
	measureRelatedLeg       = "search.related.cross_project_leg"
)

var relatedDropReasons = []string{"grace_ended", "slot_wait", "read_failed", "no_connection"}

// column is each row's value in the column name, and false where the file has no such column.
func (r *relatedChecks) column(name string) ([]any, bool) {
	i := slices.Index(r.Columns, name)
	if i < 0 {
		return nil, false
	}
	out := make([]any, len(r.Rows))
	for k, row := range r.Rows {
		if i < len(row) {
			out[k] = row[i]
		}
	}
	return out, true
}

// relatedLegMeasures are the related checks' cross-project leg, ungated: its p50, p95 and p99 by
// nearest rank over the rows with a leg time, its dropped share over the rows with a dropped flag,
// and each drop reason's count. Each is unmeasured, naming why, where the step holds no
// related-checks.json or it has no row to read, and where the file lacks the column it reads: the
// run's build writes no cross-project leg.
func relatedLegMeasures(r *relatedChecks) []measure {
	ids := []string{measureRelatedLeg + ".p50", measureRelatedLeg + ".p95", measureRelatedLeg + ".p99"}
	dropped := measureRelatedLeg + ".dropped_share"
	if r == nil {
		why := "the step holds no " + relatedChecksFile
		return []measure{unmeasuredDiagnostic(ids[0], unitSeconds, why), unmeasuredDiagnostic(ids[1], unitSeconds, why),
			unmeasuredDiagnostic(ids[2], unitSeconds, why), unmeasuredDiagnostic(dropped, unitRatio, why)}
	}
	noColumn := func(name string) string {
		return relatedChecksFile + " has no column " + name + ": the run's build writes no cross-project leg"
	}
	var out []measure
	if legs, ok := r.column(relatedLegMSColumn); !ok {
		for _, id := range ids {
			out = append(out, unmeasuredDiagnostic(id, unitSeconds, noColumn(relatedLegMSColumn)))
		}
	} else {
		var ms []int64
		for _, v := range legs {
			if n, ok := v.(float64); ok {
				ms = append(ms, int64(n))
			}
		}
		for i, q := range []float64{0.5, 0.95, 0.99} {
			s, ok := requestLineP95Seconds(ms, q)
			if !ok {
				out = append(out, unmeasuredDiagnostic(ids[i], unitSeconds, "no related check in the window ran a cross-project leg"))
				continue
			}
			m := diagnostic(ids[i], s, unitSeconds)
			m.Reason = fmt.Sprintf("nearest rank over the %d related checks with a cross-project leg time", len(ms))
			out = append(out, m)
		}
	}
	if flags, ok := r.column(relatedDroppedColumn); !ok {
		out = append(out, unmeasuredDiagnostic(dropped, unitRatio, noColumn(relatedDroppedColumn)))
	} else {
		legs, drops := 0, 0
		for _, v := range flags {
			if b, ok := v.(bool); ok {
				legs++
				if b {
					drops++
				}
			}
		}
		if legs == 0 {
			out = append(out, unmeasuredDiagnostic(dropped, unitRatio, "no related check in the window ran a cross-project leg"))
		} else {
			m := searchShareOf(dropped, drops, legs)
			m.Reason = fmt.Sprintf("%d of the %d cross-project legs dropped", drops, legs)
			out = append(out, m)
		}
	}
	reasons, ok := r.column(relatedDropReasonColumn)
	if !ok {
		return append(out, unmeasuredDiagnostic(measureRelatedLeg+".drop_reason", unitCount, noColumn(relatedDropReasonColumn)))
	}
	counts := map[string]int{}
	for _, reason := range relatedDropReasons {
		counts[reason] = 0
	}
	for _, v := range reasons {
		if s, ok := v.(string); ok {
			counts[s]++
		}
	}
	for _, reason := range sortedKeys(counts) {
		out = append(out, diagnostic(measureRelatedLeg+".drop_reason."+reason, float64(counts[reason]), unitCount))
	}
	return out
}

// reportReadings is report.json's readings: the disk limits the run was judged against, the disk at
// ten times, the 1-minute series of each reading, which Cloud Monitoring keeps at that grain for six
// weeks only, and the resource that limits the shape by minute.
type reportReadings struct {
	DiskLimits    diskLimits       `json:"disk_limits"`
	DiskAtTenfold *diskAtTenfold   `json:"disk_at_tenfold,omitempty"`
	Series        []readingSeries  `json:"series"`
	Limiting      []limitingMinute `json:"limiting"`
}

// readingSeries is one reading's points by minute, each at the end of its minute for a Cloud
// Monitoring series, at its read for a pg_stat_activity sample and at the start of its minute for
// the request lines' search answers.
type readingSeries struct {
	ID     string               `json:"id"`
	Unit   string               `json:"unit"`
	Source string               `json:"source"`
	Points []cloudsqlGaugePoint `json:"points"`
}

// reportReadingsOf is in's readings for the report, nil for a run that holds none of them.
func reportReadingsOf(in judgeInput) *reportReadings {
	r := &reportReadings{DiskLimits: in.DiskLimits, DiskAtTenfold: diskAtTenfoldOf(in.DatabaseBytes, in.ProjectionBytes, in.DiskType),
		Series: readingsSeriesOf(in), Limiting: limitingMinutesOf(in)}
	if r.DiskLimits == (diskLimits{}) && r.DiskAtTenfold == nil && len(r.Series) == 0 && len(r.Limiting) == 0 {
		return nil
	}
	return r
}

// readingsSeriesOf is each reading's 1-minute series in: the database's CPU and memory, the disk's
// reads and writes a second, the memory's components, the data cache's use and hit ratio, the
// active backends and those waiting by wait-event type, and the search answers, their p95, the
// share marked degraded and those without a warm meaning graph; a reading with no point has none.
func readingsSeriesOf(in judgeInput) []readingSeries {
	out := []readingSeries{}
	add := func(id, unit, source string, points []cloudsqlGaugePoint) {
		if len(points) > 0 {
			out = append(out, readingSeries{ID: id, Unit: unit, Source: source, Points: points})
		}
	}
	if c := in.CPU; c != nil {
		var cpu, memory []cloudsqlGaugePoint
		for _, p := range c.Points {
			cpu = append(cpu, cloudsqlGaugePoint{At: p.At, Value: p.Utilization})
		}
		for _, p := range c.MemoryPoints {
			memory = append(memory, cloudsqlGaugePoint{At: p.At, Value: p.Bytes})
		}
		add("db.cpu.utilization", unitRatio, c.Metric, cpu)
		add("db.memory.total_usage", unitBytes, c.MemoryMetric, memory)
	}
	if f := in.CloudSQLIO; f != nil {
		perSecond := func(r cloudsqlRate) []cloudsqlGaugePoint {
			var points []cloudsqlGaugePoint
			for _, p := range r.Points {
				points = append(points, cloudsqlGaugePoint{At: p.At, Value: p.Delta / cloudsqlAlignment.Seconds()})
			}
			return points
		}
		add(measureDiskReadIOPS, unitReadsPerSecond, f.ReadOps.Metric, perSecond(f.ReadOps))
		add(measureDiskReadBytes, unitBytesPerSecond, f.ReadBytes.Metric, perSecond(f.ReadBytes))
		add(measureDiskWriteIOPS, unitWritesPerSecond, f.WriteOps.Metric, perSecond(f.WriteOps))
		add(measureDiskWriteBytes, unitBytesPerSecond, f.WriteBytes.Metric, perSecond(f.WriteBytes))
		for _, c := range f.MemoryComponents.Components {
			add(measureMemoryComponents+"."+strings.ToLower(c.Component), unitPercent, f.MemoryComponents.Metric, c.Points)
		}
		add("db.data_cache.bytes_used", unitBytes, f.DataCache.BytesUsedMetric, f.DataCache.BytesUsedPoints)
		add(measureDataCacheHitRatio, unitRatio, f.DataCache.HitsMetric+" over it and "+f.DataCache.MissesMetric, f.DataCache.HitRatioPoints)
	}
	if a := in.Activity; a != nil {
		kinds := map[string]bool{}
		var active []cloudsqlGaugePoint
		for _, s := range a.Samples {
			active = append(active, cloudsqlGaugePoint{At: s.At, Value: float64(s.Active)})
			for kind := range s.Waiting {
				kinds[kind] = true
			}
		}
		add("db.backends.active", unitCount, "pg_stat_activity", active)
		for _, kind := range sortedKeys(kinds) {
			var waiting []cloudsqlGaugePoint
			for _, s := range a.Samples {
				waiting = append(waiting, cloudsqlGaugePoint{At: s.At, Value: float64(s.Waiting[kind])})
			}
			add("db.backends.waiting."+kind, unitCount, "pg_stat_activity", waiting)
		}
	}
	var answers, p95, degraded, cold []cloudsqlGaugePoint
	for _, m := range in.SearchMinutes {
		answers = append(answers, cloudsqlGaugePoint{At: m.Minute, Value: float64(m.Answers)})
		if m.P95S != nil {
			p95 = append(p95, cloudsqlGaugePoint{At: m.Minute, Value: *m.P95S})
		}
		degraded = append(degraded, cloudsqlGaugePoint{At: m.Minute, Value: float64(m.Degraded) / float64(m.Answers)})
		cold = append(cold, cloudsqlGaugePoint{At: m.Minute, Value: float64(m.ColdGraph)})
	}
	const lines = "the Dispatch pods' request lines"
	add("search.answers", unitCount, lines, answers)
	add("search.p95", unitSeconds, lines, p95)
	add(measureSearchDegraded, unitRatio, lines, degraded)
	add("search.cold_graph", unitCount, lines, cold)
	return out
}

// renderReadingsMarkdown appends the disk at ten times, the resource that limits the shape by
// minute and the ids of the readings' series; nothing for a report with no readings.
func renderReadingsMarkdown(b *strings.Builder, r *reportReadings) {
	if r == nil {
		return
	}
	if d := r.DiskAtTenfold; d != nil {
		fmt.Fprintf(b, "\n## The disk at ten times\n\n%d GiB of %s, the %s's bytes with 30%% free.\n", d.GiB, cmp.Or(d.DiskType, "a type the step does not name"), d.Larger)
	}
	if len(r.Limiting) > 0 {
		fmt.Fprint(b, "\n## The resource that limits the shape, by minute\n\n")
		fmt.Fprintln(b, "| minute | CPU | disk's share of its limit | active backends | waiting | limiting |")
		fmt.Fprintln(b, "| --- | --- | --- | --- | --- | --- |")
		shown := func(p *float64) string {
			if p == nil {
				return "—"
			}
			return fmt.Sprintf("%.3f", *p)
		}
		for _, m := range r.Limiting {
			active, waiting := "—", ""
			if m.Active != nil {
				active = fmt.Sprint(*m.Active)
			}
			for _, kind := range sortedKeys(m.Waiting) {
				waiting += fmt.Sprintf("%s %d ", kind, m.Waiting[kind])
			}
			disk := shown(m.DiskShare)
			if m.DiskShareOf != "" {
				disk += " (" + m.DiskShareOf + ")"
			}
			fmt.Fprintf(b, "| %s | %s | %s | %s | %s | %s |\n", m.Minute.UTC().Format(time.RFC3339), shown(m.CPU), disk, active,
				cmp.Or(strings.TrimSpace(waiting), "—"), cmp.Or(m.Limiting, "—"))
		}
	}
	if len(r.Series) > 0 {
		ids := make([]string, 0, len(r.Series))
		for _, s := range r.Series {
			ids = append(ids, s.ID)
		}
		fmt.Fprintf(b, "\nreport.json's readings.series holds each reading's 1-minute series: %s.\n", strings.Join(ids, ", "))
	}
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
	return []measure{searchColdGraphMeasure(in.Void), graphNotWalkableMeasure(in.MeaningGraphs, in.MeaningGraphsUnmeasured)}
}

// searchColdGraphMeasure is void.search.cold_graph, the window's search answers marked
// meaning_partial for a missing or cold meaning graph, at most 0; unmeasured, naming why, where the
// run has no reading of its search answers, none in the window, or none whose line carries the mark.
func searchColdGraphMeasure(v *voidReadings) measure {
	s, reason := searchMarkedOf(v)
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
	m.Reason = fmt.Sprintf("%d of the window's %d search answers marked %s=%s with %s %s; %d of them carry %s", cold, s.Answers,
		searchDegradedField, searchDegradedMeaningPartial, searchMeaningPartialField, strings.Join(searchColdGraphCauses, " or "), s.Marked, searchDegradedField)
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

// searchAnsweredOf is searchDegradedOf's reading where the window holds a search answer, or nil
// with why not.
func searchAnsweredOf(v *voidReadings) (*searchDegradedReading, string) {
	s, reason := searchDegradedOf(v)
	switch {
	case s == nil:
		return nil, reason
	case s.Answers == 0:
		return nil, "no search answer in the measured window"
	}
	return s, ""
}

// searchMarkedOf is searchAnsweredOf's reading where a search answer's line carries the degraded
// mark, or nil with why not: a window whose lines carry no mark, not even an empty one, is of a
// build that writes none, whose answers without a warm meaning graph no reading could tell.
func searchMarkedOf(v *voidReadings) (*searchDegradedReading, string) {
	s, reason := searchAnsweredOf(v)
	switch {
	case s == nil:
		return nil, reason
	case s.Marked == 0:
		return nil, fmt.Sprintf("none of the window's %d search answers' request lines carries %s, not even empty: the run's build writes no degraded mark, "+
			"so an answer without a warm meaning graph cannot be told from the others", s.Answers, searchDegradedField)
	}
	return s, ""
}

// graphNotWalkableMeasure is void.search.graph_not_walkable, the edges of the window at which
// graph-walkable read a meaning graph not walkable that is large by its kinds' bounds and
// comparisons, at most 0: it fails naming each such graph and its edge, and where no edge read one
// it is unmeasured, naming why, while either edge is missing, unmeasured or holds a kind with no
// bound, or with notRead, the step's own why, where the run read no meaning graph.
func graphNotWalkableMeasure(g *judgeMeaningGraphs, notRead string) measure {
	unmeasured := func(reason string) measure {
		return measure{ID: measureVoidGraphNotWalkable, Unit: unitCount, Limit: new(voidNotWalkableEdges), Comparison: compareAtMost,
			State: measureUnmeasured, Reason: reason}
	}
	switch {
	case g == nil && notRead != "":
		return unmeasured("the run read no meaning graph: " + notRead)
	case g == nil:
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
		default:
			cold, unbounded := e.reading.coldLarge()
			if len(cold) > 0 {
				notWalkable = append(notWalkable, fmt.Sprintf("at the window's %s, %s", e.name, strings.Join(cold, ", ")))
			}
			if len(unbounded) > 0 {
				unread = append(unread, "the reading at the window's "+e.name+" gives no bound for "+strings.Join(unbounded, ", "))
			}
		}
	}
	if len(notWalkable) == 0 && len(unread) > 0 {
		return unmeasured(strings.Join(unread, "; "))
	}
	m := atMostMeasure(measureVoidGraphNotWalkable, float64(len(notWalkable)), voidNotWalkableEdges, unitCount)
	m.Gated = false
	m.Reason = "every meaning graph above its kinds' bounds walkable at the window's start and end"
	if len(notWalkable) > 0 {
		m.Reason = "large meaning graphs not walkable " + strings.Join(append(notWalkable, unread...), "; ")
	}
	return m
}

// measureSearchDegraded is the share of the window's search answers marked degraded; each class's
// share is its id and the class, and each meaning_partial cause's its id, the reason and the cause.
const measureSearchDegraded = "search.degraded"

// searchShareOf is the ungated share n of answers, with that count over them as its basis.
func searchShareOf(id string, n, answers int) measure {
	m := diagnostic(id, float64(n)/float64(answers), unitRatio)
	m.Basis = &measureBasis{AtOrBelow: int64(n), Total: int64(answers)}
	return m
}

// searchDegradedMeasures are search.degraded, the share of the measured window's search answers
// that are 2xx answers degraded (degradedClass), search.degraded.<class>, each of the four
// classes' share, and search.degraded.meaning_partial.<cause>, each named cause's share; each
// ungated with its count over the answers, every status, as its basis. A window whose lines carry
// no search_degraded is read by search_shape and search_fallback, which show no other, and says
// so. With no answer in the window the share is unmeasured, never 0, and no class has a line.
func searchDegradedMeasures(v *voidReadings) []measure {
	s, reason := searchAnsweredOf(v)
	if s == nil {
		return []measure{unmeasuredDiagnostic(measureSearchDegraded, unitRatio, reason)}
	}
	degraded := 0
	for _, n := range s.ByClass {
		degraded += n
	}
	all := searchShareOf(measureSearchDegraded, degraded, s.Answers)
	all.Reason = fmt.Sprintf("%d of the window's %d search answers, every status, are 2xx answers degraded%s", degraded, s.Answers, searchUnmarkedNote(s))
	out := []measure{all}
	for _, class := range searchClasses {
		m := searchShareOf(measureSearchDegraded+"."+class, s.ByClass[class], s.Answers)
		m.Reason = "2xx answers whose line carries " + searchClassMarks(class)
		out = append(out, m)
	}
	for _, cause := range sortedKeys(s.MeaningPartialByCause) {
		m := searchShareOf(measureSearchDegraded+"."+searchDegradedMeaningPartial+"."+cause, s.MeaningPartialByCause[cause], s.Answers)
		m.Reason = "marked " + searchDegradedField + "=" + searchDegradedMeaningPartial + " " + searchMeaningPartialField + "=" + cause
		out = append(out, m)
	}
	return out
}

// searchUnmarkedNote says, for a window none of whose lines carries search_degraded, that its
// classes were read from today's line form, which shows no other; "" otherwise.
func searchUnmarkedNote(s *searchDegradedReading) string {
	if s.Marked > 0 {
		return ""
	}
	return fmt.Sprintf("; no line carries %s, so the classes are read from %s and %s, which show no %s", searchDegradedField, searchShapeField, searchFallbackField, searchClassOther)
}

// searchDegradedCounts are search answers marked degraded: in all, by class and, for
// meaning_partial, by cause.
type searchDegradedCounts struct {
	n                int
	byClass, byCause map[string]int
}

// searchDegradedAtInf is h with each 2xx search answer marked degraded of the routes keep accepts
// moved above every limit, into +Inf, whatever its own time, and those answers' counts; with why,
// and h as it is, where the judge input holds no reading of the search answers to take them from.
// An answer leaves each finite bucket at or above its request line's time; where the histogram put
// it in a lower bucket than its line's time gives, a bucket is held at the one below it, so the
// buckets stay cumulative.
func searchDegradedAtInf(h seriesHist, v *voidReadings, keep func(map[string]string) bool) (seriesHist, searchDegradedCounts, string) {
	s, why := searchDegradedOf(v)
	if s == nil {
		return h, searchDegradedCounts{}, why
	}
	counts := searchDegradedCounts{byClass: map[string]int{}, byCause: map[string]int{}}
	var elapsed []int64
	for _, r := range s.Routes {
		if !keep(map[string]string{"method": r.Method, "route": r.Route}) {
			continue
		}
		elapsed = append(elapsed, r.ElapsedMS...)
		for class, n := range r.ByClass {
			counts.byClass[class] += n
		}
		for cause, n := range r.ByCause {
			counts.byCause[cause] += n
		}
	}
	counts.n = len(elapsed)
	slices.Sort(elapsed)
	out := seriesHist{Count: h.Count, Sum: h.Sum, Buckets: make([]histBucket, len(h.Buckets))}
	below := 0.0
	for i, b := range h.Buckets {
		count := b.count
		if !math.IsInf(b.le, 1) {
			at := sort.Search(len(elapsed), func(j int) bool { return float64(elapsed[j])/1000 > b.le })
			count = max(count-float64(at), below)
		}
		out.Buckets[i], below = histBucket{le: b.le, count: count}, count
	}
	return out, counts, ""
}

// searchDegradedText says how many answers counts holds, by class and cause, counted above every
// limit.
func searchDegradedText(counts searchDegradedCounts) string {
	var parts []string
	for _, class := range searchClasses {
		parts = append(parts, fmt.Sprintf("%s %d", class, counts.byClass[class]))
	}
	for _, cause := range sortedKeys(counts.byCause) {
		parts = append(parts, fmt.Sprintf("%s %s %d", searchDegradedMeaningPartial, cause, counts.byCause[cause]))
	}
	return fmt.Sprintf("%d 2xx answers marked degraded counted above every limit (%s)", counts.n, strings.Join(parts, ", "))
}

// searchDegradedCountMeasures are the ungated counts beside a search line idOf names: idOf of
// degraded.<class> for each class and degraded.meaning_partial.<cause> for each cause counts holds.
func searchDegradedCountMeasures(idOf func(stat string) string, counts searchDegradedCounts) []measure {
	var out []measure
	for _, class := range searchClasses {
		out = append(out, diagnostic(idOf("degraded."+class), float64(counts.byClass[class]), unitCount))
	}
	for _, cause := range sortedKeys(counts.byCause) {
		out = append(out, diagnostic(idOf("degraded."+searchDegradedMeaningPartial+"."+cause), float64(counts.byCause[cause]), unitCount))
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
// and the search family's answers in window by their degraded marks, by route and by minute, with
// searchLines the step's search lines at any time. The Dispatch pods' logs the run followed
// (final-metrics-<pod>.log) hold the request lines as slog text, scanned across pods.
type requestLines struct {
	byFamily         map[routeFamily][]int64
	artifactsLargest *int64
	window           reportWindow
	search           searchDegradedReading
	searchLines      int
	searchByMinute   map[time.Time]*searchMinuteLines
	searchRoutes     map[string]*searchRouteDegraded
}

// searchMinuteLines are one minute's search answers: their elapsed times (ms), those marked
// degraded and those answered without a warm meaning graph.
type searchMinuteLines struct {
	elapsed             []int64
	degraded, coldGraph int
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

// addSearch counts a search line: among the answers when it is in the window, there under its
// degraded class (degradedClass) and, for meaning_partial, its cause where it names one, among its
// route's degraded answers when it is one, and in its minute of the window.
func (rl *requestLines) addSearch(line requestLine) {
	rl.searchLines++
	if line.At.Before(rl.window.From) || !line.At.Before(rl.window.To) {
		return
	}
	if rl.searchByMinute == nil {
		rl.searchByMinute = map[time.Time]*searchMinuteLines{}
		rl.searchRoutes = map[string]*searchRouteDegraded{}
	}
	minute := rl.window.From.Add(line.At.Sub(rl.window.From).Truncate(time.Minute))
	m := rl.searchByMinute[minute]
	if m == nil {
		m = &searchMinuteLines{}
		rl.searchByMinute[minute] = m
	}
	m.elapsed = append(m.elapsed, line.ElapsedMS)
	if line.coldGraph() {
		m.coldGraph++
	}
	s := &rl.search
	s.Answers++
	if line.SearchDegradedMarked {
		s.Marked++
	}
	partial := line.SearchDegraded == searchDegradedMeaningPartial && line.SearchMeaningPartial != ""
	if partial {
		if s.MeaningPartialByCause == nil {
			s.MeaningPartialByCause = map[string]int{}
		}
		s.MeaningPartialByCause[line.SearchMeaningPartial]++
	}
	class := line.degradedClass()
	if class == "" {
		return
	}
	m.degraded++
	if s.ByClass == nil {
		s.ByClass = map[string]int{}
	}
	s.ByClass[class]++
	key := line.Method + " " + line.Route
	route := rl.searchRoutes[key]
	if route == nil {
		route = &searchRouteDegraded{Method: line.Method, Route: line.Route, ByClass: map[string]int{}}
		rl.searchRoutes[key] = route
	}
	route.ElapsedMS = append(route.ElapsedMS, line.ElapsedMS)
	route.ByClass[class]++
	if partial {
		if route.ByCause == nil {
			route.ByCause = map[string]int{}
		}
		route.ByCause[line.SearchMeaningPartial]++
	}
}

// searchMinutes are the window's minutes that hold a search answer, oldest first, each with its
// answers' nearest-rank p95 and its answers marked degraded and answered without a warm meaning
// graph.
func (rl *requestLines) searchMinutes() []searchMinute {
	out := make([]searchMinute, 0, len(rl.searchByMinute))
	for _, minute := range slices.SortedFunc(maps.Keys(rl.searchByMinute), time.Time.Compare) {
		m := rl.searchByMinute[minute]
		sm := searchMinute{Minute: minute, Answers: len(m.elapsed), Degraded: m.degraded, ColdGraph: m.coldGraph}
		if p95, ok := requestLineP95Seconds(m.elapsed, 0.95); ok {
			sm.P95S = &p95
		}
		out = append(out, sm)
	}
	return out
}

// searchDegraded is the reading of the window's search answers, its routes sorted by method and
// route and each route's elapsed times ascending, unmeasured where the step holds no search line
// at all; the judge reads a window with no answer as unmeasured too (searchAnsweredOf).
func (rl *requestLines) searchDegraded() *searchDegradedReading {
	if rl.searchLines == 0 {
		return &searchDegradedReading{Unmeasured: "the step's Dispatch pod logs (final-metrics-<pod>.log) hold no request line of the search family"}
	}
	s := rl.search
	for _, key := range sortedKeys(rl.searchRoutes) {
		r := *rl.searchRoutes[key]
		slices.Sort(r.ElapsedMS)
		s.Routes = append(s.Routes, r)
	}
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
	renderReadingsMarkdown(&b, r.Readings)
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
	var limits diskLimits
	fs.Float64Var(&limits.ReadIOPS, "read-limit-iops", 0, "the read IOPS the shape's disk allows, provisioned or as Cloud SQL documents them for its disk type, size and vCPUs: each read IOPS line gives its highest minute's share of it, and the limiting resource reads the disk's share by it (with -read-limit-mibps; default: none, those shares unmeasured)")
	fs.Float64Var(&limits.ReadMiBps, "read-limit-mibps", 0, "the read throughput the shape's disk allows, in MiB/s (with -read-limit-iops)")
	fs.Float64Var(&limits.WriteIOPS, "write-limit-iops", 0, "the regional write IOPS limit of the shape's disk type and vCPUs, from Cloud SQL's storage page: a minute above it, or above -write-limit-mibps, fails "+measureVoidDiskWriteLimit+" and voids the run (with -write-limit-mibps; default: none, "+measureVoidDiskWriteLimit+" unmeasured)")
	fs.Float64Var(&limits.WriteMiBps, "write-limit-mibps", 0, "the regional write throughput limit of the shape's disk type and vCPUs, in MiB/s, for example 600 for PD-SSD at 32 to 63 vCPU (with -write-limit-iops)")
	projection := fs.Int64("projection-bytes", 0, "the projection of the database's size at ten times, in bytes, where it exists: "+measureDiskTenfoldGiB+" is the disk that holds the larger of it and the copy's size with 30% free (default: none, the copy's size alone)")
	fs.Usage = func() {
		_, _ = fmt.Fprintln(fs.Output(), "usage: loadgen judge -step <step dir> [-out <dir>] [-floors tenfold] [-named-changes <file> [-repo <dir>]] [-read-limit-iops <n> -read-limit-mibps <n>] [-write-limit-iops <n> -write-limit-mibps <n>] [-projection-bytes <n>]")
		_, _ = fmt.Fprintln(fs.Output(), "       loadgen judge -step <dir> -job <name> -namespace <ns> -project <p> -run <id> [-instance <name>] -from <t> -to <t> [-floors tenfold] [-named-changes <file> [-repo <dir>]] [the disk's limits and -projection-bytes as above]")
		_, _ = fmt.Fprintln(fs.Output(), "Reads the run's series, the database's CPU (the pod's "+podCPUFileName+", else "+cloudsqlCPUFileName+") and the probe report")
		_, _ = fmt.Fprintln(fs.Output(), "from the step and writes report.json and REPORT.md; exits 0 all pass, 1 naming each fail, 2 naming each")
		_, _ = fmt.Fprintln(fs.Output(), "unmeasured, 3 for an input it could not read or write and 4 for a flag it refused, having judged nothing.")
		_, _ = fmt.Fprintln(fs.Output(), "With -job it first reads the Job's files from its log (Cloud Logging), and for a step with no")
		_, _ = fmt.Fprintln(fs.Output(), podCPUFileName+" the Cloud SQL instance's CPU into "+cloudsqlCPUFileName+", and its disk reads and writes, memory's components")
		_, _ = fmt.Fprintln(fs.Output(), "and data cache into "+cloudsqlIOFileName+" (Cloud Monitoring); the report gives these and pg_stat_io's reads ungated,")
		_, _ = fmt.Fprintln(fs.Output(), "each unmeasured with its reason where the run has no reading, such as an instance with no data cache:")
		_, _ = fmt.Fprintln(fs.Output(), "each disk rate ("+measureDiskReadIOPS+", "+measureDiskReadBytes+", "+measureDiskWriteIOPS+", "+measureDiskWriteBytes+") by its")
		_, _ = fmt.Fprintln(fs.Output(), ".mean, .p95_1m (of its minutes), .max_1m and .max_1m_of_limit (the highest minute over the flag's limit);")
		_, _ = fmt.Fprintln(fs.Output(), "pg_stat_io's relation reads ("+measureDBIORelationReadMean+", the mean read latency); the search route's statements'")
		_, _ = fmt.Fprintln(fs.Output(), "time a block read ("+measureSearchReadMean+", pg-statements -search-statements); the hot set's share of the memory")
		_, _ = fmt.Fprintln(fs.Output(), "and of shared_buffers; "+measureMemoryComponents+".<component>.mean and .max_1m; the disk at ten times ("+measureDiskCopyBytes+",")
		_, _ = fmt.Fprintln(fs.Output(), measureDiskProjectionBytes+", "+measureDiskTenfoldGiB+", the step's instance.json naming its disk type); the resource that")
		_, _ = fmt.Fprintln(fs.Output(), "limits the shape ("+measureLimitingCPUMinutes+", "+measureLimitingDiskMinutes+", "+measureBackendsActiveMax+" and")
		_, _ = fmt.Fprintln(fs.Output(), "db.backends.waiting.<wait_event_type>.max_1m, from pg-statements' activity); run.extension.<name>, each extension and")
		_, _ = fmt.Fprintln(fs.Output(), "its version; "+measureRunNamedChanges+"; and "+measureSearchFound+", the replay's 2xx search answers that list at least one item.")
		_, _ = fmt.Fprintln(fs.Output(), "report.json's readings holds the disk's limits, the disk at ten times, each reading's 1-minute series and the")
		_, _ = fmt.Fprintln(fs.Output(), "resource that limits the shape by minute (the CPU's share, the disk's highest share of its limits, the active")
		_, _ = fmt.Fprintln(fs.Output(), "backends by wait-event type and the larger share). "+measureVoidDiskWriteLimit+", ungated, counts the minutes whose write IOPS")
		_, _ = fmt.Fprintln(fs.Output(), "or throughput passed the regional write limit, at most 0 or the run is void, unmeasured without that limit.")
		_, _ = fmt.Fprintln(fs.Output(), "From judge-input's reading of the search family's request lines in the measured window, each search line's p95 and")
		_, _ = fmt.Fprintln(fs.Output(), "p99 (the family's and each search route's) count each 2xx answer marked degraded above every limit, whatever its")
		_, _ = fmt.Fprintln(fs.Output(), "own time, and are unmeasured without that reading; beside each line its <line>.degraded.<class> and")
		_, _ = fmt.Fprintln(fs.Output(), "<line>.degraded."+searchDegradedMeaningPartial+".<cause> counts are given ungated. It reports, ungated, "+measureSearchDegraded+", the share")
		_, _ = fmt.Fprintln(fs.Output(), "of the answers that are 2xx answers degraded, "+measureSearchDegraded+".<class>, each of "+strings.Join(searchClasses, ", ")+"'s")
		_, _ = fmt.Fprintln(fs.Output(), "share, read from "+searchDegradedField+" where a line carries it and else from "+searchShapeField+" and "+searchFallbackField+", and")
		_, _ = fmt.Fprintln(fs.Output(), measureSearchDegraded+"."+searchDegradedMeaningPartial+".<cause>, each "+searchMeaningPartialField+" cause's, unmeasured with no answer in the window;")
		_, _ = fmt.Fprintln(fs.Output(), "and "+measureVoidSearchColdGraph+", the answers marked "+searchDegradedMeaningPartial+" for a missing or cold meaning graph")
		_, _ = fmt.Fprintln(fs.Output(), "("+strings.Join(searchColdGraphCauses, ", ")+"), at most 0 or the run is void, unmeasured, never 0, where the window holds no search")
		_, _ = fmt.Fprintln(fs.Output(), "answer or none whose line carries "+searchDegradedField+", since such a build writes no mark. "+measureVoidGraphNotWalkable+", from pg-statements.json's")
		_, _ = fmt.Fprintln(fs.Output(), "meaning_graphs (graph-walkable's reading at each edge of the window), passes where both edges read every")
		_, _ = fmt.Fprintln(fs.Output(), "meaning graph walkable that is large by its kinds' bounds and comparisons, fails naming each such graph not")
		_, _ = fmt.Fprintln(fs.Output(), "walkable and its edge, and is unmeasured, naming why, where an edge is missing, unmeasured or holds a kind")
		_, _ = fmt.Fprintln(fs.Output(), "with no bound. For a judge input of judge-input -base-build it writes neither search void line, "+measureRunBaseBuild)
		_, _ = fmt.Fprintln(fs.Output(), "in their place, ungated ("+baseBuildNote+"), and holds its degraded answers to the same rule as any run's.")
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
	case (limits.ReadIOPS > 0) != (limits.ReadMiBps > 0) || limits.ReadIOPS < 0 || limits.ReadMiBps < 0:
		return usage(fmt.Errorf("-read-limit-iops %g and -read-limit-mibps %g go together, each above 0: the shape's disk's read limit", limits.ReadIOPS, limits.ReadMiBps))
	case (limits.WriteIOPS > 0) != (limits.WriteMiBps > 0) || limits.WriteIOPS < 0 || limits.WriteMiBps < 0:
		return usage(fmt.Errorf("-write-limit-iops %g and -write-limit-mibps %g go together, each above 0: the shape's regional write limit", limits.WriteIOPS, limits.WriteMiBps))
	case *projection < 0:
		return usage(fmt.Errorf("-projection-bytes must not be below 0, not %d", *projection))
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
	in.Floors, in.DiskLimits, in.ProjectionBytes = *floors, limits, *projection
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
		if err := writeDiskOpsIntoJudgeInput(*step, cio.ReadOps.Total, cio.WriteOps.Total); err != nil {
			return err
		}
		in.DiskReadOps, in.DiskWriteOps = &cio.ReadOps.Total, &cio.WriteOps.Total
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
		Sizing: sizingOf(in, measures), Readings: reportReadingsOf(in)}
}

// cloudsqlDiskReadOpsMetric and cloudsqlDiskWriteOpsMetric are Cloud Monitoring's delta counts of
// the instance's disk read and write operations. judge -job sums each over the window for R3's
// disk-operations diagnostic (the plan, P-195 item 1: "CPU, disk operations, lock waits").
const (
	cloudsqlDiskReadOpsMetric  = "cloudsql.googleapis.com/database/disk/read_ops_count"
	cloudsqlDiskWriteOpsMetric = "cloudsql.googleapis.com/database/disk/write_ops_count"
)

// writeDiskOpsIntoJudgeInput writes readOps and writeOps, cloudsql-io.json's sums of the instance's
// disk read and write operations over the window, into judge-input.json's disk_read_ops and
// disk_write_ops which the judge's db.disk.read_ops and db.disk.write_ops diagnostics read. It
// runs before the judge judges.
func writeDiskOpsIntoJudgeInput(step string, readOps, writeOps float64) error {
	path := filepath.Join(step, judgeInputFile)
	b, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("the run's judge input: %w", err)
	}
	var j judgeInputJSON
	if err := json.Unmarshal(b, &j); err != nil {
		return fmt.Errorf("%s is not %s: %w", path, judgeInputFile, err)
	}
	j.DiskReadOps, j.DiskWriteOps = &readOps, &writeOps
	return writeIndentedJSON(path, j)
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
	// absent where the step holds none; MeaningGraphsUnmeasured is why a run read no meaning graph,
	// from the step's meaning-graphs.json.
	IO                      *pgIOWindow         `json:"io,omitempty"`
	HotSet                  *pgHotSet           `json:"hot_set,omitempty"`
	MeaningGraphs           *judgeMeaningGraphs `json:"meaning_graphs,omitempty"`
	MeaningGraphsUnmeasured string              `json:"meaning_graphs_unmeasured,omitempty"`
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
	// DatabaseBytes, SharedBuffersBytes, Extensions, Activity and SearchStatements are
	// pg-statements.json's, each absent where the step holds none.
	DatabaseBytes      *int64              `json:"database_bytes,omitempty"`
	SharedBuffersBytes *int64              `json:"shared_buffers_bytes,omitempty"`
	Extensions         []pgExtension       `json:"extensions,omitempty"`
	Activity           *pgActivityWindow   `json:"activity,omitempty"`
	SearchStatements   *pgSearchStatements `json:"search_statements,omitempty"`
	// SearchMinutes are the measured window's minutes of search answers from the Dispatch pods'
	// request lines, and SearchFound the replay's search answers that found an item (summary.json's
	// mix); each absent where the step holds none.
	SearchMinutes []searchMinute      `json:"search_minutes,omitempty"`
	SearchFound   *searchFoundReading `json:"search_found,omitempty"`
}

// readJudgeInput reads judge-input.json and the database's CPU from step into a judgeInput: the
// Postgres pod's db-cpu.json where the step holds it, else cloudsql-cpu.json; the Cloud SQL
// instance's reads, cloudsql-io.json, and the shape's disk type from the scratch tool's
// instance.json, each where the step holds it.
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
		Window:                  j.Window,
		Families:                j.Families,
		RouteDaily:              j.RouteDaily,
		ShortEntries:            j.ShortEntries,
		CPUMinutesExpected:      j.CPUMinutesExpected,
		Restarts:                j.Restarts,
		Probe:                   j.Probe,
		Unwritten:               j.Unwritten,
		Effects:                 j.Effects,
		Statements:              j.Statements,
		StatementsPartial:       j.StatementsPartial,
		OutboxOldestUnsentMax:   j.OutboxOldestUnsentMax,
		OutboxBeforeWindow:      j.OutboxBeforeWindow,
		OutboxBeforeWindowMax:   j.OutboxBeforeWindowMax,
		LockWaits:               j.LockWaits,
		DiskReadOps:             j.DiskReadOps,
		DiskWriteOps:            j.DiskWriteOps,
		Entries:                 j.Entries,
		IO:                      j.IO,
		HotSet:                  j.HotSet,
		MeaningGraphs:           j.MeaningGraphs,
		MeaningGraphsUnmeasured: j.MeaningGraphsUnmeasured,
		Void:                    j.Void,
		BaseBuild:               j.BaseBuild,
		Fleet:                   j.Fleet,
		RequestLineP95:          j.RequestLineP95,
		GitHubFake:              j.GitHubFake,
		Measured:                j.Run.Window,
		ResultsMix:              j.ResultsMix,
		DeployMix:               j.DeployMix,
		DeployLock:              j.DeployLock,
		Copy:                    j.Copy,
		Merges:                  j.Merges,
		Load:                    j.Load,
		ArtifactsLargestBytes:   j.ArtifactsLargestBytes,
		Layout:                  j.Layout,
		Background:              j.Background,
		Rollout:                 j.Rollout,
		Minutes:                 j.Minutes,
		StandIns:                j.StandIns,
		Sizing:                  j.Sizing,
		HubStore:                j.HubStore,
		DatabaseBytes:           j.DatabaseBytes,
		SharedBuffersBytes:      j.SharedBuffersBytes,
		Extensions:              j.Extensions,
		Activity:                j.Activity,
		SearchStatements:        j.SearchStatements,
		SearchMinutes:           j.SearchMinutes,
		SearchFound:             j.SearchFound,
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
	instance, found, err := readStepFile[struct {
		DataDiskType string `json:"dataDiskType"`
	}](filepath.Join(step, shapeInstanceFile), "instance line", "the scratch tool's instance line", true)
	if err != nil {
		return judgeInput{}, reportRun{}, err
	}
	if found {
		in.DiskType = instance.DataDiskType
	}
	related, found, err := readStepFile[relatedChecks](filepath.Join(step, relatedChecksFile), "related checks", "a related-checks file", true)
	if err != nil {
		return judgeInput{}, reportRun{}, err
	}
	if found {
		in.RelatedChecks = &related
	}
	return in, j.Run, nil
}
