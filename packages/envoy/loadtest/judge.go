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

const measurePoolAcquireFormat = "db.pool.%s.acquire_p99"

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
	StatementsWindowMs      *float64
	OutboxOldestUnsentMax   *float64
	OutboxBeforeWindow      int
	OutboxBeforeWindowMax   *float64
	LockWaits               *int
	DiskReadOps             *float64
	DiskWriteOps            *float64
	NodeDisk                *podDiskReading
	DBConnectionsMax        *float64
	CopyMaxConnections      string
	RunnerMemory            *runnerMemoryReading
	NATSMemory              *natsMemoryReading
	TreeFill                *treeFillReading
	DiskStalls              *diskStallReadings
	Entries                 []replayEntryCounts
	EntryCodes              map[string]codeTally
	AnswerSizes             []routeAnswerSize
	HourAnswers             *hourAnswers
	NoAddress               *noAddressReading
	SendingSessions         *sendingSessionsReading
	SessionSpread           *sessionSpread
	SetAside                *setAsideSummary
	RouteCalls              []runRouteCalls
	Explained               explainedRoutes
	RequestLineP95          map[routeFamily]float64
	IssueListDBMs           *dbMsReading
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
	Measured                reportWindow
	ResultsMix              bool
	DeployMix               bool
	DeployLock              *deployLockReading
	Copy                    *copyFacts
	Merges                  *mergesRecord
	Load                    *loadFacts
	Plan                    *mixPlanFile
	SessionTraffic          *sessionTrafficRecord
	ProductionPeak          *productionPeak
	Floors                  string
	ArtifactsLargestBytes   *int64
	Layout                  *stepLayout
	Background              reportBackground
	Rollout                 *stepRollout
	Minutes                 []minuteFailures
	StandIns                *stepStandIns
	MixDay                  *reportWindow
	DisturbedPods           *reportDisturbedPods
	Functions               *pgFunctionsWindow
	Sizing                  *sizingReadings
	FixturePreparation      *fixturePreparation
	CopyFill                *copyFillTimes
	HubStore                *hubStoreRecord
	AttributionPasses       *attributionPassesRecord
	BusStream               *busStreamReading
	CILane                  *ciLaneRecord
	Outbox                  *outboxReading
	NamedChanges            []heldChange
	LiveClient              *liveClientFrames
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
	DiskLimits              diskLimits
	ProjectionBytes         int64
	DiskType                string
	RelatedChecks           *relatedChecks
	QueueCount              *pgQueueCount
	QueueCountStatements    []rankedStatement
	RecountStatements       *recountStatements
	Writes                  *pgWritesWindow
	StatementsWindowS       float64
	LiveDeliveries          *liveDeliveries
	Schedule                *mixScheduleRecord
	NeighbourSchedule       *neighbourFile
	MigrateJobs             []migrateJobRecord
	DBReadings              *reportDBReadings
	Notes                   []string
	PodClocks               *podClockRecord
}

const rumDisabled = "503 RUM_DISABLED"

var rumForward = mountedRoute{Method: "POST", Pattern: "/api/v2/rum/forward"}

