package main

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	httpDurationMetric            = accesslog.RequestDurationMetric
	prioritiesDurationMetric      = accesslog.PrioritiesRequestDurationMetric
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

type judgeInput struct {
	Window                windowSeries
	Families              []routeClass
	RouteDaily            map[string]int64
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
	OutboxOldestUnsentMax *float64
	OutboxBeforeWindow    int
	OutboxBeforeWindowMax *float64
	LockWaits             *int
	DiskReadOps           *float64
	DiskWriteOps          *float64
	Entries               []replayEntryCounts
	RequestLineP95        map[routeFamily]float64
	Fleet                 *reportFleet
	GitHubFake            *githubFakeWindow
	Measured              reportWindow
	ResultsMix            bool
	DeployMix             bool
	DeployLock            *deployLockReading
	Copy                  *copyFacts
	Merges                *mergesRecord
	Load                  *loadFacts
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
	HubStore              *hubStoreRecord
	AttributionPasses     *attributionPassesRecord
	BusStream             *busStreamReading
	CILane                *ciLaneRecord
	NamedChanges          []heldChange
}

type replayEntryCounts struct {
	Entry    string `json:"entry"`
	Offered  int64  `json:"offered"`
	Sent     int64  `json:"sent"`
	Answered int64  `json:"answered"`
	Dropped  int64  `json:"dropped"`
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
			errorShareMeasure(idOf("5xx_rate"), in.Window.Delta, httpDurationMetric, keep, errorShareLimitFamily)}
	}

	for _, class := range in.Families {
		p95Limit, p99Limit := percentileLimitsFor(class.Family, class.Kind)
		idOf := func(stat string) string { return fmt.Sprintf(measureFamilyIDFormat, class.Family, class.Kind, stat) }
		measures = append(measures, requestMeasures(idOf, keepClass(class), p95Limit, p99Limit)...)
	}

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

	seenForms := make(map[[2]string]bool, 4)
	for _, entry := range in.Entries {
		if entry.Offered <= 0 {
			continue
		}
		api, form := prioritiesEntryForm(entry.Entry)
		key := [2]string{api, form}
		if api == "" || seenForms[key] {
			continue
		}
		seenForms[key] = true
		p95Limit, p99Limit := percentileLimitsFor(familyOther, kindRead)
		id95 := fmt.Sprintf(measurePrioritiesIDFormat, api, form, "p95")
		id99 := fmt.Sprintf(measurePrioritiesIDFormat, api, form, "p99")
		id5xx := fmt.Sprintf(measurePrioritiesIDFormat, api, form, "5xx_rate")
		reason := ""
		if in.Window.Unmeasured {
			reason = in.Window.Reason
		} else {
			reason = in.shortOf(func(labels map[string]string) bool {
				otherAPI, otherForm := prioritiesEntryForm(labels["method"] + " " + labels["route"])
				return otherAPI == api && otherForm == form
			})
		}
		if reason != "" {
			measures = append(measures, unmeasured(id95, unitSeconds, p95Limit, reason),
				unmeasured(id99, unitSeconds, p99Limit, reason), unmeasured(id5xx, unitRatio, errorShareLimitFamily, reason))
			continue
		}
		keep := func(labels map[string]string) bool { return labels["api"] == api && labels["form"] == form }
		h := aggregateHistogram(in.Window.Delta, prioritiesDurationMetric, keep)
		measures = append(measures, percentileMeasure(id95, h, 0.95, p95Limit),
			percentileMeasure(id99, h, 0.99, p99Limit),
			errorShareMeasure(id5xx, in.Window.Delta, prioritiesDurationMetric, keep, errorShareLimitFamily))
	}

	measures = append(measures, unmeasuredWhere(resultsMeasures(in), in.shortOf(keepResults))...)
	if in.GitHubFake != nil {
		measures = append(measures, githubBudgetMeasures(in.GitHubFake, in.Measured)...)
	}
	measures = append(measures, unmeasuredWhere(deployMeasures(in), in.shortOf(keepDeploys))...)
	measures = append(measures, hubMeasures(in)...)
	measures = append(measures, loadMeasures(in)...)
	measures = append(measures, artifactsRouteMeasures(in)...)

	all := func(map[string]string) bool { return true }
	switch {
	case in.Window.Unmeasured:
		measures = append(measures, unmeasured(measureErrorsAll5xx, unitRatio, errorShareLimitGlobal, in.Window.Reason))
	case in.shortOf(all) != "":
		measures = append(measures, unmeasured(measureErrorsAll5xx, unitRatio, errorShareLimitGlobal, in.shortOf(all)))
	default:
		measures = append(measures, errorShareMeasure(measureErrorsAll5xx, in.Window.Delta, httpDurationMetric, all, errorShareLimitGlobal))
	}

	for _, path := range events.DeliveryPaths {
		id := fmt.Sprintf(measureLiveP99Format, path)
		if in.Window.Unmeasured {
			measures = append(measures, unmeasured(id, unitSeconds, liveDeliveryLimit, in.Window.Reason))
			continue
		}
		h := aggregateHistogram(in.Window.Delta, liveDeliveryMetric, keepDeliveryPath(path))
		measures = append(measures, percentileMeasure(id, h, 0.99, liveDeliveryLimit))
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
	measures = append(measures, standInMeasures(in)...)
	measures = append(measures, prewindowMeasures(in.Background)...)

	measures = append(measures, in.Effects...)

	measures = append(measures, judgeDiagnostics(in)...)

	measures = append(measures, in.Probe...)
	measures = append(measures, in.Unwritten...)
	return withLackedChanges(withStandInAnswers(measures, in.StandIns), in.NamedChanges)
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
	if in.DiskReadOps != nil {
		out = append(out, diagnostic("db.disk.read_ops", *in.DiskReadOps, unitCount))
	}
	if in.DiskWriteOps != nil {
		out = append(out, diagnostic("db.disk.write_ops", *in.DiskWriteOps, unitCount))
	}
	for _, s := range in.Statements {
		m := diagnostic(fmt.Sprintf("db.statement.%d.total_exec_time_increase", s.QueryID), s.TotalExecTimeIncrease, "ms")
		if in.StatementsPartial {
			m.Reason = "partial: pg_stat_statements evicted a statement in the window (dealloc rose)"
		}
		out = append(out, m)
	}
	for _, e := range in.Entries {
		for _, c := range []struct {
			suffix string
			value  int64
		}{{"offered", e.Offered}, {"sent", e.Sent}, {"answered", e.Answered}, {"dropped", e.Dropped}} {
			out = append(out, diagnostic(fmt.Sprintf("replay.%s.%s", e.Entry, c.suffix), float64(c.value), unitCount))
		}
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
	sweeps           []compactionSweepPass
	sweepUnread      string
	sentBatches      []outboxSentBatch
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
		if batch, ok := outboxSentBatchOf(fields); ok {
			rl.sentBatches = append(rl.sentBatches, batch)
			continue
		}
		line, err := requestLineOf(time.Time{}, fields)
		if err != nil {
			continue
		}
		if class := classifyRoute(line.Method, line.Route); class.Family != familyNone {
			rl.byFamily[class.Family] = append(rl.byFamily[class.Family], line.ElapsedMS)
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

func prioritiesEntryForm(entry string) (api, form string) {
	route, rawQuery, _ := strings.Cut(entry, "?")
	switch route {
	case "GET /api/v1/priorities":
		query, _ := url.ParseQuery(rawQuery)
		return accesslog.PrioritiesV1.Label(), accesslog.PrioritiesForm(query.Get("summary") == "true").Label()
	case "GET /api/v2/priorities":
		query, _ := url.ParseQuery(rawQuery)
		if limit, err := strconv.Atoi(query.Get("limit")); len(query["limit"]) != 1 || err != nil || limit != 0 {
			return accesslog.PrioritiesV2.Label(), accesslog.PrioritiesFull.Label()
		}
		for _, value := range query["include"] {
			if slices.Contains(strings.Split(value, ","), "fault_issues") {
				return accesslog.PrioritiesV2.Label(), accesslog.PrioritiesFull.Label()
			}
		}
		return accesslog.PrioritiesV2.Label(), accesslog.PrioritiesSummary.Label()
	default:
		return "", ""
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

func errorShareMeasure(id string, delta map[string]float64, metric string, keep func(map[string]string) bool, limit float64) measure {
	total := aggregateHistogram(delta, metric, keep).Count
	fives := aggregateHistogram(delta, metric, func(labels map[string]string) bool {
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
	renderScheduleMarkdown(&b, r.Run.Schedule)
	renderRolloutMarkdown(&b, r.Rollout)
	renderStandInsMarkdown(&b, r.StandIns, r.Measures)
	renderFixturePreparationMarkdown(&b, r.FixturePreparation)
	renderDisturbedPodsMarkdown(&b, r.DisturbedPods)
	renderSizingMarkdown(&b, r.Sizing)
	return b.String()
}

const judgeInputFile = "judge-input.json"

type judgeInputJSON struct {
	Run                   reportRun                `json:"run"`
	Window                windowSeries             `json:"window"`
	Families              []routeClass             `json:"families"`
	RouteDaily            map[string]int64         `json:"route_daily"`
	ShortEntries          []shortEntry             `json:"short_entries,omitempty"`
	CPUMinutesExpected    int                      `json:"cpu_minutes_expected"`
	Restarts              *podRestarts             `json:"restarts,omitempty"`
	Probe                 []measure                `json:"probe"`
	Unwritten             []measure                `json:"unwritten,omitempty"`
	Effects               []measure                `json:"effects,omitempty"`
	Statements            []rankedStatement        `json:"statements"`
	StatementsPartial     bool                     `json:"statements_partial"`
	OutboxOldestUnsentMax *float64                 `json:"outbox_oldest_unsent_max"`
	OutboxBeforeWindow    int                      `json:"outbox_before_window,omitempty"`
	OutboxBeforeWindowMax *float64                 `json:"outbox_before_window_max,omitempty"`
	LockWaits             *int                     `json:"lock_waits"`
	DiskReadOps           *float64                 `json:"disk_read_ops"`
	DiskWriteOps          *float64                 `json:"disk_write_ops"`
	Entries               []replayEntryCounts      `json:"entries"`
	RequestLineP95        map[routeFamily]float64  `json:"request_line_p95,omitempty"`
	Fleet                 *reportFleet             `json:"fleet,omitempty"`
	GitHubFake            *githubFakeWindow        `json:"github_fake,omitempty"`
	ResultsMix            bool                     `json:"results_mix,omitempty"`
	DeployMix             bool                     `json:"deploy_mix,omitempty"`
	DeployLock            *deployLockReading       `json:"deploy_lock,omitempty"`
	Copy                  *copyFacts               `json:"copy,omitempty"`
	Merges                *mergesRecord            `json:"merges,omitempty"`
	Load                  *loadFacts               `json:"load,omitempty"`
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
	HubStore              *hubStoreRecord          `json:"hub_store,omitempty"`
	AttributionPasses     *attributionPassesRecord `json:"attribution_passes,omitempty"`
	BusStream             *busStreamReading        `json:"bus_stream,omitempty"`
	CILane                *ciLaneRecord            `json:"ci_lane,omitempty"`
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
		MixDay:                j.MixDay,
		DisturbedPods:         j.DisturbedPods,
		Sizing:                j.Sizing,
		HubStore:              j.HubStore,
		AttributionPasses:     j.AttributionPasses,
		BusStream:             j.BusStream,
		CILane:                j.CILane,
		FixturePreparation:    j.FixturePreparation,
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
	return in, j.Run, nil
}
