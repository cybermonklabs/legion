package main

import (
	"bufio"
	"cmp"
	"encoding/json"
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
)

const (
	httpDurationMetric            = accesslog.RequestDurationMetric
	poolAcquireMetric             = store.PoolAcquireMetric
	liveDeliveryMetric            = events.LiveDeliveryMetric
	liveDeliveryBeforeStartMetric = events.LiveDeliveryBeforeStartMetric
)

const routeDailyJudged = 1000

const (
	errorShareLimitFamily = 1.0 / 1000
	errorShareLimitGlobal = 1.0 / 2000
)

const liveDeliveryLimit = 1.0

const (
	cpuP95Limit = 0.65
	cpuMaxLimit = 0.85
)

type judgeInput struct {
	Window                  windowSeries
	Families                []routeClass
	RouteDaily              map[string]int64
	PlannedRoutes           []string
	RouteChanged            []string
	ShortEntries            []shortEntry
	CPU                     *cloudsqlCPUFile
	CPUFile                 string
	CPUMinutesExpected      int
	Restarts                *podRestarts
	Probe                   []measure
	Unwritten               []measure
	Effects                 []measure
	Statements              []rankedStatement
	StatementsPartial       bool
	OutboxOldestUnsentMax   *float64
	OutboxBeforeWindow      int
	OutboxBeforeWindowMax   *float64
	LockWaits               *int
	DiskReadOps             *float64
	DiskWriteOps            *float64
	Entries                 []replayEntryCounts
	EntryCodes              map[string]codeTally
	RouteCalls              []runRouteCalls
	Explained               explainedRoutes
	SendingSessions         *sendingSessionsReading
	SessionLimits           sessionLimits
	AcceptCopyAge           *acceptedCopyAge
	RequestLineP95          map[routeFamily]float64
	SearchCosts             *searchCostsReading
	IO                      *pgIOWindow
	HotSet                  *pgHotSet
	MeaningGraphs           *judgeMeaningGraphs
	MeaningGraphsUnmeasured string
	CloudSQLIO              *cloudsqlIOFile
	Void                    *voidReadings
	SQLProxies              []sqlProxyReading
	ListenerCPU             map[string]cgroupRole
	BaseBuild               bool
	Fleet                   *reportFleet
	GitHubFake              *githubFakeWindow
	ResultsGitHub           *resultsGitHubSplit
	Measured                reportWindow
	ResultsMix              bool
	DeployMix               bool
	DeployLock              *deployLockReading
	Copy                    *copyFacts
	Merges                  *mergesRecord
	Load                    *loadFacts
	Plan                    *mixPlanFile
	SessionTraffic          *sessionTrafficRecord
	Floors                  string
	ArtifactsLargestBytes   *int64
	Layout                  *stepLayout
	Background              reportBackground
	Rollout                 *stepRollout
	Minutes                 []minuteFailures
	StandIns                *stepStandIns
	MixDay                  *reportWindow
	DisturbedPods           *reportDisturbedPods
	FixedCalculation        *reportFixedCalculation
	Sizing                  *sizingReadings
	FixturePreparation      *fixturePreparation
	HubStore                *hubStoreRecord
	AttributionPasses       *attributionPassesRecord
	BusStream               *busStreamReading
	CILane                  *ciLaneRecord
	NamedChanges            []heldChange
	Closes                  *mixCloseRecord
	DatabaseBytes           *int64
	SharedBuffersBytes      *int64
	Extensions              []pgExtension
	Activity                *pgActivityWindow
	SearchStatements        *pgSearchStatements
	SearchMinutes           []searchMinute
	RequestLines            []requestLineCount
	RequestLinesUnread      string
	SearchFound             *searchFoundReading
	SearchSlots             *searchSlotReadings
	SearchLists             *searchListsReading
	DiskLimits              diskLimits
	ProjectionBytes         int64
	DiskType                string
	RelatedChecks           *relatedChecks
	QueueCount              *pgQueueCount
	QueueCountStatements    []rankedStatement
	RecountStatements       *recountStatements
	BlocksRead              *pgBlocksRead
	Writes                  *pgWritesWindow
	StatementsWindowS       float64
	LiveDeliveries          *liveDeliveries
	Schedule                *mixScheduleRecord
	NeighbourSchedule       *neighbourFile
}

const rumDisabled = "503 RUM_DISABLED"

var rumForward = mountedRoute{Method: "POST", Pattern: "/api/v2/rum/forward"}

type replayEntryCounts struct {
	Entry       string            `json:"entry"`
	Method      string            `json:"method,omitempty"`
	Route       string            `json:"route,omitempty"`
	Offered     int64             `json:"offered"`
	Sent        int64             `json:"sent"`
	Answered    int64             `json:"answered"`
	Dropped     int64             `json:"dropped"`
	RUMDisabled int64             `json:"rum_disabled,omitempty"`
	OneProject  *replayOneProject `json:"one_project,omitempty"`
}

type replayOneProject struct {
	Project   string         `json:"project"`
	LatencyMs stat           `json:"latency_ms"`
	Codes     map[string]int `json:"codes,omitempty"`
}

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

func runJudgeMeasures(in judgeInput) []measure {
	var measures []measure
	unmeasured := func(id, unit string, limit float64, reason string) measure {
		l := limit
		return measure{ID: id, Unit: unit, Limit: &l, Comparison: compareAtMost, Gated: true, State: measureUnmeasured, Reason: reason}
	}
	answered := in.withoutRUMDisabled()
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
		if h.Count == 0 && !in.plans(keep) {
			return ungated([]measure{unmeasured(idOf("p95"), unitSeconds, p95Limit, noPlannedRequest), unmeasured(idOf("p99"), unitSeconds, p99Limit, noPlannedRequest),
				unmeasured(idOf("5xx_rate"), unitRatio, errorShareLimitFamily, noPlannedRequest)})
		}
		fives := in.errorShareWithoutRUMDisabled(idOf("5xx_rate"), answered, keep, errorShareLimitFamily)
		if !search {
			return []measure{percentileMeasure(idOf("p95"), h, 0.95, p95Limit), percentileMeasure(idOf("p99"), h, 0.99, p99Limit), fives}
		}
		atInf, counts, why := searchDegradedAtInf(h, in.Void, keep)
		missing, uncounted := in.missingLines(keep)
		why = cmp.Or(why, uncounted)
		if why != "" && h.Count > 0 {
			why = "the search answers marked degraded cannot be counted above every limit: " + why
			return []measure{unmeasured(idOf("p95"), unitSeconds, p95Limit, why), unmeasured(idOf("p99"), unitSeconds, p99Limit, why), fives}
		}
		out := []measure{percentileMeasure(idOf("p95"), atInf, 0.95, p95Limit), percentileMeasure(idOf("p99"), atInf, 0.99, p99Limit)}
		if why != "" {
			return append(out, fives)
		}
		for i, quantile := range []float64{0.95, 0.99} {
			if out[i].State != measureUnmeasured {
				out[i].Reason = searchDegradedText(counts)
			}
			out[i] = missing.slowerThanTheLimit(out[i], quantile)
		}
		return append(append(out, fives), searchDegradedCountMeasures(idOf, counts)...)
	}

	for _, class := range in.Families {
		p95Limit, p99Limit := percentileLimitsFor(class.Family, class.Kind)
		idOf := func(stat string) string { return fmt.Sprintf(measureFamilyIDFormat, class.Family, class.Kind, stat) }
		measures = append(measures, requestMeasures(idOf, keepClass(class), class.Family == familySearch, p95Limit, p99Limit)...)
	}

	for _, route := range in.judgedRoutes() {
		method, pattern, _ := strings.Cut(route, " ")
		if isArtifactsRoute(method, pattern) {
			continue
		}
		class := classifyRoute(method, pattern)
		p95Limit, p99Limit := percentileLimitsFor(class.Family, class.Kind)
		idOf := func(stat string) string { return fmt.Sprintf(measureRouteIDFormat, method, pattern, stat) }
		measures = append(measures, requestMeasures(idOf, keepRoute(method, pattern), class.Family == familySearch, p95Limit, p99Limit)...)
	}

	measures = append(measures, unmeasuredWhere(resultsMeasures(in), in.shortOf(keepResults))...)
	if in.GitHubFake != nil {
		measures = append(measures, githubBudgetMeasures(in.GitHubFake, in.Measured)...)
	}
	measures = append(measures, unmeasuredWhere(deployMeasures(in), in.shortOf(keepDeploys))...)
	measures = append(measures, hubMeasures(in)...)
	measures = append(measures, loadMeasures(in)...)
	measures = append(measures, in.closeMeasures()...)
	measures = append(measures, sessionTrafficMeasures(in)...)
	if in.Copy != nil {
		measures = append(measures, checkStateChangedMeasure(in.Copy))
	}
	measures = append(measures, artifactsRouteMeasures(in)...)

	all := func(map[string]string) bool { return true }
	switch {
	case in.Window.Unmeasured:
		measures = append(measures, unmeasured(measureErrorsAll5xx, unitRatio, errorShareLimitGlobal, in.Window.Reason))
	case in.shortOf(all) != "":
		measures = append(measures, unmeasured(measureErrorsAll5xx, unitRatio, errorShareLimitGlobal, in.shortOf(all)))
	default:
		measures = append(measures, in.errorShareWithoutRUMDisabled(measureErrorsAll5xx, answered, all, errorShareLimitGlobal))
	}

	for _, path := range events.DeliveryPaths {
		measures = append(measures, in.liveDeliveryMeasure(path))
	}
	unstamped := float64(in.Window.Unstamped)
	measures = append(measures, measure{ID: measureLiveUnstamped, Value: &unstamped, Unit: unitCount, State: measurePass})

	measures = append(measures, cpuMeasures(in.CPU, in.CPUFile, in.CPUMinutesExpected, in.Measured)...)
	measures = append(measures, queueCountStatementMeasures(in.QueueCountStatements, in.StatementsPartial)...)
	measures = append(measures, recountStatementMeasures(in.RecountStatements, in.StatementsPartial)...)
	measures = append(measures, searchListMeasures(in.SearchLists)...)

	if in.Restarts != nil {
		measures = append(measures, in.Restarts.measure())
	}
	if in.HubStore != nil {
		measures = append(measures, hubStoreMeasures(*in.HubStore)...)
	}
	measures = append(measures, attributionMeasures(in)...)
	if in.BusStream != nil {
		measures = append(measures, busStreamMeasure(*in.BusStream))
	}
	if in.CILane != nil {
		measures = append(measures, ciLaneMeasure(*in.CILane))
	}
	measures = append(measures, standInMeasures(in)...)
	measures = append(measures, prewindowMeasures(in.Background)...)

	measures = append(measures, in.Effects...)

	measures = append(measures, judgeDiagnostics(in)...)
	measures = append(measures, voidMeasures(in.Void)...)
	measures = append(measures, sqlProxyVoidMeasures(in.SQLProxies)...)
	measures = append(measures, searchVoidMeasures(in)...)
	measures = append(measures, writeLimitVoidMeasure(in.CloudSQLIO, in.DiskLimits, in.Measured))
	measures = append(measures, searchRequestLineVoidMeasures(in)...)
	measures = append(measures, serverMetricsVoidMeasure(in.Void))

	measures = append(measures, in.Probe...)
	measures = append(measures, in.Unwritten...)
	return withLighterRoutes(withLackedChanges(withStandInAnswers(measures, in), in.NamedChanges), in.comparedRoutes())
}