type replayEntryCounts struct {
	Entry       string            `json:"entry"`
	Method      string            `json:"method,omitempty"`
	Route       string            `json:"route,omitempty"`
	MovedFrom   string            `json:"moved_from,omitempty"`
	Offered     int64             `json:"offered"`
	Sent        int64             `json:"sent"`
	Answered    int64             `json:"answered"`
	Dropped     int64             `json:"dropped"`
	FiveXX      int64             `json:"5xx"`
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
	var logged map[mountedRoute]float64
	if len(in.Entries) > 0 && !in.Window.Unmeasured {
		logged = loggedFivesByRoute(in.Window.Delta)
		if in.Window.RUMDisabled = in.rumDisabledIn(logged); in.Window.RUMDisabled > 0 {
			logged[rumForward] -= in.Window.RUMDisabled
		}
	}
	requestMeasures := func(idOf func(stat string) string, keep func(map[string]string) bool, p95Limit, p99Limit float64, search, countReplay bool) []measure {
		reason := in.Window.Reason
		if !in.Window.Unmeasured {
			reason = in.shortOf(keep)
		}
		if reason != "" {
			return []measure{unmeasured(idOf("p95"), unitSeconds, p95Limit, reason), unmeasured(idOf("p99"), unitSeconds, p99Limit, reason),
				unmeasured(idOf("5xx_rate"), unitRatio, errorShareLimitFamily, reason)}
		}
		h := in.Window.histogram(httpDurationMetric, keep)
		if h.Count == 0 && !in.plans(keep) {
			return ungated([]measure{unmeasured(idOf("p95"), unitSeconds, p95Limit, noPlannedRequest), unmeasured(idOf("p99"), unitSeconds, p99Limit, noPlannedRequest),
				unmeasured(idOf("5xx_rate"), unitRatio, errorShareLimitFamily, noPlannedRequest)})
		}
		var share measure
		if countReplay {
			share = in.errorShareCountingReplay(idOf("5xx_rate"), keep, errorShareLimitFamily, logged)
		} else {
			share = errorShareMeasure(idOf("5xx_rate"), in.Window, keep, errorShareLimitFamily)
		}
		if !search {
			return []measure{percentileMeasure(idOf("p95"), h, 0.95, p95Limit), percentileMeasure(idOf("p99"), h, 0.99, p99Limit), share}
		}
		atInf, counts, why := searchDegradedAtInf(h, in.Void, keep)
		missing, uncounted := in.missingLines(keep)
		why = cmp.Or(why, uncounted)
		if why != "" && h.Count > 0 {
			why = "the search answers marked degraded cannot be counted above every limit: " + why
			return []measure{unmeasured(idOf("p95"), unitSeconds, p95Limit, why), unmeasured(idOf("p99"), unitSeconds, p99Limit, why), share}
		}
		out := []measure{percentileMeasure(idOf("p95"), atInf, 0.95, p95Limit), percentileMeasure(idOf("p99"), atInf, 0.99, p99Limit)}
		if why != "" {
			return append(out, share)
		}
		for i, quantile := range []float64{0.95, 0.99} {
			if out[i].State != measureUnmeasured {
				out[i].Reason = joinReasons(searchDegradedText(counts), out[i].Reason)
			}
			out[i] = missing.slowerThanTheLimit(out[i], quantile, atInf.Outside)
		}
		return append(append(out, share), searchDegradedCountMeasures(idOf, counts)...)
	}

	for _, class := range in.Families {
		p95Limit, p99Limit := percentileLimitsFor(class.Family, class.Kind)
		idOf := func(stat string) string { return fmt.Sprintf(measureFamilyIDFormat, class.Family, class.Kind, stat) }
		measures = append(measures, requestMeasures(idOf, keepClass(class), p95Limit, p99Limit, class.Family == familySearch, true)...)
	}

	for _, route := range in.judgedRoutes() {
		method, pattern, _ := strings.Cut(route, " ")
		if isArtifactsRoute(method, pattern) {
			continue
		}
		class := classifyRoute(method, pattern)
		p95Limit, p99Limit := percentileLimitsFor(class.Family, class.Kind)
		idOf := func(stat string) string { return fmt.Sprintf(measureRouteIDFormat, method, pattern, stat) }
		measures = append(measures, requestMeasures(idOf, keepRoute(method, pattern), p95Limit, p99Limit, class.Family == familySearch, false)...)
	}

	measures = append(measures, ungated(unmeasuredWhere(resultsMeasures(in), in.shortOf(keepResults)))...)
	if in.GitHubFake != nil {
		measures = append(measures, githubBudgetMeasures(in.GitHubFake, in.Measured)...)
	}
	deploys := unmeasuredWhere(deployMeasures(in), in.shortOf(keepDeploys))
	for i := range deploys {
		if deploys[i].ID != measureDeployOpenChecks {
			deploys[i].Gated = false
		}
	}
	measures = append(measures, deploys...)
	measures = append(measures, hubMeasures(in)...)
	measures = append(measures, loadMeasures(in)...)
	measures = append(measures, in.closeMeasures()...)
	measures = append(measures, sessionTrafficMeasures(in)...)
	measures = append(measures, migrateJobMeasures(in.MigrateJobs)...)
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
		measures = append(measures, in.errorShareCountingReplay(measureErrorsAll5xx, all, errorShareLimitGlobal, logged))
	}

	measures = append(measures, liveUnstampedMeasure(in.Window))

	measures = append(measures, cpuMeasures(in.CPU, in.CPUFile, in.CPUMinutesExpected, in.Measured)...)
	measures = append(measures, queueCountStatementMeasures(in.QueueCountStatements, in.StatementsPartial)...)
	measures = append(measures, recountStatementMeasures(in.RecountStatements, in.StatementsPartial)...)

	if in.Restarts != nil {
		measures = append(measures, in.Restarts.measure())
	}
	measures = append(measures, in.disturbedMeasures()...)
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
	if in.Outbox != nil {
		measures = append(measures, outboxMeasures(*in.Outbox)...)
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
	measures = withLackedChanges(withAnswerSizes(withStandInAnswers(measures, in), in.comparedAnswers()), in.NamedChanges)
	return withSetAside(withLighterRoutes(measures, in.comparedRoutes()), in.SetAside)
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
			h := in.Window.histogram(httpDurationMetric, keepClass(class))
			if h.Count <= 0 {
				continue
			}
			base := fmt.Sprintf("family.%s.%s", class.Family, class.Kind)
			out = append(out, countP50Fives(base, in.Window.Delta, h, keepClass(class))...)
		}
		for _, route := range in.judgedRoutes() {
			method, pattern, _ := strings.Cut(route, " ")
			h := in.Window.histogram(httpDurationMetric, keepRoute(method, pattern))
			if h.Count <= 0 {
				continue
			}
			out = append(out, countP50Fives(fmt.Sprintf("route.%s %s", method, pattern), in.Window.Delta, h, keepRoute(method, pattern))...)
		}
		for _, pool := range distinctLabel(in.Window.Delta, poolAcquireMetric+"_count", "pool") {
			h := in.Window.histogram(poolAcquireMetric, func(labels map[string]string) bool { return labels["pool"] == pool })
			if p99, ok := h.interpolatedPercentile(0.99); ok {
				m := diagnostic(fmt.Sprintf(measurePoolAcquireFormat, pool), p99, unitSeconds)
				m.Reason = h.edgeReason()
				out = append(out, m)
			}
		}
	}
	out = append(out, rolePoolMeasures(in.Sizing)...)
	for _, path := range events.DeliveryPaths {
		if in.LiveDeliveries != nil && !in.Window.exports(liveDeliveryMetric) {
			out = append(out, ungated([]measure{in.liveDeliveryMeasure(path)})...)
			continue
		}
		out = append(out, liveDeliveryMeasures(in.Window, path)...)
	}
	out = append(out, liveClientMeasures(in.LiveClient, in.Window.Served)...)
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
	out = append(out, nodeDiskMeasures(in.NodeDisk)...)
	out = append(out, databaseConnectionsMeasure(in))
	out = append(out, runnerMemoryMeasure(in.RunnerMemory))
	out = append(out, natsMemoryMeasures(in.NATSMemory)...)
	out = append(out, treeFillMeasures(in.TreeFill, in.Background)...)
	out = append(out, diskStallMeasures(in.DiskStalls, in.CPU, in.CPUFile, in.Measured)...)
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
	out = append(out, statementShareMeasures(in)...)
	out = append(out, issueListDBMsMeasure(in.IssueListDBMs))
	out = append(out, searchStatementMeasures(in.SearchStatements, in.IO)...)
	out = append(out, recordMeasures(in.Extensions, in.NamedChanges)...)
	for _, e := range in.Entries {
		for _, c := range []struct {
			suffix string
			value  int64
		}{{"offered", e.Offered}, {"sent", e.Sent}, {"answered", e.Answered}, {"dropped", e.Dropped}, {"5xx", e.FiveXX}} {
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
		h := in.Window.histogram(httpDurationMetric, keepFamily(family))
		seriesP95, ok := h.interpolatedPercentile(0.95)
		if !ok {
			continue
		}
		m := diagnostic(fmt.Sprintf(measureAgreementFormat, family), seriesP95, unitSeconds)
		m.ValueKind = valueInterpolated
		m.Reason = fmt.Sprintf("request-line p95 %.3f s, agreement %.1f%%", in.RequestLineP95[family], 100*agreement(seriesP95, in.RequestLineP95[family]))
		if edges := h.edgeReason(); edges != "" {
			m.Reason += "; " + edges
		}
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

	unitMilliseconds   = "ms"
	unitBytes          = "bytes"
	unitPercent        = "%"
	unitReadsPerSecond = "reads/s"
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
}

type readingSeries struct {
	ID     string               `json:"id"`
	Unit   string               `json:"unit"`
	Source string               `json:"source"`
	Points []cloudsqlGaugePoint `json:"points"`
}

func reportReadingsOf(in judgeInput) *reportReadings {
	r := &reportReadings{DiskLimits: in.DiskLimits, DiskAtTenfold: diskAtTenfoldOf(in.DatabaseBytes, in.ProjectionBytes, in.DiskType),
		Series: readingsSeriesOf(in), Limiting: limitingMinutesOf(in)}
	if r.DiskLimits == (diskLimits{}) && r.DiskAtTenfold == nil && len(r.Series) == 0 && len(r.Limiting) == 0 {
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
	out := h
	out.Buckets = make([]histBucket, len(h.Buckets))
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

func nodeDiskMeasures(d *podDiskReading) []measure {
	if d == nil {
		return nil
	}
	const disk = "the disk of the Postgres pod's node"
	const why = "every process on the node writes to it, so it is reported, not gated"
	at := func(t *time.Time) string {
		if t == nil {
			return "an unrecorded time"
		}
		return t.UTC().Format(time.RFC3339Nano)
	}
	var out []measure
	if d.Reason != "" {
		out = append(out, measure{ID: "db.disk.writes_per_s", Unit: unitWritesPerSecond, State: measureUnmeasured,
			Reason: fmt.Sprintf("%s holds no rate of %s: %s; %s", podCPUFileName, disk, d.Reason, why)})
	}
	for _, dev := range slices.Sorted(maps.Keys(d.Devices)) {
		r := d.Devices[dev]
		reason := fmt.Sprintf("%s %s, from %s to %s (%s); %s", disk, dev, at(d.From), at(d.To), podCPUFileName, why)
		peak := reason + "; the highest rate between two samples in that time"
		for _, l := range []struct {
			suffix, unit, reason string
			value                float64
		}{
			{"writes_per_s", unitWritesPerSecond, reason, r.WritesPerS},
			{"bytes_per_s", unitBytesPerSecond, reason, r.BytesPerS},
			{"writes_per_s_peak_5s", unitWritesPerSecond, peak, r.WritesPerSPeak5s},
			{"bytes_per_s_peak_5s", unitBytesPerSecond, peak, r.BytesPerSPeak5s},
		} {
			m := diagnostic(fmt.Sprintf("db.disk.%s.%s", dev, l.suffix), l.value, l.unit)
			m.Reason = l.reason
			out = append(out, m)
		}
	}
	for _, dev := range slices.Sorted(maps.Keys(d.LeftOut)) {
		out = append(out, measure{ID: fmt.Sprintf("db.disk.%s.writes_per_s", dev), Unit: unitWritesPerSecond, State: measureUnmeasured,
			Reason: fmt.Sprintf("%s left out %s %s, from %s to %s: %s; %s", podCPUFileName, disk, dev, at(d.From), at(d.To), d.LeftOut[dev], why)})
	}
	return out
}

func liveDeliveryMeasures(window windowSeries, path events.DeliveryPath) []measure {
	p99ID := fmt.Sprintf(measureLiveP99Format, path)
	if window.Unmeasured {
		l := liveDeliveryLimit
		return []measure{{ID: p99ID, Unit: unitSeconds, Limit: &l, Comparison: compareAtMost, State: measureUnmeasured, Reason: window.Reason}}
	}
	h := window.histogram(liveDeliveryMetric, keepDeliveryPath(path))
	var out []measure
	for _, q := range []struct {
		name     string
		quantile float64
	}{{"p50", 0.5}, {"p95", 0.95}} {
		if v, ok := h.interpolatedPercentile(q.quantile); ok {
			m := diagnostic(fmt.Sprintf("live.%s.%s", path, q.name), v, unitSeconds)
			m.Reason = h.edgeReason()
			out = append(out, m)
		}
	}
	p99 := percentileMeasure(p99ID, h, 0.99, liveDeliveryLimit)
	p99.Gated = false
	out = append(out, p99)
	if n, ok := window.Delta[metricKey(liveDeliveryBeforeStartMetric, map[string]string{"path": string(path)})]; ok {
		out = append(out, diagnostic(fmt.Sprintf(measureLiveBeforeStartFormat, path), n, unitCount))
	}
	return out
}

func liveUnstampedMeasure(window windowSeries) measure {
	if window.Unmeasured {
		return unmeasuredReport(measureLiveUnstamped, unitCount, window.Reason)
	}
	var unstamped float64
	counted := false
	for key, n := range window.Delta {
		if name, _ := splitMetricKey(key); name == events.LiveDeliveryUnstampedMetric {
			unstamped, counted = unstamped+n, true
		}
	}
	if !counted {
		return unmeasuredReport(measureLiveUnstamped, unitCount, "no scrape of the window holds "+events.LiveDeliveryUnstampedMetric)
	}
	return measure{ID: measureLiveUnstamped, Value: &unstamped, Unit: unitCount, State: measurePass}
}

const (
	statementSharesTop    = 10
	statementsPartialNote = "partial: pg_stat_statements evicted a statement in the window (dealloc rose)"
)

func statementShareMeasures(in judgeInput) []measure {
	top := in.Statements[:min(len(in.Statements), statementSharesTop)]
	out := make([]measure, 0, len(top))
	for i, s := range top {
		id := fmt.Sprintf("db.statement.%d.time_share", s.QueryID)
		query := clipText(strings.Join(strings.Fields(s.Query), " "))
		if in.StatementsWindowMs == nil || *in.StatementsWindowMs <= 0 {
			out = append(out, unmeasuredReport(id, unitRatio, pgStatementsFileName+" holds no statements_start and statements_end with time between them, "+
				"the whole readings at the window's edges: "+query))
			continue
		}
		total := *in.StatementsWindowMs
		m := diagnostic(id, s.TotalExecTimeIncrease/total, unitRatio)
		m.Basis = &measureBasis{AtOrBelow: int64(math.Round(s.TotalExecTimeIncrease)), Total: int64(math.Round(total))}
		m.Reason = fmt.Sprintf("rank %d: %.0f of the %.0f ms every statement ran in the window (%s's readings at its edges): %s",
			i+1, s.TotalExecTimeIncrease, total, pgStatementsFileName, query)
		if in.StatementsPartial {
			m.Reason += "; " + statementsPartialNote
		}
		out = append(out, m)
	}
	return out
}

func issueListDBMsMeasure(r *dbMsReading) measure {
	const id = "route." + issueListV1Route + ".db_ms_share"
	switch {
	case r == nil:
		return unmeasuredReport(id, unitRatio, "the step holds no "+finalLogPrefix+"<pod>"+finalLogSuffix+", the Dispatch pods' logs the run followed")
	case r.Unstamped > 0:
		return unmeasuredReport(id, unitRatio, fmt.Sprintf("%d of the window's %d request lines give no db_ms", r.Unstamped, r.Lines))
	case r.All == 0:
		return unmeasuredReport(id, unitRatio, fmt.Sprintf("the window's %d request lines give no database time", r.Lines))
	}
	m := diagnostic(id, float64(r.Route)/float64(r.All), unitRatio)
	m.Basis = &measureBasis{AtOrBelow: r.Route, Total: r.All}
	m.Reason = fmt.Sprintf("%d of the %d ms of db_ms the window's %d request lines give, in the Dispatch pods' logs", r.Route, r.All, r.Lines)
	return m
}

func ungated(measures []measure) []measure {
	for i := range measures {
		measures[i].Gated = false
	}
	return measures
}

func liveClientMeasures(c *liveClientFrames, served *servedSeries) []measure {
	if c == nil {
		return nil
	}
	times := c.MsFromCreatedAt
	reason := "no frame of an event created after its socket subscribed reached the replay's live sockets before the window's end"
	if times.N > 0 {
		reason = fmt.Sprintf("%d frames of events created after their socket subscribed that reached the replay's live sockets before the window's end, "+
			"fresh or replayed after a reconnect, an event counted once for each socket that got it, "+
			"timed from created_at (its transaction's start, on Postgres's clock) to the frame's arrival (on the runner's clock); "+
			"live.socket's time starts at the commit, so this one also holds the rest of the transaction, the commit, the network and any skew between the clocks: %s",
			times.N, c.PGClock.text())
	}
	p99 := atMostMeasure("live.client.p99", times.P99/1000, liveDeliveryLimit, unitSeconds)
	out := []measure{diagnostic("live.client.p50", times.P50/1000, unitSeconds), diagnostic("live.client.p95", times.P95/1000, unitSeconds), p99}
	for i := range out {
		if times.N == 0 {
			out[i].Value, out[i].State = nil, measureUnmeasured
		}
		out[i].Reason = reason
	}
	if p99 := &out[2]; p99.State == measurePass && served.lacks(liveDeliveryMetric) {
		why := "no scrape of a Dispatch process holds"
		if served.Declared {
			why = "this build does not serve"
		}
		p99.State = measureUnmeasured
		p99.Reason = "the client's time is within the limit, and it is not yet compared with the server's own time, which " + why + "; " + reason
	}
	return out
}

func (o pgClockOffset) text() string {
	switch {
	case o.AheadS != nil && o.BoundS != nil:
		side := "ahead of"
		if *o.AheadS < 0 {
			side = "behind"
		}
		return fmt.Sprintf("Postgres's clock was %.4f s ± %.4f s %s the runner's", math.Abs(*o.AheadS), *o.BoundS, side)
	case o.Error != "":
		return "Postgres's clock was not read: " + o.Error
	}
	return "Postgres's clock was not read"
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
	for i := range out {
		out[i].Reason = h.edgeReason()
	}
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
	dbMs             dbMsReading
	searchMs         map[string][]int64
	treeFill         []treeFillLine
	calls            callTallies
	noAddress        noAddressReading
	sessions         sessionTally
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
		if line, ok := treeFillLineOf(fields); ok {
			rl.treeFill = append(rl.treeFill, line)
			continue
		}
		if isRecount, at, err := rl.readUpkeepRecountLine(fields); isRecount {
			if err != nil {
				rl.unreadRecount(n, at, err)
			}
			continue
		}
		if batch, ok := outboxSentBatchOf(fields); ok {
			rl.sentBatches = append(rl.sentBatches, batch)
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
		if !in {
			continue
		}
		rl.held = true
		rl.dbMs.add(line, fields)
		rl.calls.addReplayed(line)
		rl.noAddress.add(line)
		rl.sessions.add(line)
		if class.Family != familyNone {
			rl.byFamily[class.Family] = append(rl.byFamily[class.Family], line.ElapsedMS)
			if class.Family == familySearch {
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
	m := measure{ID: id, Unit: unitSeconds, Limit: &l, Comparison: compareAtMost, Gated: true, State: measureUnmeasured, Reason: h.edgeReason()}
	if h.guaranteedCount() <= 0 {
		if m.Reason == "" {
			m.Reason = "no request in the window"
		}
		return m
	}
	atOrBelow := h.atOrBelow(limit)
	lower := max(0, atOrBelow-h.Outside) / (h.Count - min(h.Outside, atOrBelow))
	upper := atOrBelow / (h.Count - min(h.Outside, h.Count-atOrBelow))
	switch {
	case lower >= quantile:
		m.State = measurePass
	case upper < quantile:
		m.State = measureFail
	default:
		m.Reason += "; outside samples can change the percentile verdict"
		return m
	}
	value, _ := h.interpolatedPercentile(quantile)
	m.Value, m.ValueKind = &value, valueInterpolated
	m.Basis = &measureBasis{AtOrBelow: int64(atOrBelow), Total: int64(h.Count)}
	return m
}

type replayFailures struct {
	sent, unanswered, fives, beyond int64
}

func (r replayFailures) reason(serverFives, serverTotal float64) string {
	return fmt.Sprintf("server 5xx: %g of %g requests; replay: %d of %d sent unanswered, %d answered 5xx; client-side failures counted: %d, those beyond the server's 5xx on each route",
		serverFives, serverTotal, r.unanswered, r.sent, r.fives, r.beyond)
}

func loggedFivesByRoute(delta map[string]float64) map[mountedRoute]float64 {
	out := map[mountedRoute]float64{}
	for key, v := range delta {
		name, labels := splitMetricKey(key)
		if name == httpDurationMetric+"_count" && labels["code"] == "5xx" {
			out[mountedRoute{Method: labels["method"], Pattern: labels["route"]}] += v
		}
	}
	return out
}

func (in judgeInput) rumDisabledIn(logged map[mountedRoute]float64) float64 {
	var n float64
	for _, e := range in.Entries {
		n += float64(e.RUMDisabled)
	}
	return min(n, logged[rumForward])
}

func (in judgeInput) replayFailuresOf(keep func(map[string]string) bool, logged map[mountedRoute]float64) (replayFailures, bool) {
	var r replayFailures
	failed := map[mountedRoute]int64{}
	for _, e := range in.Entries {
		if !keep(map[string]string{"method": e.Method, "route": e.Route}) {
			continue
		}
		unanswered := max(0, e.Sent-e.Answered)
		r.sent += e.Sent
		r.unanswered += unanswered
		r.fives += e.FiveXX
		failed[mountedRoute{Method: e.Method, Pattern: e.Route}] += unanswered + e.FiveXX
	}
	for route, n := range failed {
		r.beyond += max(0, n-int64(logged[route]))
	}
	return r, len(failed) > 0
}

func (in judgeInput) errorShareCountingReplay(id string, keep func(map[string]string) bool, limit float64, logged map[mountedRoute]float64) measure {
	r, found := in.replayFailuresOf(keep, logged)
	if !found {
		m := errorShareMeasure(id, in.Window, keep, limit)
		m.Reason = joinReasons(m.Reason, "no mix replay entry sent these routes: the server's 5xx alone are counted")
		return m
	}
	return errorShareCounting(id, in.Window, keep, limit, &r)
}

func errorShareMeasure(id string, window windowSeries, keep func(map[string]string) bool, limit float64) measure {
	return errorShareCounting(id, window, keep, limit, nil)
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

func errorShareCounting(id string, window windowSeries, keep func(map[string]string) bool, limit float64, replay *replayFailures) measure {
	h := window.histogram(httpDurationMetric, keep)
	fives := window.histogram(httpDurationMetric, func(labels map[string]string) bool {
		return keep(labels) && labels["code"] == "5xx"
	})
	l := limit
	m := measure{ID: id, Unit: unitRatio, Limit: &l, Comparison: compareAtMost, Gated: true, State: measureUnmeasured, Reason: h.edgeReason()}
	if h.guaranteedCount() <= 0 && m.Reason == "" {
		m.Reason = "no request in the window"
	}
	disabled := ""
	if window.RUMDisabled > 0 && keep(map[string]string{"method": rumForward.Method, "route": rumForward.Pattern}) {
		fives.Count -= window.RUMDisabled
		fives.Outside = min(fives.Count, fives.Outside)
		disabled = fmt.Sprintf("%g answers %s of %s are no failure and are not among the server's 5xx here: this server has no RUM settings",
			window.RUMDisabled, rumDisabled, mountPattern(rumForward))
	}
	var beyond float64
	if replay != nil {
		beyond = float64(replay.beyond)
		m.Reason = joinReasons(m.Reason, replay.reason(fives.Count, h.Count))
	}
	m.Reason = joinReasons(m.Reason, disabled)
	if h.guaranteedCount() <= 0 {
		return m
	}
	outsideFives := min(h.Outside, fives.Outside)
	outsideOthers := max(0, h.Outside-outsideFives)
	lower := (max(0, fives.Count-outsideFives) + beyond) / (h.Count - outsideFives + beyond)
	upper := (fives.Count + beyond) / (h.Count - outsideOthers + beyond)
	switch {
	case upper <= limit:
		m.State = measurePass
	case lower > limit:
		m.State = measureFail
	default:
		m.Reason = joinReasons(m.Reason, "outside samples can change the error-rate verdict")
		return m
	}
	share := (fives.Count + beyond) / (h.Count + beyond)
	m.Value = &share
	m.Basis = &measureBasis{AtOrBelow: int64(fives.Count + beyond), Total: int64(h.Count + beyond)}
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
	fmt.Fprint(&b, "# Load test report\n\n")
	renderSetAsideFirst(&b, r.Run.SetAside)
	renderAnswerSizesFirst(&b, r.AnswerSizes)
	for _, note := range r.Notes {
		fmt.Fprintf(&b, "Note: %s\n\n", note)
	}
	server := "the server's version is not recorded (meta.json postgres_version)"
	if r.Run.PostgresVersion != "" {
		server = "the server's `" + r.Run.PostgresVersion + "` (meta.json postgres_version)"
	}
	fmt.Fprintf(&b, "PostgreSQL: %s", server)
	if r.Run.DumpServerVersion != "" {
		fmt.Fprintf(&b, "; the dump's `%s` and the copy's `%s` (meta.json copy.postgres.dump_server_version and copy_server_version)",
			r.Run.DumpServerVersion, r.Run.CopyServerVersion)
	}
	fmt.Fprintf(&b, ".\n\nRun %s, image %s, commit %s.\n\n", r.Run.RunID, r.Run.ServerImageDigest, r.Run.ServerCommit)
	fmt.Fprintf(&b, "Harness image %s, commit %s.%s\n\n", cmp.Or(r.Run.HarnessImageRef, "absent"), cmp.Or(r.Run.HarnessCommit, "absent"), r.Run.harnessIdentityNote())
	if s := r.Run.ListsS; s != nil {
		fmt.Fprintf(&b, "The load began %.0f s after loadgen run started, once it had made its lists from the copy (meta.json lists_s).\n\n", *s)
	}
	for _, verdict := range slices.Concat(r.LoadPlan.verdicts(), r.Run.loadVerdicts()) {
		fmt.Fprintf(&b, "**The run sent %s.**\n\n", verdict)
	}
	if r.Production != nil {
		renderProductionMarkdown(&b, *r.Production)
	}
	if r.Run.MixMode != "" {
		fmt.Fprintf(&b, "Mix mode `%s`", r.Run.MixMode)
		if r.Run.CreateProject != "" {
			fmt.Fprintf(&b, ", create project `%s`", r.Run.CreateProject)
		}
		fmt.Fprint(&b, ".")
		if d := r.Run.ListDraws; d != nil && len(d.Routes) > 0 {
			routes := make([]string, len(d.Routes))
			for i, route := range d.Routes {
				routes[i] = "`" + route + "`"
			}
			fmt.Fprintf(&b, " Lists of %s draw each project by its issue count at the copy, as production's access lines record no query", andList(routes))
			if len(d.Largest) > 0 {
				shares := make([]string, len(d.Largest))
				for i, p := range d.Largest {
					shares[i] = fmt.Sprintf("`%s` %.1f%%", p.Project, 100*p.Share)
				}
				fmt.Fprintf(&b, "; the largest take %s of their draws", andList(shares))
			}
			fmt.Fprint(&b, ".")
		}
		if c := r.Run.Callers; c != nil {
			if c.Sessions.Roster {
				fmt.Fprintf(&b, " The run acts as the %d sessions of its roster-sessions.json (loadgen roster-sessions), as the session list's stand-in lists them,", c.Sessions.RunSessions)
			} else {
				fmt.Fprintf(&b, " The run acts as the copy's %d sessions that wrote an event from %s to %s (copy.json census.live_sessions.copy) at each of %d replicas, %d ids cycled to the run's %d sessions,",
					c.Sessions.PerReplica, c.Sessions.From.Format(time.RFC3339), c.Sessions.To.Format(time.RFC3339), c.Sessions.Replicas,
					c.Sessions.PerReplica*c.Sessions.Replicas, c.Sessions.RunSessions)
			}
			fmt.Fprintf(&b, " and as the copy's %d logins with an inbox (public.user_threads), in the run's seeded order: a route's person requests go evenly to the first of them, as many as its line's peers.caller_kinds.user.callers counts, since the mix records how many people call a route and not each one's share.",
				c.People.Logins)
		}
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
		for _, project := range sortedKeys(r.Run.CreatesByProject) {
			fmt.Fprintf(&b, "\nCreates sent to `%s`: %d.\n", project, r.Run.CreatesByProject[project])
		}
		fmt.Fprintln(&b)
	}
	fmt.Fprint(&b, r.Run.Differences.markdown())
	for _, change := range r.Run.MixChanges {
		fmt.Fprintf(&b, "Mix change: `%s`.\n\n", change)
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
		state := string(m.State)
		if !m.Gated {
			state += " (reported)"
		}
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s | %s |\n", m.ID, state, value, limit, basis, strings.ReplaceAll(m.Reason, "|", "\\|"))
	}
	renderLoadPlanMarkdown(&b, r.LoadPlan)
	renderClosesMarkdown(&b, r.Closes)
	renderAnswerSizesMarkdown(&b, r.AnswerSizes)
	renderItemDrawsMarkdown(&b, r.Run.ItemDraws)
	renderSizedReadsMarkdown(&b, r.Run.SizedReads)
	renderRouteCallsMarkdown(&b, r.RouteCalls)
	renderRefusalsMarkdown(&b, r.Refusals)
	renderNotServedMarkdown(&b, r.NotServed)
	renderSearchSlotsMarkdown(&b, r.SearchSlots)
	renderSearchMarkdown(&b, r.Run.Search)
	renderGraphQLPricingMarkdown(&b, r.Run.GraphQLPricing)
	renderFleetMarkdown(&b, r.Fleet)
	renderCPUMarkdown(&b, r.CPU)
	renderArtifactsMarkdown(&b, r.Measures)
	renderLayoutMarkdown(&b, r.Layout)
	renderBackgroundMarkdown(&b, r.Background)
	renderMinutesMarkdown(&b, r.Minutes)
	renderScheduleMarkdown(&b, r.Run.Schedule)
	renderTopUpMarkdown(&b, r.Run.TopUp)
	renderRolloutMarkdown(&b, r.Rollout)
	renderStandInsMarkdown(&b, r.StandIns, r.Measures)
	renderFixturePreparationMarkdown(&b, r.FixturePreparation)
	renderCopyFillMarkdown(&b, r.CopyFill)
	renderDisturbedPodsMarkdown(&b, r.DisturbedPods)
	renderSizingMarkdown(&b, r.Sizing)
	renderFunctionsMarkdown(&b, r.Functions)
	renderDBReadingsMarkdown(&b, r.DBReadings)
	renderSharedBurstMarkdown(&b, r.SharedBurst)
	renderUnservedSeriesMarkdown(&b, r.UnservedSeries)
	renderReadingsMarkdown(&b, r.Readings)
	return b.String()
}

func andList(items []string) string {
	if len(items) < 2 {
		return strings.Join(items, "")
	}
	return strings.Join(items[:len(items)-1], ", ") + " and " + items[len(items)-1]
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
	StatementsWindowMs      *float64                 `json:"statements_window_ms,omitempty"`
	OutboxOldestUnsentMax   *float64                 `json:"outbox_oldest_unsent_max"`
	OutboxBeforeWindow      int                      `json:"outbox_before_window,omitempty"`
	OutboxBeforeWindowMax   *float64                 `json:"outbox_before_window_max,omitempty"`
	LockWaits               *int                     `json:"lock_waits"`
	DiskReadOps             *float64                 `json:"disk_read_ops"`
	DiskWriteOps            *float64                 `json:"disk_write_ops"`
	DBConnectionsMax        *float64                 `json:"database_connections_max,omitempty"`
	CopyMaxConnections      string                   `json:"copy_max_connections,omitempty"`
	RunnerMemory            *runnerMemoryReading     `json:"runner_memory,omitempty"`
	NATSMemory              *natsMemoryReading       `json:"nats_memory,omitempty"`
	TreeFill                *treeFillReading         `json:"tree_fill,omitempty"`
	DiskStalls              *diskStallReadings       `json:"disk_stalls,omitempty"`
	Entries                 []replayEntryCounts      `json:"entries"`
	EntryCodes              map[string]codeTally     `json:"entry_codes,omitempty"`
	AnswerSizes             []routeAnswerSize        `json:"answer_sizes"`
	HourAnswers             *hourAnswers             `json:"hour_answers,omitempty"`
	NoAddress               *noAddressReading        `json:"no_address,omitempty"`
	SendingSessions         *sendingSessionsReading  `json:"sending_sessions,omitempty"`
	RouteCalls              []runRouteCalls          `json:"route_calls,omitempty"`
	IO                      *pgIOWindow              `json:"io,omitempty"`
	HotSet                  *pgHotSet                `json:"hot_set,omitempty"`
	MeaningGraphs           *judgeMeaningGraphs      `json:"meaning_graphs,omitempty"`
	MeaningGraphsUnmeasured string                   `json:"meaning_graphs_unmeasured,omitempty"`
	Void                    *voidReadings            `json:"void,omitempty"`
	SQLProxies              []sqlProxyReading        `json:"sql_proxies,omitempty"`
	ListenerCPU             map[string]cgroupRole    `json:"listener_cpu,omitempty"`
	BaseBuild               bool                     `json:"base_build,omitempty"`
	RequestLineP95          map[routeFamily]float64  `json:"request_line_p95,omitempty"`
	IssueListDBMs           *dbMsReading             `json:"issue_list_db_ms,omitempty"`
	SearchCosts             *searchCostsReading      `json:"search_costs,omitempty"`
	Fleet                   *reportFleet             `json:"fleet,omitempty"`
	GitHubFake              *githubFakeWindow        `json:"github_fake,omitempty"`
	ResultsMix              bool                     `json:"results_mix,omitempty"`
	DeployMix               bool                     `json:"deploy_mix,omitempty"`
	DeployLock              *deployLockReading       `json:"deploy_lock,omitempty"`
	Copy                    *copyFacts               `json:"copy,omitempty"`
	Merges                  *mergesRecord            `json:"merges,omitempty"`
	Load                    *loadFacts               `json:"load,omitempty"`
	SessionTraffic          *sessionTrafficRecord    `json:"session_traffic,omitempty"`
	ProductionPeak          *productionPeak          `json:"production_peak,omitempty"`
	ArtifactsLargestBytes   *int64                   `json:"artifacts_largest_bytes,omitempty"`
	Layout                  *stepLayout              `json:"layout,omitempty"`
	Background              reportBackground         `json:"background"`
	Rollout                 *stepRollout             `json:"rollout,omitempty"`
	Minutes                 []minuteFailures         `json:"minutes,omitempty"`
	StandIns                *stepStandIns            `json:"stand_ins,omitempty"`
	MixDay                  *reportWindow            `json:"mix_day,omitempty"`
	DisturbedPods           *reportDisturbedPods     `json:"disturbed_pods,omitempty"`
	Functions               *pgFunctionsWindow       `json:"database_functions,omitempty"`
	Sizing                  *sizingReadings          `json:"sizing,omitempty"`
	FixturePreparation      *fixturePreparation      `json:"fixture_preparation,omitempty"`
	CopyFill                *copyFillTimes           `json:"copy_fill,omitempty"`
	HubStore                *hubStoreRecord          `json:"hub_store,omitempty"`
	AttributionPasses       *attributionPassesRecord `json:"attribution_passes,omitempty"`
	BusStream               *busStreamReading        `json:"bus_stream,omitempty"`
	CILane                  *ciLaneRecord            `json:"ci_lane,omitempty"`
	Outbox                  *outboxReading           `json:"outbox,omitempty"`
	LiveClient              *liveClientFrames        `json:"live_client,omitempty"`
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
	QueueCount              *pgQueueCount            `json:"queue_count,omitempty"`
	QueueCountStatements    []rankedStatement        `json:"queue_count_statements"`
	RecountStatements       *recountStatements       `json:"recount_statements,omitempty"`
	Writes                  *pgWritesWindow          `json:"writes"`
	StatementsWindowS       float64                  `json:"statements_window_s"`
	LiveDeliveries          *liveDeliveries          `json:"live_deliveries,omitempty"`
	MigrateJobs             []migrateJobRecord       `json:"migrate_jobs,omitempty"`
	Notes                   []string                 `json:"notes,omitempty"`
	PodClocks               *podClockRecord          `json:"pod_clocks,omitempty"`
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
		StatementsWindowMs:      j.StatementsWindowMs,
		OutboxOldestUnsentMax:   j.OutboxOldestUnsentMax,
		OutboxBeforeWindow:      j.OutboxBeforeWindow,
		OutboxBeforeWindowMax:   j.OutboxBeforeWindowMax,
		LockWaits:               j.LockWaits,
		DiskReadOps:             j.DiskReadOps,
		DiskWriteOps:            j.DiskWriteOps,
		DBConnectionsMax:        j.DBConnectionsMax,
		CopyMaxConnections:      j.CopyMaxConnections,
		RunnerMemory:            j.RunnerMemory,
		NATSMemory:              j.NATSMemory,
		TreeFill:                j.TreeFill,
		DiskStalls:              j.DiskStalls,
		Entries:                 j.Entries,
		EntryCodes:              j.EntryCodes,
		AnswerSizes:             j.AnswerSizes,
		HourAnswers:             j.HourAnswers,
		NoAddress:               j.NoAddress,
		SendingSessions:         j.SendingSessions,
		SetAside:                j.Run.SetAside,
		RouteCalls:              j.RouteCalls,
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
		IssueListDBMs:           j.IssueListDBMs,
		SearchCosts:             j.SearchCosts,
		GitHubFake:              j.GitHubFake,
		Measured:                j.Run.Window,
		ResultsMix:              j.ResultsMix,
		DeployMix:               j.DeployMix,
		DeployLock:              j.DeployLock,
		Copy:                    j.Copy,
		Merges:                  j.Merges,
		Load:                    j.Load,
		SessionTraffic:          j.SessionTraffic,
		ProductionPeak:          j.ProductionPeak,
		ArtifactsLargestBytes:   j.ArtifactsLargestBytes,
		Layout:                  j.Layout,
		Background:              j.Background,
		Rollout:                 j.Rollout,
		Minutes:                 j.Minutes,
		StandIns:                j.StandIns,
		MixDay:                  j.MixDay,
		DisturbedPods:           j.DisturbedPods,
		Functions:               j.Functions,
		Sizing:                  j.Sizing,
		HubStore:                j.HubStore,
		AttributionPasses:       j.AttributionPasses,
		BusStream:               j.BusStream,
		CILane:                  j.CILane,
		Outbox:                  j.Outbox,
		LiveClient:              j.LiveClient,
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
		QueueCount:              j.QueueCount,
		QueueCountStatements:    j.QueueCountStatements,
		RecountStatements:       j.RecountStatements,
		Writes:                  j.Writes,
		StatementsWindowS:       j.StatementsWindowS,
		LiveDeliveries:          j.LiveDeliveries,
		CopyFill:                j.CopyFill,
		MigrateJobs:             j.MigrateJobs,
		Notes:                   j.Notes,
		PodClocks:               j.PodClocks,
	}
	for _, c := range []struct{ file, source string }{{podCPUFileName, podCPUSource}, {cloudsqlCPUFileName, cloudsqlCPUSource}} {
		cpu, found, err := readStepFile[podCPUFile](filepath.Join(step, c.file), "database CPU", "a CPU file", true)
		if err != nil {
			return judgeInput{}, reportRun{}, err
		}
		if found {
			if cpu.Source == "" {
				cpu.Source = c.source
			}
			in.CPU, in.CPUFile, in.NodeDisk = &cpu.cloudsqlCPUFile, c.file, cpu.Disk
			break
		}
	}
	in.DBReadings = readStepDBReadings(step)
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
