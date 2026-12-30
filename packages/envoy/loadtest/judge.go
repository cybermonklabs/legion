package main

import (
	"bufio"
	"encoding/json"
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

const cpuMinuteCompleteness = 0.90

const measurePoolAcquireFormat = "db.pool.%s.acquire_p99"

type judgeInput struct {
	Window                windowSeries
	Families              []routeClass
	RouteDaily            map[string]int64
	RouteChanged          []string
	ShortEntries          []shortEntry
	CPU                   *cloudsqlCPUFile
	CPUFile               string
	CPUMinutesExpected    int
	Restarts              *podRestarts
	Probe                 []measure
	Unwritten             []measure
	Effects               []measure
	Statements            []rankedStatement
	StatementsPartial     bool
	StatementsWindowMs    *float64
	OutboxOldestUnsentMax *float64
	OutboxBeforeWindow    int
	OutboxBeforeWindowMax *float64
	LockWaits             *int
	DiskReadOps           *float64
	DiskWriteOps          *float64
	NodeDisk              *podDiskReading
	DBConnectionsMax      *float64
	CopyMaxConnections    string
	RunnerMemory          *runnerMemoryReading
	NATSMemory            *natsMemoryReading
	TreeFill              *treeFillReading
	DiskStalls            *diskStallReadings
	Entries               []replayEntryCounts
	AnswerSizes           []routeAnswerSize
	RouteCalls            []runRouteCalls
	Explained             explainedRoutes
	RequestLineP95        map[routeFamily]float64
	IssueListDBMs         *dbMsReading
	SearchCosts           *searchCostsReading
	Fleet                 *reportFleet
	GitHubFake            *githubFakeWindow
	Measured              reportWindow
	ResultsMix            bool
	DeployMix             bool
	DeployLock            *deployLockReading
	Copy                  *copyFacts
	AcceptCopyAge         *acceptedCopyAge
	Merges                *mergesRecord
	Load                  *loadFacts
	Plan                  *mixPlanFile
	ProductionPeak        *productionPeak
	Floors                string
	ArtifactsLargestBytes *int64
	Layout                *stepLayout
	Background            reportBackground
	Rollout               *stepRollout
	Minutes               []minuteFailures
	StandIns              *stepStandIns
	MixDay                *reportWindow
	DisturbedPods         *reportDisturbedPods
	Sizing                *sizingReadings
	FixturePreparation    *fixturePreparation
	CopyFill              *copyFillTimes
	HubStore              *hubStoreRecord
	AttributionPasses     *attributionPassesRecord
	BusStream             *busStreamReading
	CILane                *ciLaneRecord
	Outbox                *outboxReading
	NamedChanges          []heldChange
	LiveClient            *liveClientFrames
	Closes                *mixCloseRecord
	MigrateJobs           []migrateJobRecord
	Vectors               copyVectorsReading
	DBReadings            *reportDBReadings
	Notes                 []string
	PodClocks             *podClockRecord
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
	requestMeasures := func(idOf func(stat string) string, keep func(map[string]string) bool, p95Limit, p99Limit float64, countReplay bool) []measure {
		reason := in.Window.Reason
		if !in.Window.Unmeasured {
			reason = in.shortOf(keep)
		}
		if reason != "" {
			return []measure{unmeasured(idOf("p95"), unitSeconds, p95Limit, reason), unmeasured(idOf("p99"), unitSeconds, p99Limit, reason),
				unmeasured(idOf("5xx_rate"), unitRatio, errorShareLimitFamily, reason)}
		}
		h := in.Window.histogram(httpDurationMetric, keep)
		var share measure
		if countReplay {
			share = in.errorShareCountingReplay(idOf("5xx_rate"), keep, errorShareLimitFamily, logged)
		} else {
			share = errorShareMeasure(idOf("5xx_rate"), in.Window, keep, errorShareLimitFamily)
		}
		return []measure{percentileMeasure(idOf("p95"), h, 0.95, p95Limit), percentileMeasure(idOf("p99"), h, 0.99, p99Limit), share}
	}

	for _, class := range in.Families {
		p95Limit, p99Limit := percentileLimitsFor(class.Family, class.Kind)
		idOf := func(stat string) string { return fmt.Sprintf(measureFamilyIDFormat, class.Family, class.Kind, stat) }
		measures = append(measures, requestMeasures(idOf, keepClass(class), p95Limit, p99Limit, true)...)
	}

	for _, route := range in.judgedRoutes() {
		method, pattern, _ := strings.Cut(route, " ")
		if isArtifactsRoute(method, pattern) {
			continue
		}
		class := classifyRoute(method, pattern)
		p95Limit, p99Limit := percentileLimitsFor(class.Family, class.Kind)
		idOf := func(stat string) string { return fmt.Sprintf(measureRouteIDFormat, method, pattern, stat) }
		measures = append(measures, requestMeasures(idOf, keepRoute(method, pattern), p95Limit, p99Limit, false)...)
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
	measures = append(measures, migrateJobMeasures(in.MigrateJobs)...)
	if in.Copy != nil {
		measures = append(measures, checkStateChangedMeasure(in.Copy))
	}
	measures = append(measures, in.Vectors.measure())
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

	unstamped := float64(in.Window.Unstamped)
	measures = append(measures, measure{ID: measureLiveUnstamped, Value: &unstamped, Unit: unitCount, State: measurePass})

	measures = append(measures, cpuMeasures(in.CPU, in.CPUFile, in.CPUMinutesExpected)...)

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
	if in.Outbox != nil {
		measures = append(measures, outboxMeasures(*in.Outbox)...)
	}
	measures = append(measures, standInMeasures(in)...)
	measures = append(measures, prewindowMeasures(in.Background)...)

	measures = append(measures, in.Effects...)

	measures = append(measures, judgeDiagnostics(in)...)

	measures = append(measures, in.Probe...)
	measures = append(measures, in.Unwritten...)
	measures = withLackedChanges(withSmallAnswers(withStandInAnswers(measures, in.StandIns), in.AnswerSizes), in.NamedChanges)
	return withLighterRoutes(measures, in.comparedRoutes())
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
	for _, s := range in.Statements {
		m := diagnostic(fmt.Sprintf("db.statement.%d.total_exec_time_increase", s.QueryID), s.TotalExecTimeIncrease, "ms")
		if in.StatementsPartial {
			m.Reason = statementsPartialReason
		}
		out = append(out, m)
	}
	out = append(out, statementShareMeasures(in)...)
	out = append(out, issueListDBMsMeasure(in.IssueListDBMs))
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
	out = append(out, searchCostMeasures(in.SearchCosts)...)
	return out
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

const (
	statementSharesTop      = 10
	statementsPartialReason = "partial: pg_stat_statements evicted a statement in the window (dealloc rose)"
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
			m.Reason += "; " + statementsPartialReason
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
	sweeps           []compactionSweepPass
	sweepUnread      string
	sentBatches      []outboxSentBatch
	dbMs             dbMsReading
	searchMs         map[string][]int64
	treeFill         []treeFillLine
	calls            callTallies
	windowStart      time.Time
	windowEnd        time.Time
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
		if batch, ok := outboxSentBatchOf(fields); ok {
			rl.sentBatches = append(rl.sentBatches, batch)
			continue
		}
		line, err := requestLineOf(time.Time{}, fields)
		if err != nil {
			continue
		}
		if !rl.windowStart.IsZero() && (line.At.Before(rl.windowStart) || !line.At.Before(rl.windowEnd)) {
			continue
		}
		rl.dbMs.add(line, fields)
		rl.calls.addReplayed(line)
		if class := classifyRoute(line.Method, line.Route); class.Family != familyNone {
			rl.byFamily[class.Family] = append(rl.byFamily[class.Family], line.ElapsedMS)
			if class.Family == familySearch {
				if rl.searchMs == nil {
					rl.searchMs = map[string][]int64{}
				}
				for _, key := range []string{line.SearchShape, line.Method + " " + line.Route} {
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

func (rl *requestLines) unreadSweep(n int, at time.Time, why error) {
	if rl.sweepUnread != "" {
		return
	}
	where := fmt.Sprintf("line %d", n)
	if !at.IsZero() {
		where += " (at " + at.UTC().Format(time.RFC3339Nano) + ")"
	}
	rl.sweepUnread = where + ", a compaction sweep line, does not read: " + why.Error()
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

func requestLineP95ByFamily(r io.Reader) (map[routeFamily]float64, error) {
	rl := requestLines{byFamily: map[routeFamily][]int64{}}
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
	renderRouteCallsMarkdown(&b, r.RouteCalls)
	renderGraphQLPricingMarkdown(&b, r.Run.GraphQLPricing)
	renderFleetMarkdown(&b, r.Fleet)
	renderCPUMarkdown(&b, r.CPU)
	renderArtifactsMarkdown(&b, r.Measures)
	renderLayoutMarkdown(&b, r.Layout)
	renderBackgroundMarkdown(&b, r.Background)
	renderMinutesMarkdown(&b, r.Minutes)
	renderScheduleMarkdown(&b, r.Run.Schedule)
	renderRolloutMarkdown(&b, r.Rollout)
	renderStandInsMarkdown(&b, r.StandIns, r.Measures)
	renderFixturePreparationMarkdown(&b, r.FixturePreparation)
	renderCopyFillMarkdown(&b, r.CopyFill)
	renderDisturbedPodsMarkdown(&b, r.DisturbedPods)
	renderSizingMarkdown(&b, r.Sizing)
	renderDBReadingsMarkdown(&b, r.DBReadings)
	renderSharedBurstMarkdown(&b, r.SharedBurst)
	renderUnservedSeriesMarkdown(&b, r.UnservedSeries)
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
	Run                   reportRun                `json:"run"`
	Window                windowSeries             `json:"window"`
	Families              []routeClass             `json:"families"`
	RouteDaily            map[string]int64         `json:"route_daily"`
	RouteChanged          []string                 `json:"route_changed,omitempty"`
	ShortEntries          []shortEntry             `json:"short_entries,omitempty"`
	CPUMinutesExpected    int                      `json:"cpu_minutes_expected"`
	Restarts              *podRestarts             `json:"restarts,omitempty"`
	Probe                 []measure                `json:"probe"`
	Unwritten             []measure                `json:"unwritten,omitempty"`
	Effects               []measure                `json:"effects,omitempty"`
	Statements            []rankedStatement        `json:"statements"`
	StatementsPartial     bool                     `json:"statements_partial"`
	StatementsWindowMs    *float64                 `json:"statements_window_ms,omitempty"`
	OutboxOldestUnsentMax *float64                 `json:"outbox_oldest_unsent_max"`
	OutboxBeforeWindow    int                      `json:"outbox_before_window,omitempty"`
	OutboxBeforeWindowMax *float64                 `json:"outbox_before_window_max,omitempty"`
	LockWaits             *int                     `json:"lock_waits"`
	DiskReadOps           *float64                 `json:"disk_read_ops"`
	DiskWriteOps          *float64                 `json:"disk_write_ops"`
	DBConnectionsMax      *float64                 `json:"database_connections_max,omitempty"`
	CopyMaxConnections    string                   `json:"copy_max_connections,omitempty"`
	RunnerMemory          *runnerMemoryReading     `json:"runner_memory,omitempty"`
	NATSMemory            *natsMemoryReading       `json:"nats_memory,omitempty"`
	TreeFill              *treeFillReading         `json:"tree_fill,omitempty"`
	DiskStalls            *diskStallReadings       `json:"disk_stalls,omitempty"`
	Entries               []replayEntryCounts      `json:"entries"`
	AnswerSizes           []routeAnswerSize        `json:"answer_sizes"`
	RouteCalls            []runRouteCalls          `json:"route_calls,omitempty"`
	RequestLineP95        map[routeFamily]float64  `json:"request_line_p95,omitempty"`
	IssueListDBMs         *dbMsReading             `json:"issue_list_db_ms,omitempty"`
	SearchCosts           *searchCostsReading      `json:"search_costs,omitempty"`
	Fleet                 *reportFleet             `json:"fleet,omitempty"`
	GitHubFake            *githubFakeWindow        `json:"github_fake,omitempty"`
	ResultsMix            bool                     `json:"results_mix,omitempty"`
	DeployMix             bool                     `json:"deploy_mix,omitempty"`
	DeployLock            *deployLockReading       `json:"deploy_lock,omitempty"`
	Copy                  *copyFacts               `json:"copy,omitempty"`
	Merges                *mergesRecord            `json:"merges,omitempty"`
	Load                  *loadFacts               `json:"load,omitempty"`
	ProductionPeak        *productionPeak          `json:"production_peak,omitempty"`
	ArtifactsLargestBytes *int64                   `json:"artifacts_largest_bytes,omitempty"`
	Layout                *stepLayout              `json:"layout,omitempty"`
	Background            reportBackground         `json:"background"`
	Rollout               *stepRollout             `json:"rollout,omitempty"`
	Minutes               []minuteFailures         `json:"minutes,omitempty"`
	StandIns              *stepStandIns            `json:"stand_ins,omitempty"`
	MixDay                *reportWindow            `json:"mix_day,omitempty"`
	DisturbedPods         *reportDisturbedPods     `json:"disturbed_pods,omitempty"`
	Sizing                *sizingReadings          `json:"sizing,omitempty"`
	FixturePreparation    *fixturePreparation      `json:"fixture_preparation,omitempty"`
	CopyFill              *copyFillTimes           `json:"copy_fill,omitempty"`
	HubStore              *hubStoreRecord          `json:"hub_store,omitempty"`
	AttributionPasses     *attributionPassesRecord `json:"attribution_passes,omitempty"`
	BusStream             *busStreamReading        `json:"bus_stream,omitempty"`
	CILane                *ciLaneRecord            `json:"ci_lane,omitempty"`
	Outbox                *outboxReading           `json:"outbox,omitempty"`
	LiveClient            *liveClientFrames        `json:"live_client,omitempty"`
	Closes                *mixCloseRecord          `json:"closes,omitempty"`
	MigrateJobs           []migrateJobRecord       `json:"migrate_jobs,omitempty"`
	Vectors               copyVectorsReading       `json:"vectors"`
	Notes                 []string                 `json:"notes,omitempty"`
	PodClocks             *podClockRecord          `json:"pod_clocks,omitempty"`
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
		Window:                j.Window,
		Families:              j.Families,
		RouteDaily:            j.RouteDaily,
		RouteChanged:          j.RouteChanged,
		ShortEntries:          j.ShortEntries,
		CPUMinutesExpected:    j.CPUMinutesExpected,
		Restarts:              j.Restarts,
		Probe:                 j.Probe,
		Unwritten:             j.Unwritten,
		Effects:               j.Effects,
		Statements:            j.Statements,
		StatementsPartial:     j.StatementsPartial,
		StatementsWindowMs:    j.StatementsWindowMs,
		OutboxOldestUnsentMax: j.OutboxOldestUnsentMax,
		OutboxBeforeWindow:    j.OutboxBeforeWindow,
		OutboxBeforeWindowMax: j.OutboxBeforeWindowMax,
		LockWaits:             j.LockWaits,
		DiskReadOps:           j.DiskReadOps,
		DiskWriteOps:          j.DiskWriteOps,
		DBConnectionsMax:      j.DBConnectionsMax,
		CopyMaxConnections:    j.CopyMaxConnections,
		RunnerMemory:          j.RunnerMemory,
		NATSMemory:            j.NATSMemory,
		TreeFill:              j.TreeFill,
		DiskStalls:            j.DiskStalls,
		Entries:               j.Entries,
		AnswerSizes:           j.AnswerSizes,
		RouteCalls:            j.RouteCalls,
		Fleet:                 j.Fleet,
		RequestLineP95:        j.RequestLineP95,
		IssueListDBMs:         j.IssueListDBMs,
		SearchCosts:           j.SearchCosts,
		GitHubFake:            j.GitHubFake,
		Measured:              j.Run.Window,
		ResultsMix:            j.ResultsMix,
		DeployMix:             j.DeployMix,
		DeployLock:            j.DeployLock,
		Copy:                  j.Copy,
		Merges:                j.Merges,
		Load:                  j.Load,
		ProductionPeak:        j.ProductionPeak,
		ArtifactsLargestBytes: j.ArtifactsLargestBytes,
		Layout:                j.Layout,
		Background:            j.Background,
		Rollout:               j.Rollout,
		Minutes:               j.Minutes,
		StandIns:              j.StandIns,
		MixDay:                j.MixDay,
		DisturbedPods:         j.DisturbedPods,
		Sizing:                j.Sizing,
		HubStore:              j.HubStore,
		AttributionPasses:     j.AttributionPasses,
		BusStream:             j.BusStream,
		CILane:                j.CILane,
		Outbox:                j.Outbox,
		LiveClient:            j.LiveClient,
		Closes:                j.Closes,
		FixturePreparation:    j.FixturePreparation,
		CopyFill:              j.CopyFill,
		MigrateJobs:           j.MigrateJobs,
		Vectors:               j.Vectors,
		Notes:                 j.Notes,
		PodClocks:             j.PodClocks,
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
	return in, j.Run, nil
}