func (in judgeInput) judgedRoutes() []string {
	judged := map[string]bool{}
	for route, day := range in.RouteDaily {
		if day > routeDailyJudged {
			judged[route] = true
		}
	}
	for _, route := range in.RouteChanged {
		judged[route] = true
	}
	return sortedKeys(judged)
}

func keepDeliveryPath(path events.DeliveryPath) func(map[string]string) bool {
	return func(labels map[string]string) bool { return labels["path"] == string(path) }
}

type shortEntry struct {
	Entry   string `json:"entry"`
	Method  string `json:"method"`
	Route   string `json:"route"`
	Offered int64  `json:"offered"`
	Sent    int64  `json:"sent"`
}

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

const noPlannedRequest = "the mix's day holds requests of it and the hour the run replays holds none, so the replay planned none"

func (in judgeInput) plans(keep func(map[string]string) bool) bool {
	return in.PlannedRoutes == nil || slices.ContainsFunc(in.PlannedRoutes, func(planned string) bool {
		method, route, _ := strings.Cut(planned, " ")
		return keep(map[string]string{"method": method, "route": route})
	})
}

func ungated(measures []measure) []measure {
	for i := range measures {
		measures[i].Gated = false
	}
	return measures
}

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

func diagnostic(id string, value float64, unit string) measure {
	v := value
	return measure{ID: id, Value: &v, Unit: unit, State: measurePass}
}

func judgeDiagnostics(in judgeInput) []measure {
	var out []measure
	for _, p := range in.Window.ByScrape {
		m := diagnostic(measureLastScrapeAfterWindow+"."+p.Address, p.AfterS, unitSeconds)
		m.Reason = fmt.Sprintf("the process at %s (%s) logged no complete final metrics line, so its counters are those of its last scrape, %.0f s after the window's end; what it served after that, as it stopped, is not counted",
			p.Address, p.Pod, p.AfterS)
		out = append(out, m)
	}
	if !in.Window.Unmeasured {
		for _, class := range in.Families {
			h := aggregateHistogram(in.Window.Delta, httpDurationMetric, keepClass(class))
			if h.Count <= 0 {
				continue
			}
			base := fmt.Sprintf("family.%s.%s", class.Family, class.Kind)
			out = append(out, countP50Fives(base, in.Window.Delta, h, keepClass(class))...)
		}
		for _, route := range in.judgedRoutes() {
			method, pattern, _ := strings.Cut(route, " ")
			h := aggregateHistogram(in.Window.Delta, httpDurationMetric, keepRoute(method, pattern))
			if h.Count <= 0 {
				continue
			}
			out = append(out, countP50Fives(fmt.Sprintf("route.%s %s", method, pattern), in.Window.Delta, h, keepRoute(method, pattern))...)
		}
		for _, pool := range distinctLabel(in.Window.Delta, poolAcquireMetric+"_count", "pool") {
			h := aggregateHistogram(in.Window.Delta, poolAcquireMetric, func(labels map[string]string) bool { return labels["pool"] == pool })
			if p99, ok := h.interpolatedPercentile(0.99); ok {
				out = append(out, diagnostic(fmt.Sprintf("db.pool.%s.acquire_p99", pool), p99, unitSeconds))
			}
		}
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
	out = append(out, walMeasures(in.Writes, in.StatementsWindowS)...)
	out = append(out, queueCountMeasures(in.QueueCount)...)
	for _, s := range in.Statements {
		m := diagnostic(fmt.Sprintf("db.statement.%d.total_exec_time_increase", s.QueryID), s.TotalExecTimeIncrease, "ms")
		if in.StatementsPartial {
			m.Reason = statementsPartialNote
		}
		out = append(out, m, statementReadMeasure(fmt.Sprintf(measureStatementReadFormat, s.QueryID), s, in.IO))
	}
	out = append(out, searchStatementMeasures(in.SearchStatements, in.IO)...)
	out = append(out, recordMeasures(in.Extensions, in.NamedChanges)...)
	for _, e := range in.Entries {
		for _, c := range []struct {
			suffix string
			value  int64
		}{{"offered", e.Offered}, {"sent", e.Sent}, {"answered", e.Answered}, {"dropped", e.Dropped}} {
			out = append(out, diagnostic(fmt.Sprintf("replay.%s.%s", e.Entry, c.suffix), float64(c.value), unitCount))
		}
		if e.RUMDisabled > 0 {
			m := diagnostic(fmt.Sprintf("replay.%s.rum_disabled", e.Entry), float64(e.RUMDisabled), unitCount)
			m.Reason = "answers " + rumDisabled + ", which the load test's server gives because it has no RUM settings: they are answered, and count in no share or number of 5xx answers of the replay"
			out = append(out, m)
		}
		out = append(out, in.oneProjectTimes(e)...)
	}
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
	if in.RequestLinesUnread != "" {
		unread := map[routeFamily]bool{}
		for _, class := range in.Families {
			unread[class.Family] = true
		}
		for _, family := range slices.Sorted(maps.Keys(unread)) {
			out = append(out, unmeasuredDiagnostic(fmt.Sprintf(measureAgreementFormat, family), unitSeconds, in.RequestLinesUnread))
		}
	}
	out = append(out, missingLineMeasures(in)...)
	out = append(out, searchFoundMeasures(in.SearchFound)...)
	out = append(out, relatedLegMeasures(in.RelatedChecks)...)
	out = append(out, sqlProxyMeasures(in.SQLProxies)...)
	out = append(out, listenerCPUMeasures(in.ListenerCPU)...)
	for _, minute := range scheduleOverMinutes(in.Schedule, in.NeighbourSchedule) {
		m := diagnostic(fmt.Sprintf("schedule.%s.minute.%d.over", minute.Source, minute.Minute), minute.Share, unitRatio)
		m.Reason = minute.text()
		out = append(out, m)
	}
	out = append(out, searchCostMeasures(in.SearchCosts)...)
	return append(out, searchDegradedMeasures(in.Void)...)
}

func (in judgeInput) oneProjectTimes(e replayEntryCounts) []measure {
	one := e.OneProject
	if one == nil {
		return nil
	}
	class := classifyRoute(e.Method, e.Route)
	p95Limit, p99Limit := percentileLimitsFor(class.Family, class.Kind)
	idOf := func(stat string) string { return fmt.Sprintf("replay.%s.%s", e.Entry, stat) }
	times := one.LatencyMs
	out := []measure{
		diagnostic(idOf("p50"), times.P50/1000, unitSeconds),
		atMostMeasure(idOf("p95"), times.P95/1000, p95Limit, unitSeconds),
		atMostMeasure(idOf("p99"), times.P99/1000, p99Limit, unitSeconds),
	}
	line := judgeInput{ShortEntries: slices.DeleteFunc(slices.Clone(in.ShortEntries), func(s shortEntry) bool { return s.Entry != e.Entry })}
	unread := line.shortOf(func(map[string]string) bool { return true })
	if times.N == 0 {
		unread = joinReasons(unread, "the replay timed no request of this line")
	}
	for i := range out {
		out[i].Reason = joinReasons(unread, fmt.Sprintf("%d requests to the one project %s, timed at the replay", times.N, one.Project))
		if unread != "" {
			out[i].Value, out[i].State = nil, measureUnmeasured
		}
	}
	refused, codes := 0, []string{"the answers with a 4xx status, which count as answered and are timed, and are no 5xx answers"}
	for _, code := range sortedKeys(one.Codes) {
		if strings.HasPrefix(code, "4") {
			refused += one.Codes[code]
			codes = append(codes, fmt.Sprintf("%d of %s", one.Codes[code], code))
		}
	}
	m := diagnostic(idOf("refused"), float64(refused), unitCount)
	m.Reason = joinReasons(codes...)
	return append(out, m)
}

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
	measureSentBytes                 = "db.network.sent_bytes"
	measureWALBytes                  = "db.wal.bytes.mean"
	measureCheckpointsRequested      = "db.checkpoints.requested"
	measureCheckpointsTimed          = "db.checkpoints.timed"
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

const mibBytes = 1 << 20

const trackIOTimingOff = "track_io_timing was off at an edge of the window, so Postgres timed no read"

func unmeasuredDiagnostic(id, unit, reason string) measure {
	return measure{ID: id, Unit: unit, State: measureUnmeasured, Reason: reason}
}

func pgIOMeasures(io *pgIOWindow) []measure {
	if io == nil {
		return nil
	}
	all, client := io.Totals, io.ClientBackend
	reads := diagnostic(measureDBIOReads, float64(all.Reads), unitCount)
	reads.Reason = fmt.Sprintf("pg_stat_io's reads over the window of every backend; client backends %d", client.Reads)
	if all.ReadBytes != nil && all.Reads > 0 {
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

func readingsMeasures(in judgeInput) []measure {
	var out []measure
	f, l := in.CloudSQLIO, in.DiskLimits
	if f != nil {
		out = append(out, rateMeasures(measureDiskReadIOPS, unitReadsPerSecond, f.ReadOps, l.ReadIOPS, "-read-limit-iops")...)
		out = append(out, rateMeasures(measureDiskReadBytes, unitBytesPerSecond, f.ReadBytes, l.ReadMiBps*mibBytes, "-read-limit-mibps")...)
		out = append(out, rateMeasures(measureDiskWriteIOPS, unitWritesPerSecond, f.WriteOps, l.WriteIOPS, "-write-limit-iops")...)
		out = append(out, rateMeasures(measureDiskWriteBytes, unitBytesPerSecond, f.WriteBytes, l.WriteMiBps*mibBytes, "-write-limit-mibps")...)
		out = append(out, rateOnlyMeasures(measureSentBytes, unitBytesPerSecond, f.SentBytes)...)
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

func rateOnlyMeasures(base, unit string, r cloudsqlRate) []measure {
	return []measure{
		cloudsqlMeasure(base+".mean", r.PerSMean, unit, r.Metric),
		cloudsqlMeasure(base+".p95_1m", r.PerSP95, unit, r.Metric),
		cloudsqlMeasure(base+".max_1m", r.PerSMax1m, unit, r.Metric),
	}
}

func rateMeasures(base, unit string, r cloudsqlRate, limit float64, flag string) []measure {
	out := rateOnlyMeasures(base, unit, r)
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

func cloudsqlMeasure(id string, value *float64, unit, metric string) measure {
	if value == nil {
		return unmeasuredDiagnostic(id, unit, fmt.Sprintf("Cloud Monitoring holds no point of %s for the window", metric))
	}
	return diagnostic(id, *value, unit)
}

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

type diskLimits struct {
	ReadIOPS   float64 `json:"read_iops,omitempty"`
	ReadMiBps  float64 `json:"read_mibps,omitempty"`
	WriteIOPS  float64 `json:"write_iops,omitempty"`
	WriteMiBps float64 `json:"write_mibps,omitempty"`
}

const (
	measureVoidDiskWriteLimit = "void.disk.write_limit"
	voidWriteLimitMinutes     = 0.0
)

func writeLimitVoidMeasure(f *cloudsqlIOFile, l diskLimits, w reportWindow) measure {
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
	if w.From.IsZero() || !w.To.After(w.From) {
		return unmeasured("the run gives no window for the disk writes")
	}
	var missing []string
	for _, series := range []struct {
		metric string
		points []cloudsqlDeltaPoint
	}{{cloudsqlDiskWriteOpsMetric, f.WriteOps.Points}, {cloudsqlDiskWriteBytesMetric, f.WriteBytes.Points}} {
		at := make([]time.Time, len(series.points))
		for i, p := range series.points {
			at[i] = p.At
		}
		if absent := missingMonitoringMinutes(w, at); len(absent) > 0 {
			missing = append(missing, series.metric+" missing the minutes to "+strings.Join(absent, ", "))
		}
	}
	if len(missing) > 0 {
		return unmeasured(strings.Join(missing, "; "))
	}
	period := cloudsqlAlignment.Seconds()
	over := map[time.Time][]string{}
	for _, p := range f.WriteOps.Points {
		if !monitoringPointInWindow(p.At, w) {
			continue
		}
		if iops := p.Delta / period; iops > l.WriteIOPS {
			over[p.At] = append(over[p.At], fmt.Sprintf("%.0f writes/s", iops))
		}
	}
	for _, p := range f.WriteBytes.Points {
		if !monitoringPointInWindow(p.At, w) {
			continue
		}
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

const (
	measureDiskCopyBytes       = "db.disk.copy_bytes"
	measureDiskProjectionBytes = "db.disk.projection_bytes"
	measureDiskTenfoldGiB      = "db.disk.tenfold_gib"
	diskTenfoldFreeTenths      = 3
)

type diskAtTenfold struct {
	CopyBytes       *int64 `json:"copy_bytes"`
	ProjectionBytes *int64 `json:"projection_bytes"`
	Larger          string `json:"larger"`
	GiB             int64  `json:"gib"`
	DiskType        string `json:"disk_type"`
}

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

type limitingMinute struct {
	Minute      time.Time      `json:"minute"`
	CPU         *float64       `json:"cpu"`
	DiskShare   *float64       `json:"disk_share"`
	DiskShareOf string         `json:"disk_share_of,omitempty"`
	SentBytes   *float64       `json:"sent_bytes"`
	Active      *int           `json:"active"`
	Waiting     map[string]int `json:"waiting,omitempty"`
	Sending     *int           `json:"sending"`
	Limiting    string         `json:"limiting,omitempty"`
}

// limitingSentShare is how near the window's most bytes a minute sends to stand at a ceiling. Google
// publishes no limit for a Cloud SQL instance's network, so the ceiling is read from the run.
const limitingSentShare = 0.95

// sends says whether the network holds the minute: it sends about the most that any minute does, and
// more active backends wait for the client to take their bytes than run on the CPU.
func (r limitingMinute) sends(most float64) bool {
	if r.SentBytes == nil || r.Active == nil || *r.SentBytes < limitingSentShare*most {
		return false
	}
	running := *r.Active
	for _, n := range r.Waiting {
		running -= n
	}
	return *r.Sending > running
}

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
	most := 0.0
	if f := in.CloudSQLIO; f != nil {
		for _, p := range f.SentBytes.Points {
			if r := row(p.At.Add(-cloudsqlAlignment)); r != nil {
				r.SentBytes, most = new(p.Delta), max(most, p.Delta)
			}
		}
	}
	if in.Activity != nil {
		for _, s := range in.Activity.Samples {
			if r := row(s.At); r != nil {
				r.Active, r.Waiting, r.Sending = new(s.Active), s.Waiting, new(s.Sending)
			}
		}
	}
	out := make([]limitingMinute, 0, len(rows))
	for _, minute := range slices.SortedFunc(maps.Keys(rows), time.Time.Compare) {
		r := rows[minute]
		switch {
		case r.sends(most):
			r.Limiting = "network"
		case r.CPU == nil || r.DiskShare == nil:
		case *r.CPU >= *r.DiskShare:
			r.Limiting = "cpu"
		default:
			r.Limiting = "disk"
		}
		out = append(out, *r)
	}
	return out
}

const (
	measureLimitingCPUMinutes     = "db.limiting.cpu_minutes"
	measureLimitingDiskMinutes    = "db.limiting.disk_minutes"
	measureLimitingNetworkMinutes = "db.limiting.network_minutes"
	measureBackendsActiveMax      = "db.backends.active.max_1m"
	measureBackendsWaitingMax     = "db.backends.waiting.%s.max_1m"
	measureBackendsSendingMax     = "db.backends.sending.max_1m"
)

func limitingMeasures(rows []limitingMinute, activity *pgActivityWindow) []measure {
	cpu, disk, network, sampled := 0, 0, 0, 0
	for _, r := range rows {
		if r.SentBytes != nil && r.Active != nil {
			sampled++
		}
		switch r.Limiting {
		case "cpu":
			cpu++
		case "disk":
			disk++
		case "network":
			network++
		}
	}
	net := unmeasuredDiagnostic(measureLimitingNetworkMinutes, unitCount, "no minute of the window holds both the bytes the instance sent ("+cloudsqlIOFileName+") and a sample of its active backends ("+pgStatementsFileName+"'s activity)")
	if sampled > 0 {
		net = diagnostic(measureLimitingNetworkMinutes, float64(network), unitCount)
		net.Reason = fmt.Sprintf("the minutes of the %d holding both readings in which the instance sends at least %g of the window's most bytes a minute and more active backends wait to send (ClientWrite) than run on the CPU; no other resource counts such a minute", sampled, limitingSentShare)
	}
	out := []measure{net}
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
	active, sending, waiting := 0, 0, map[string]int{}
	for _, s := range activity.Samples {
		active, sending = max(active, s.Active), max(sending, s.Sending)
		for kind, n := range s.Waiting {
			waiting[kind] = max(waiting[kind], n)
		}
	}
	m := diagnostic(measureBackendsActiveMax, float64(active), unitCount)
	m.Reason = fmt.Sprintf("the most backends in state active in one of %d samples of pg_stat_activity, one every %g s", len(activity.Samples), activity.IntervalS)
	out = append(out, m, diagnostic(measureBackendsSendingMax, float64(sending), unitCount))
	for _, kind := range sortedKeys(waiting) {
		out = append(out, diagnostic(fmt.Sprintf(measureBackendsWaitingMax, kind), float64(waiting[kind]), unitCount))
	}
	return out
}

const statementsPartialNote = "partial: pg_stat_statements evicted a statement in the window (dealloc rose)"

const (
	readingQueueCount       = "db.search_items_queue.count"
	measureQueueCountMax    = readingQueueCount + ".max"
	measureQueueCountMissed = readingQueueCount + ".missed_seconds"
	measureQueueCountCalls  = readingQueueCount + ".calls"
	measureQueueCountTime   = readingQueueCount + ".total_exec_time"
)

func queueCountStatementMeasures(statements []rankedStatement, partial bool) []measure {
	reason := ""
	switch {
	case statements == nil:
		reason = "the step's pg_stat_statements reading gives no queue_count_statements, the count's statement in it"
	case len(statements) == 0:
		reason = "pg_stat_statements holds no call of " + queueCountQuery + " in the window"
	}
	if reason != "" {
		return []measure{unmeasuredDiagnostic(measureQueueCountCalls, unitCount, reason), unmeasuredDiagnostic(measureQueueCountTime, unitMilliseconds, reason)}
	}
	var calls int64
	var total float64
	for _, s := range statements {
		calls += s.CallsIncrease
		total += s.TotalExecTimeIncrease
	}
	reason = "pg_stat_statements' increase over the window of " + queueCountQuery + ", the harness's count once a second, which the CPU lines include and no line subtracts"
	if partial {
		reason += "; " + statementsPartialNote
	}
	out := []measure{diagnostic(measureQueueCountCalls, float64(calls), unitCount), diagnostic(measureQueueCountTime, total, unitMilliseconds)}
	for i := range out {
		out[i].Reason = reason
	}
	return out
}

func walMeasures(w *pgWritesWindow, windowS float64) []measure {
	if w == nil || windowS <= 0 {
		reason := pgStatementsFileName + " holds no writes of the window"
		return []measure{unmeasuredDiagnostic(measureWALBytes, unitBytesPerSecond, reason), unmeasuredDiagnostic(measureCheckpointsRequested, unitCount, reason),
			unmeasuredDiagnostic(measureCheckpointsTimed, unitCount, reason)}
	}
	wal := diagnostic(measureWALBytes, float64(w.InstanceWALBytes)/windowS, unitBytesPerSecond)
	wal.Reason = fmt.Sprintf("the %d bytes of every database of the instance over %g s", w.InstanceWALBytes, windowS)
	requested := diagnostic(measureCheckpointsRequested, float64(w.CheckpointsRequested), unitCount)
	requested.Reason = "the ones that the log's size, max_wal_size, or a command asked for before checkpoint_timeout"
	return []measure{wal, requested, diagnostic(measureCheckpointsTimed, float64(w.CheckpointsTimed), unitCount)}
}

func queueCountMeasures(q *pgQueueCount) []measure {
	both := func(reason string) []measure {
		return []measure{unmeasuredDiagnostic(measureQueueCountMax, unitCount, reason), unmeasuredDiagnostic(measureQueueCountMissed, unitCount, reason)}
	}
	switch {
	case q == nil:
		return both("lost: " + judgeInputFile + " holds no queue_count")
	case q.Lost != "":
		return both("lost: " + q.Lost)
	case q.TableMissing:
		return both("the database holds no " + queueCountTable + ", so there was no queue to count")
	}
	missed := diagnostic(measureQueueCountMissed, float64(len(q.Missed)), unitCount)
	missed.Reason = "the seconds that came while the count before had not ended, so no count started"
	if len(q.Seconds) == 0 {
		return []measure{unmeasuredDiagnostic(measureQueueCountMax, unitCount, fmt.Sprintf("lost: the count of %s ended for no second (%d failed)", queueCountTable, q.Failures)), missed}
	}
	largest := slices.MaxFunc(q.Seconds, func(a, b queueCountSecond) int { return cmp.Compare(a.Count, b.Count) })
	m := diagnostic(measureQueueCountMax, float64(largest.Count), unitCount)
	m.Reason = fmt.Sprintf("the largest of %d counts of %s, one a second, at %s; %d failed", len(q.Seconds), queueCountTable, largest.At.UTC().Format(time.RFC3339), q.Failures)
	return []measure{m, missed}
}

const (
	measureRunExtensionFormat = "run.extension.%s"
	measureRunNamedChanges    = "run.named_changes"
)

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

const measureSearchFound = "search.found_share"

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

const relatedChecksFile = "related-checks.json"

type relatedChecks struct {
	Columns []string `json:"columns"`
	Rows    [][]any  `json:"rows"`
}

const (
	relatedLegMSColumn      = "cross_project_ms"
	relatedDroppedColumn    = "cross_project_dropped"
	relatedDropReasonColumn = "cross_project_drop_reason"
	measureRelatedLeg       = "search.related.cross_project_leg"
)

var relatedDropReasons = []string{"grace_ended", "slot_wait", "read_failed", "no_connection"}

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

type reportReadings struct {
	DiskLimits    diskLimits       `json:"disk_limits"`
	DiskAtTenfold *diskAtTenfold   `json:"disk_at_tenfold,omitempty"`
	Series        []readingSeries  `json:"series"`
	Limiting      []limitingMinute `json:"limiting"`
	BlocksRead    *pgBlocksRead    `json:"blocks_read,omitempty"`
}

type readingSeries struct {
	ID     string               `json:"id"`
	Unit   string               `json:"unit"`
	Source string               `json:"source"`
	Points []cloudsqlGaugePoint `json:"points"`
}

func reportReadingsOf(in judgeInput) *reportReadings {
	r := &reportReadings{DiskLimits: in.DiskLimits, DiskAtTenfold: diskAtTenfoldOf(in.DatabaseBytes, in.ProjectionBytes, in.DiskType),
		Series: readingsSeriesOf(in), Limiting: limitingMinutesOf(in), BlocksRead: in.BlocksRead}
	if r.DiskLimits == (diskLimits{}) && r.DiskAtTenfold == nil && len(r.Series) == 0 && len(r.Limiting) == 0 && r.BlocksRead == nil {
		return nil
	}
	return r
}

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
		add(measureSentBytes, unitBytesPerSecond, f.SentBytes.Metric, perSecond(f.SentBytes))
		for _, c := range f.MemoryComponents.Components {
			add(measureMemoryComponents+"."+strings.ToLower(c.Component), unitPercent, f.MemoryComponents.Metric, c.Points)
		}
		add("db.data_cache.bytes_used", unitBytes, f.DataCache.BytesUsedMetric, f.DataCache.BytesUsedPoints)
		add(measureDataCacheHitRatio, unitRatio, f.DataCache.HitsMetric+" over it and "+f.DataCache.MissesMetric, f.DataCache.HitRatioPoints)
	}
	if a := in.Activity; a != nil {
		kinds := map[string]bool{}
		var active, sending []cloudsqlGaugePoint
		for _, s := range a.Samples {
			active = append(active, cloudsqlGaugePoint{At: s.At, Value: float64(s.Active)})
			sending = append(sending, cloudsqlGaugePoint{At: s.At, Value: float64(s.Sending)})
			for kind := range s.Waiting {
				kinds[kind] = true
			}
		}
		add("db.backends.active", unitCount, "pg_stat_activity", active)
		add("db.backends.sending", unitCount, "pg_stat_activity's ClientWrite", sending)
		for _, kind := range sortedKeys(kinds) {
			var waiting []cloudsqlGaugePoint
			for _, s := range a.Samples {
				waiting = append(waiting, cloudsqlGaugePoint{At: s.At, Value: float64(s.Waiting[kind])})
			}
			add("db.backends.waiting."+kind, unitCount, "pg_stat_activity", waiting)
		}
	}
	if q := in.QueueCount; q != nil {
		var minutes []cloudsqlGaugePoint
		for _, s := range q.Seconds {
			minute := s.At.Truncate(time.Minute)
			if n := len(minutes); n > 0 && minutes[n-1].At.Equal(minute) {
				minutes[n-1].Value = max(minutes[n-1].Value, float64(s.Count))
				continue
			}
			minutes = append(minutes, cloudsqlGaugePoint{At: minute, Value: float64(s.Count)})
		}
		add(readingQueueCount, unitCount, queueCountQuery+" once a second, each minute's largest count", minutes)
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

func renderReadingsMarkdown(b *strings.Builder, r *reportReadings) {
	if r == nil {
		return
	}
	if d := r.DiskAtTenfold; d != nil {
		fmt.Fprintf(b, "\n## The disk at ten times\n\n%d GiB of %s, the %s's bytes with 30%% free.\n", d.GiB, cmp.Or(d.DiskType, "a type the step does not name"), d.Larger)
	}
	if len(r.Limiting) > 0 {
		fmt.Fprint(b, "\n## The resource that limits the shape, by minute\n\n")
		fmt.Fprintln(b, "| minute | CPU | disk's share of its limit | GB sent | active backends | waiting | waiting to send | limiting |")
		fmt.Fprintln(b, "| --- | --- | --- | --- | --- | --- | --- | --- |")
		shown := func(p *float64) string {
			if p == nil {
				return "—"
			}
			return fmt.Sprintf("%.3f", *p)
		}
		for _, m := range r.Limiting {
			active, sending, sent, waiting := "—", "—", "—", ""
			if m.Active != nil {
				active, sending = fmt.Sprint(*m.Active), fmt.Sprint(*m.Sending)
			}
			if m.SentBytes != nil {
				sent = fmt.Sprintf("%.1f", *m.SentBytes/1e9)
			}
			for _, kind := range sortedKeys(m.Waiting) {
				waiting += fmt.Sprintf("%s %d ", kind, m.Waiting[kind])
			}
			disk := shown(m.DiskShare)
			if m.DiskShareOf != "" {
				disk += " (" + m.DiskShareOf + ")"
			}
			fmt.Fprintf(b, "| %s | %s | %s | %s | %s | %s | %s | %s |\n", m.Minute.UTC().Format(time.RFC3339), shown(m.CPU), disk, sent, active,
				cmp.Or(strings.TrimSpace(waiting), "—"), sending, cmp.Or(m.Limiting, "—"))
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

const (
	voidEmbedLimit       = 0.10
	voidPodCPU           = 0.90
	voidColdGraphAnswers = 0.0
	voidNotWalkableEdges = 0.0
)

const (
	measureVoidPodCPUFormat     = "void.dispatch.%s.cpu_p95"
	measureVoidNoPodCPU         = "void.dispatch.cpu_p95"
	measureVoidSearchColdGraph  = "void.search.cold_graph"
	measureVoidGraphNotWalkable = "void.search.graph_not_walkable"
)

const compareBelow measureComparison = "<"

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
			unmeasured(measureVoidVectors, unitCount, 0, compareAtMost, reason),
		}
	}
	out := []measure{v.Vectors.measure()}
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
		calls := "single calls"
		if e.Pairs {
			calls = "pairs of calls"
		}
		m.Reason = fmt.Sprintf("drawn %d µs over %d query calls, production %d µs over %d answers to %s", drawn, e.Drawn.Count, production, e.Production.Count, calls)
		out = append(out, m)
	}
	if len(v.DispatchCPU) == 0 {
		return append(out, unmeasured(measureVoidNoPodCPU, unitRatio, voidPodCPU, compareBelow, "the run names no Dispatch pod of the window, in cgroup.jsonl or envoy-processes.jsonl"))
	}
	for _, p := range v.DispatchCPU {
		out = append(out, podCPUVoidMeasure(measureVoidPodCPUFormat, p))
	}
	return out
}

func podCPUVoidMeasure(format string, p podCPUReading) measure {
	m := measure{ID: fmt.Sprintf(format, p.Pod), Unit: unitRatio, Limit: new(voidPodCPU), Comparison: compareBelow}
	if p.Unmeasured != "" || p.CoresP95 == nil || p.LimitCores == nil {
		m.State, m.Reason = measureUnmeasured, p.Pod+": "+p.Unmeasured
		return m
	}
	share := *p.CoresP95 / *p.LimitCores
	m.Value, m.State = new(share), measurePass
	if share >= voidPodCPU {
		m.State = measureFail
	}
	m.Reason = fmt.Sprintf("p95 minute %.3f cores of a %.3f-core limit over %d minutes", *p.CoresP95, *p.LimitCores, p.Minutes)
	return m
}

const (
	measureRunBaseBuild = "run.base_build"
	baseBuildNote       = "the base's build has no meaning-vector reach, prewarm or degraded mark, so the void and walkable rules of the search do not apply"
)

func searchVoidMeasures(in judgeInput) []measure {
	if in.BaseBuild {
		m := diagnostic(measureRunBaseBuild, 1, unitCount)
		m.Reason = baseBuildNote
		return []measure{m}
	}
	return []measure{in.coldGraphMeasure(), graphNotWalkableMeasure(in.MeaningGraphs, in.MeaningGraphsUnmeasured)}
}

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

func searchMarkedOf(v *voidReadings) (*searchDegradedReading, string) {
	s, reason := searchAnsweredOf(v)
	switch {
	case s == nil:
		return nil, reason
	case s.Marked == 0 && !v.MarksProven:
		return nil, fmt.Sprintf("none of the window's %d search answers' request lines carries %s, not even empty: the run's build writes no degraded mark, "+
			"so an answer without a warm meaning graph cannot be told from the others", s.Answers, searchDegradedField)
	}
	return s, ""
}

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
			cold, unbounded, unknown := e.reading.coldLarge()
			if len(cold) > 0 {
				notWalkable = append(notWalkable, fmt.Sprintf("at the window's %s, %s", e.name, strings.Join(cold, ", ")))
			}
			if len(unbounded) > 0 {
				unread = append(unread, "the reading at the window's "+e.name+" gives no bound for "+strings.Join(unbounded, ", "))
			}
			if len(unknown) > 0 {
				unread = append(unread, "the reading at the window's "+e.name+" holds graphs of unknown kind: "+strings.Join(unknown, ", "))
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

const measureSearchDegraded = "search.degraded"

func searchShareOf(id string, n, answers int) measure {
	m := diagnostic(id, float64(n)/float64(answers), unitRatio)
	m.Basis = &measureBasis{AtOrBelow: int64(n), Total: int64(answers)}
	return m
}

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

func searchUnmarkedNote(s *searchDegradedReading) string {
	if s.Marked > 0 {
		return ""
	}
	return fmt.Sprintf("; no line carries %s, so the classes are read from %s and %s, which show no %s", searchDegradedField, searchShapeField, searchFallbackField, searchClassOther)
}

type searchDegradedCounts struct {
	n                int
	byClass, byCause map[string]int
}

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

type requestLines struct {
	byFamily         map[routeFamily][]int64
	artifactsLargest *int64
	window           reportWindow
	agent            string
	driverLines      map[string]int64
	held             bool
	unread           string
	search           searchDegradedReading
	searchByMinute   map[time.Time]*searchMinuteLines
	searchRoutes     map[string]*searchRouteDegraded
	sweeps           []compactionSweepPass
	sweepUnread      string
	pod              string
	recounts         []upkeepRecountPass
	recountUnread    string
	sentBatches      []outboxSentBatch
	searchMs         map[string][]int64
	calls            callTallies
	sessions         sessionTally
	keywordIndex     keywordIndexLog
	githubAttempts   map[string]time.Time
	githubCalls      []resultsGitHubCall
}

type searchMinuteLines struct {
	elapsed             []int64
	degraded, coldGraph int
}

func (rl *requestLines) read(r io.Reader) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 1<<16), 1<<20)
	for n := 1; sc.Scan(); n++ {
		text := strings.TrimSpace(sc.Text())
		fields, err := parseLineFields(text)
		if err != nil {
			if strings.Contains(text, compactionSweepMsgField) {
				rl.unreadSweep(n, time.Time{}, err)
			}
			if strings.Contains(text, `msg="`+upkeepRecountMessage) {
				rl.unreadRecount(n, time.Time{}, err)
			}
			if namesKeywordIndexLine(text) {
				rl.unreadKeywordIndex(n, err)
			}
			continue
		}
		pass, isSweep, err := compactionSweepPassOf(fields)
		switch {
		case err != nil:
			rl.unreadSweep(n, pass.At, err)
			continue
		case isSweep:
			rl.sweeps = append(rl.sweeps, pass)
			continue
		}
		if isRecount, at, err := rl.readUpkeepRecountLine(fields); isRecount {
			if err != nil {
				rl.unreadRecount(n, at, err)
			}
			continue
		}
		if is, err := rl.keywordIndex.read(fields); is {
			if err != nil {
				rl.unreadKeywordIndex(n, err)
			}
			continue
		}
		if batch, ok := outboxSentBatchOf(fields); ok {
			rl.sentBatches = append(rl.sentBatches, batch)
			continue
		}
		if rl.readGitHubReceipt(fields) {
			continue
		}
		line, err := requestLineOf(time.Time{}, fields)
		if err != nil {
			continue
		}
		class := classifyRoute(line.Method, line.Route)
		in, driver := inWindow(line.At, rl.window.From, rl.window.To), rl.agent != "" && line.UserAgent == rl.agent
		if driver {
			if rl.driverLines == nil {
				rl.driverLines = map[string]int64{}
			}
			rl.driverLines[line.Method+" "+line.Route]++
		}
		if class.Family == familySearch && (in || driver) {
			rl.addSearch(line, in)
		}
		rl.sessions.addStart(line)
		if !in {
			continue
		}
		rl.held = true
		rl.calls.addReplayed(line)
		rl.sessions.add(line)
		if class.Family != familyNone {
			rl.byFamily[class.Family] = append(rl.byFamily[class.Family], line.ElapsedMS)
			if class.Family == familySearch {
				rl.keywordIndex.searches = append(rl.keywordIndex.searches, searchAnswer{line.At, line.Method, line.Route, line.ElapsedMS, line.degradedClass() != ""})
				if rl.searchMs == nil {
					rl.searchMs = map[string][]int64{}
				}
				shape, vectors := strings.CutSuffix(line.SearchShape, searchVectorsMark)
				keys := []string{shape, line.Method + " " + line.Route}
				if vectors {
					keys = append(keys, searchVectorsMark)
				}
				for _, key := range keys {
					if key != "" {
						rl.searchMs[key] = append(rl.searchMs[key], line.ElapsedMS)
					}
				}
			}
		}
		if isArtifactsRoute(line.Method, line.Route) && (rl.artifactsLargest == nil || line.Bytes > *rl.artifactsLargest) {
			largest := line.Bytes
			rl.artifactsLargest = &largest
		}
	}
	return sc.Err()
}

func (rl *requestLines) addSearch(line requestLine, in bool) {
	if rl.searchByMinute == nil {
		rl.searchByMinute = map[time.Time]*searchMinuteLines{}
		rl.searchRoutes = map[string]*searchRouteDegraded{}
	}
	m := &searchMinuteLines{}
	if in {
		minute := rl.window.From.Add(line.At.Sub(rl.window.From).Truncate(time.Minute))
		if held := rl.searchByMinute[minute]; held != nil {
			m = held
		}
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

func (rl *requestLines) searchDegraded() *searchDegradedReading {
	switch {
	case rl.unread != "":
		return &searchDegradedReading{Unmeasured: rl.unread}
	case rl.search.Answers == 0:
		return &searchDegradedReading{Unmeasured: "no search answer in the measured window: the step's Dispatch pod logs (final-metrics-<pod>.log) hold no request line of the search family in it"}
	}
	s := rl.search
	for _, key := range sortedKeys(rl.searchRoutes) {
		r := *rl.searchRoutes[key]
		slices.Sort(r.ElapsedMS)
		s.Routes = append(s.Routes, r)
	}
	return &s
}

func (rl *requestLines) unreadKeywordIndex(n int, why error) {
	rl.keywordIndex.unread = cmp.Or(rl.keywordIndex.unread, rl.pod+"'s "+unreadLogLine("a line of the keyword index", n, time.Time{}, why))
}

func (rl *requestLines) unreadSweep(n int, at time.Time, why error) {
	rl.sweepUnread = cmp.Or(rl.sweepUnread, unreadLogLine("a compaction sweep line", n, at, why))
}

func (rl *requestLines) unreadRecount(n int, at time.Time, why error) {
	rl.recountUnread = cmp.Or(rl.recountUnread, unreadLogLine("a line of the search upkeep's recount", n, at, why))
}

func unreadLogLine(what string, n int, at time.Time, why error) string {
	where := fmt.Sprintf("line %d", n)
	if !at.IsZero() {
		where += " (at " + at.UTC().Format(time.RFC3339Nano) + ")"
	}
	return where + ", " + what + ", does not read: " + why.Error()
}

func requestLineP95OfFamilies(byFamily map[routeFamily][]int64) map[routeFamily]float64 {
	out := map[routeFamily]float64{}
	for family, ms := range byFamily {
		if p95, ok := requestLineP95Seconds(ms, 0.95); ok {
			out[family] = p95
		}
	}
	return out
}

func requestLineP95ByFamily(r io.Reader, window reportWindow) (map[routeFamily]float64, error) {
	rl := requestLines{byFamily: map[routeFamily][]int64{}, calls: callTallies{}, window: window}
	if err := rl.read(r); err != nil {
		return nil, err
	}
	return requestLineP95OfFamilies(rl.byFamily), nil
}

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

func monitoringPointInWindow(at time.Time, w reportWindow) bool {
	at = at.Truncate(time.Second)
	return at.After(w.From.Truncate(time.Second)) && !at.After(w.To.Truncate(time.Second))
}

func missingMonitoringMinutes(w reportWindow, points []time.Time) []string {
	held := make(map[time.Time]bool, len(points))
	for _, at := range points {
		held[at.Truncate(time.Second)] = true
	}
	var missing []string
	for at := w.From.Add(cloudsqlAlignment); !at.After(w.To); at = at.Add(cloudsqlAlignment) {
		if !held[at.Truncate(time.Second)] {
			missing = append(missing, stampUTC(at.Truncate(time.Second)))
		}
	}
	return missing
}

const (
	measureVoidServerMetrics      = "void.server_metrics"
	measureVoidRequestLinesFormat = "void.search.%s.request_lines"
)

func searchRequestLineVoidMeasures(in judgeInput) []measure {
	const floor = 0.995
	if in.RequestLines == nil {
		return []measure{{ID: "void.search.request_lines", Unit: unitRatio, Limit: new(floor), Comparison: compareAtLeast,
			State: measureUnmeasured, Reason: "the driver's sent searches and the server request lines were not counted"}}
	}
	var out []measure
	for _, c := range in.RequestLines {
		if c.Requests == 0 {
			continue
		}
		m := measure{ID: fmt.Sprintf(measureVoidRequestLinesFormat, c.Method+" "+c.Route), Unit: unitRatio, Limit: new(floor),
			Comparison: compareAtLeast, State: measureUnmeasured, Reason: c.String()}
		if in.RequestLinesUnread == "" {
			share := float64(min(c.Lines, c.Requests)) / float64(c.Requests)
			m.Value, m.State = &share, measurePass
			m.Basis = &measureBasis{AtOrBelow: min(c.Lines, c.Requests), Total: c.Requests}
			if share < floor {
				m.State = measureFail
			}
		} else {
			m.Reason += "; " + in.RequestLinesUnread
		}
		out = append(out, m)
	}
	return out
}

// withoutRUMDisabled is the window's counters with the answers rumDisabled of the RUM route taken out
// of its 5xx: a server with no RUM settings gives them, and they are no failure of the load.
func (in judgeInput) withoutRUMDisabled() map[string]float64 {
	disabled := in.rumDisabledAnswers()
	if disabled == 0 {
		return in.Window.Delta
	}
	out := maps.Clone(in.Window.Delta)
	labels := map[string]string{"method": rumForward.Method, "route": rumForward.Pattern, "code": "5xx"}
	failed := metricKey(httpDurationMetric+"_count", labels)
	disabled = min(disabled, out[failed])
	labels["code"] = "2xx"
	out[failed] -= disabled
	out[metricKey(httpDurationMetric+"_count", labels)] += disabled
	return out
}

func (in judgeInput) rumDisabledAnswers() float64 {
	var disabled float64
	for _, e := range in.Entries {
		disabled += float64(e.RUMDisabled)
	}
	return disabled
}

func (in judgeInput) errorShareWithoutRUMDisabled(id string, answered map[string]float64, keep func(map[string]string) bool, limit float64) measure {
	m := errorShareMeasure(id, answered, keep, limit)
	if n := in.rumDisabledAnswers(); n > 0 && keep(map[string]string{"method": rumForward.Method, "route": rumForward.Pattern}) {
		m.Reason = joinReasons(m.Reason, fmt.Sprintf("%g answers %s of %s are no failure and are not among the 5xx here: this server has no RUM settings", n, rumDisabled, mountPattern(rumForward)))
	}
	return m
}

func serverMetricsVoidMeasure(v *voidReadings) measure {
	m := measure{ID: measureVoidServerMetrics, Unit: unitCount, Limit: new(0.0), Comparison: compareAtMost, State: measureUnmeasured,
		Reason: "the run holds no reading of each Dispatch server's consecutive missing metrics"}
	if v == nil || v.ServerMetrics == nil {
		return m
	}
	m.Value, m.State = new(float64(len(v.ServerMetrics.Gaps))), measurePass
	m.Reason = "every Dispatch server's metrics were missing for at most two scrape intervals in a row"
	if len(v.ServerMetrics.Gaps) > 0 {
		m.State = measureFail
		var gaps []string
		for _, g := range v.ServerMetrics.Gaps {
			gaps = append(gaps, fmt.Sprintf("%s (%s), from %s to %s", g.Pod, g.Address, stampUTC(g.From), stampUTC(g.To)))
		}
		m.Reason = "Dispatch server metrics missing for more than two scrape intervals: " + strings.Join(gaps, "; ")
	}
	return m
}

func cpuMeasures(cpu *cloudsqlCPUFile, file string, minutesExpected int, window reportWindow) []measure {
	p95Limit, maxLimit := cpuP95Limit, cpuMaxLimit
	unmeasured := func(reason string) []measure {
		return []measure{
			{ID: measureDBCPUP95, Unit: unitRatio, Limit: &p95Limit, Comparison: compareAtMost, Gated: true, State: measureUnmeasured, Reason: reason},
			{ID: measureDBCPUMax, Unit: unitRatio, Limit: &maxLimit, Comparison: compareAtMost, Gated: true, State: measureUnmeasured, Reason: reason},
		}
	}
	if cpu != nil && cpu.Source == cloudsqlCPUSource {
		if window.From.IsZero() || !window.To.After(window.From) {
			return unmeasured("the run gives no window for its Cloud Monitoring CPU minutes")
		}
		at := make([]time.Time, len(cpu.Points))
		for i, p := range cpu.Points {
			at[i] = p.At
		}
		if missing := missingMonitoringMinutes(window, at); len(missing) > 0 {
			out := unmeasured(file + " missing the minutes to " + strings.Join(missing, ", "))
			highest := 0.0
			for _, p := range cpu.Points {
				if monitoringPointInWindow(p.At, window) {
					highest = max(highest, p.Utilization)
				}
			}
			if m := atMostMeasure(measureDBCPUMax, highest, maxLimit, unitRatio); m.State == measureFail {
				m.Reason = out[1].Reason + ", and one measured minute is over the limit"
				out[1] = m
			}
			return out
		}
	}
	switch {
	case cpu == nil:
		return unmeasured("the step holds no database CPU (" + podCPUFileName + " or " + cloudsqlCPUFileName + ")")
	case cpu.Samples == 0:
		return unmeasured(fmt.Sprintf("%s holds no CPU sample", file))
	case cpu.Samples < minutesExpected:
		out := unmeasured(fmt.Sprintf("%s held %d of the window's %d minutes", file, cpu.Samples, minutesExpected))
		if highest := atMostMeasure(measureDBCPUMax, cpu.UtilizationMax, maxLimit, unitRatio); highest.State == measureFail {
			highest.Reason = out[1].Reason + ", and one of them is over the limit"
			out[1] = highest
		}
		return out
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

func atMostMeasure(id string, value, limit float64, unit string) measure {
	v, l := value, limit
	state := measurePass
	if value > limit {
		state = measureFail
	}
	return measure{ID: id, Value: &v, Unit: unit, Limit: &l, Comparison: compareAtMost, Gated: true, State: state}
}

func renderReportMarkdown(r report) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Load test report\n\nRun %s, image %s, commit %s.\n\n", r.Run.RunID, r.Run.ServerImageDigest, r.Run.ServerCommit)
	if r.Seed != "" {
		fmt.Fprintf(&b, "The copy is of the seed %s.\n\n", r.Seed)
	}
	fmt.Fprintf(&b, "Harness image %s, commit %s.%s\n\n", cmp.Or(r.Run.HarnessImageRef, "absent"), cmp.Or(r.Run.HarnessCommit, "absent"), r.Run.harnessIdentityNote())
	fmt.Fprintf(&b, "Window %s to %s, %s long: a request counts by the time it was to be sent.\n\n",
		r.Run.Window.From.UTC().Format(time.RFC3339Nano), r.Run.Window.To.UTC().Format(time.RFC3339Nano), r.Run.Window.To.Sub(r.Run.Window.From))
	if s := r.Run.ListsS; s != nil {
		fmt.Fprintf(&b, "The load began %.0f s after loadgen run started, once it had made its lists from the copy (meta.json lists_s).\n\n", *s)
	}
	for _, verdict := range slices.Concat(r.LoadPlan.verdicts(), r.Run.loadVerdicts()) {
		fmt.Fprintf(&b, "**The run sent %s.**\n\n", verdict)
	}
	if r.Run.MixMode != "" {
		fmt.Fprintf(&b, "Mix mode `%s`", r.Run.MixMode)
		if r.Run.CreateProject != "" {
			fmt.Fprintf(&b, ", create project `%s`", r.Run.CreateProject)
		}
		fmt.Fprint(&b, ".")
		if u := r.Run.Uploads; u != nil {
			fmt.Fprintf(&b, " Each upload takes the size of one of %d uploads of %s, dated %s to %s on the copy",
				u.DayFiles, mixUploadsWords[u.Of], u.DayFrom.Format(time.RFC3339), u.DayTo.Format(time.RFC3339))
			if u.Why != "" {
				fmt.Fprintf(&b, ": %s", u.Why)
			}
			fmt.Fprint(&b, ".")
			if u.Of == mixUploadsOfLastFullDay {
				fmt.Fprint(&b, " The share of forced creates and the weights of the deploys' repositories and programs are of that day too.")
			}
		}
		fmt.Fprint(&b, mixKindsText(r.Run.WriteKinds))
		fmt.Fprintln(&b)
		fmt.Fprint(&b, r.Run.EditDocuments.markdown())
		fmt.Fprint(&b, r.Run.ItemPolls.markdown())
		for _, project := range sortedKeys(r.Run.CreatesByProject) {
			fmt.Fprintf(&b, "\nCreates sent to `%s`: %d.\n", project, r.Run.CreatesByProject[project])
		}
		fmt.Fprintln(&b)
		fmt.Fprint(&b, r.Run.Differences.markdown())
	}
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
	renderLoadPlanMarkdown(&b, r.LoadPlan)
	renderClosesMarkdown(&b, r.Closes)
	renderSizedReadsMarkdown(&b, r.Run.SizedReads)
	renderRouteCallsMarkdown(&b, r.RouteCalls)
	renderRefusalsMarkdown(&b, r.Refusals)
	renderSearchSlotsMarkdown(&b, r.SearchSlots)
	renderSearchMarkdown(&b, r.Run.Search)
	renderGraphQLPricingMarkdown(&b, r.Run.GraphQLPricing)
	renderFleetMarkdown(&b, r.Fleet)
	renderCPUMarkdown(&b, r.CPU)
	renderLateJobsMarkdown(&b, r.Background.LateJobs)
	renderKeywordIndexMarkdown(&b, r.Background.KeywordIndex, r.Measures)
	renderArtifactsMarkdown(&b, r.Measures)
	renderLayoutMarkdown(&b, r.Layout)
	renderBackgroundMarkdown(&b, r.Background)
	renderCIRecordsMarkdown(&b, r.Background)
	renderMinutesMarkdown(&b, r.Minutes)
	renderScheduleMarkdown(&b, r.Run.Schedule)
	renderTopUpMarkdown(&b, r.Run.TopUp)
	renderRolloutMarkdown(&b, r.Rollout)
	renderStandInsMarkdown(&b, r.StandIns, r.Measures)
	renderFixturePreparationMarkdown(&b, r.FixturePreparation)
	renderDisturbedPodsMarkdown(&b, r.DisturbedPods)
	renderFixedCalculationMarkdown(&b, r.FixedCalculation)
	renderSizingMarkdown(&b, r.Sizing)
	renderReadingsMarkdown(&b, r.Readings)
	return b.String()
}

const judgeInputFile = "judge-input.json"

type judgeInputJSON struct {
	calls                   callTallies
	Run                     reportRun                `json:"run"`
	Window                  windowSeries             `json:"window"`
	Families                []routeClass             `json:"families"`
	RouteDaily              map[string]int64         `json:"route_daily"`
	PlannedRoutes           []string                 `json:"planned_routes,omitempty"`
	RouteChanged            []string                 `json:"route_changed,omitempty"`
	ShortEntries            []shortEntry             `json:"short_entries,omitempty"`
	CPUMinutesExpected      int                      `json:"cpu_minutes_expected"`
	Restarts                *podRestarts             `json:"restarts,omitempty"`
	Probe                   []measure                `json:"probe"`
	Unwritten               []measure                `json:"unwritten,omitempty"`
	Effects                 []measure                `json:"effects,omitempty"`
	Statements              []rankedStatement        `json:"statements"`
	StatementsPartial       bool                     `json:"statements_partial"`
	OutboxOldestUnsentMax   *float64                 `json:"outbox_oldest_unsent_max"`
	OutboxBeforeWindow      int                      `json:"outbox_before_window,omitempty"`
	OutboxBeforeWindowMax   *float64                 `json:"outbox_before_window_max,omitempty"`
	LockWaits               *int                     `json:"lock_waits"`
	DiskReadOps             *float64                 `json:"disk_read_ops"`
	DiskWriteOps            *float64                 `json:"disk_write_ops"`
	Entries                 []replayEntryCounts      `json:"entries"`
	EntryCodes              map[string]codeTally     `json:"entry_codes,omitempty"`
	RouteCalls              []runRouteCalls          `json:"route_calls,omitempty"`
	SendingSessions         *sendingSessionsReading  `json:"sending_sessions,omitempty"`
	IO                      *pgIOWindow              `json:"io,omitempty"`
	HotSet                  *pgHotSet                `json:"hot_set,omitempty"`
	MeaningGraphs           *judgeMeaningGraphs      `json:"meaning_graphs,omitempty"`
	MeaningGraphsUnmeasured string                   `json:"meaning_graphs_unmeasured,omitempty"`
	Void                    *voidReadings            `json:"void,omitempty"`
	SQLProxies              []sqlProxyReading        `json:"sql_proxies,omitempty"`
	ListenerCPU             map[string]cgroupRole    `json:"listener_cpu,omitempty"`
	BaseBuild               bool                     `json:"base_build,omitempty"`
	RequestLineP95          map[routeFamily]float64  `json:"request_line_p95,omitempty"`
	SearchCosts             *searchCostsReading      `json:"search_costs,omitempty"`
	Fleet                   *reportFleet             `json:"fleet,omitempty"`
	GitHubFake              *githubFakeWindow        `json:"github_fake,omitempty"`
	ResultsGitHub           *resultsGitHubSplit      `json:"results_github,omitempty"`
	ResultsMix              bool                     `json:"results_mix,omitempty"`
	DeployMix               bool                     `json:"deploy_mix,omitempty"`
	DeployLock              *deployLockReading       `json:"deploy_lock,omitempty"`
	Copy                    *copyFacts               `json:"copy,omitempty"`
	Merges                  *mergesRecord            `json:"merges,omitempty"`
	Load                    *loadFacts               `json:"load,omitempty"`
	SessionTraffic          *sessionTrafficRecord    `json:"session_traffic,omitempty"`
	ArtifactsLargestBytes   *int64                   `json:"artifacts_largest_bytes,omitempty"`
	Layout                  *stepLayout              `json:"layout,omitempty"`
	Background              reportBackground         `json:"background"`
	Rollout                 *stepRollout             `json:"rollout,omitempty"`
	Minutes                 []minuteFailures         `json:"minutes,omitempty"`
	StandIns                *stepStandIns            `json:"stand_ins,omitempty"`
	MixDay                  *reportWindow            `json:"mix_day,omitempty"`
	DisturbedPods           *reportDisturbedPods     `json:"disturbed_pods,omitempty"`
	FixedCalculation        *reportFixedCalculation  `json:"fixed_calculation,omitempty"`
	Sizing                  *sizingReadings          `json:"sizing,omitempty"`
	FixturePreparation      *fixturePreparation      `json:"fixture_preparation,omitempty"`
	HubStore                *hubStoreRecord          `json:"hub_store,omitempty"`
	AttributionPasses       *attributionPassesRecord `json:"attribution_passes,omitempty"`
	BusStream               *busStreamReading        `json:"bus_stream,omitempty"`
	CILane                  *ciLaneRecord            `json:"ci_lane,omitempty"`
	Closes                  *mixCloseRecord          `json:"closes,omitempty"`
	DatabaseBytes           *int64                   `json:"database_bytes,omitempty"`
	SharedBuffersBytes      *int64                   `json:"shared_buffers_bytes,omitempty"`
	Extensions              []pgExtension            `json:"extensions,omitempty"`
	Activity                *pgActivityWindow        `json:"activity,omitempty"`
	SearchStatements        *pgSearchStatements      `json:"search_statements,omitempty"`
	SearchMinutes           []searchMinute           `json:"search_minutes,omitempty"`
	RequestLines            []requestLineCount       `json:"request_lines"`
	RequestLinesUnread      string                   `json:"request_lines_unread,omitempty"`
	SearchFound             *searchFoundReading      `json:"search_found,omitempty"`
	SearchSlots             *searchSlotReadings      `json:"search_slots,omitempty"`
	SearchLists             *searchListsReading      `json:"search_lists,omitempty"`
	QueueCount              *pgQueueCount            `json:"queue_count,omitempty"`
	QueueCountStatements    []rankedStatement        `json:"queue_count_statements"`
	RecountStatements       *recountStatements       `json:"recount_statements,omitempty"`
	BlocksRead              *pgBlocksRead            `json:"blocks_read,omitempty"`
	Writes                  *pgWritesWindow          `json:"writes"`
	StatementsWindowS       float64                  `json:"statements_window_s"`
	LiveDeliveries          *liveDeliveries          `json:"live_deliveries,omitempty"`
}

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
		PlannedRoutes:           j.PlannedRoutes,
		RouteChanged:            j.RouteChanged,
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
		EntryCodes:              j.EntryCodes,
		RouteCalls:              j.RouteCalls,
		SendingSessions:         j.SendingSessions,
		IO:                      j.IO,
		HotSet:                  j.HotSet,
		MeaningGraphs:           j.MeaningGraphs,
		MeaningGraphsUnmeasured: j.MeaningGraphsUnmeasured,
		Void:                    j.Void,
		SQLProxies:              j.SQLProxies,
		ListenerCPU:             j.ListenerCPU,
		BaseBuild:               j.BaseBuild,
		Fleet:                   j.Fleet,
		RequestLineP95:          j.RequestLineP95,
		SearchCosts:             j.SearchCosts,
		GitHubFake:              j.GitHubFake,
		ResultsGitHub:           j.ResultsGitHub,
		Measured:                j.Run.Window,
		ResultsMix:              j.ResultsMix,
		DeployMix:               j.DeployMix,
		DeployLock:              j.DeployLock,
		Copy:                    j.Copy,
		Merges:                  j.Merges,
		Load:                    j.Load,
		SessionTraffic:          j.SessionTraffic,
		ArtifactsLargestBytes:   j.ArtifactsLargestBytes,
		Layout:                  j.Layout,
		Background:              j.Background,
		Rollout:                 j.Rollout,
		Minutes:                 j.Minutes,
		StandIns:                j.StandIns,
		MixDay:                  j.MixDay,
		DisturbedPods:           j.DisturbedPods,
		FixedCalculation:        j.FixedCalculation,
		Sizing:                  j.Sizing,
		HubStore:                j.HubStore,
		AttributionPasses:       j.AttributionPasses,
		BusStream:               j.BusStream,
		CILane:                  j.CILane,
		Closes:                  j.Closes,
		FixturePreparation:      j.FixturePreparation,
		DatabaseBytes:           j.DatabaseBytes,
		SharedBuffersBytes:      j.SharedBuffersBytes,
		Extensions:              j.Extensions,
		Activity:                j.Activity,
		SearchStatements:        j.SearchStatements,
		SearchMinutes:           j.SearchMinutes,
		RequestLines:            j.RequestLines,
		RequestLinesUnread:      j.RequestLinesUnread,
		SearchFound:             j.SearchFound,
		SearchSlots:             j.SearchSlots,
		SearchLists:             j.SearchLists,
		QueueCount:              j.QueueCount,
		QueueCountStatements:    j.QueueCountStatements,
		RecountStatements:       j.RecountStatements,
		BlocksRead:              j.BlocksRead,
		Writes:                  j.Writes,
		StatementsWindowS:       j.StatementsWindowS,
		LiveDeliveries:          j.LiveDeliveries,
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
	in.Schedule = j.Run.Schedule
	neighbour, held, err := readWrittenFile[neighbourFile](filepath.Join(step, shapeNeighbourFile), "a neighbour-drive output")
	if err != nil {
		return judgeInput{}, reportRun{}, err
	}
	if held {
		in.NeighbourSchedule = &neighbour
	}
	return in, j.Run, nil
}
