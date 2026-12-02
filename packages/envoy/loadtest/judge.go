package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

// loadgen judge reads a run's four series from each Dispatch process (metrics.go's sampler), the
// clone's CPU (cloudsqlcpu.go) and its statements (pgstats.go), and writes the report of named
// measures (K5, report.go): a verdict per family and kind, per route of more than 1,000 requests a
// day, the global error rate, live delivery, the database's CPU and the pod restarts, each gated,
// and the probe lines of Part E. It exits 0 when every gated measure passes, 1 naming each that
// fails, 2 naming each that is unmeasured and none fails (reportExit).

// httpDurationMetric, poolAcquireMetric and liveDeliveryMetric are the three histograms the judge
// reads, and oldestUnsentMetric the gauge; the server's own names (internal/dispatch).
const (
	httpDurationMetric = accesslog.RequestDurationMetric
	poolAcquireMetric  = store.PoolAcquireMetric
	liveDeliveryMetric = events.LiveDeliveryMetric
)

// routeDailyJudged is the requests a day a route needs in the mix's source day to be judged on its
// own, above which (strictly) it gets its own measure.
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

// cpuMinuteCompleteness is the share of a window's minutes Cloud Monitoring must have answered for
// the CPU to be judged; a window with fewer is unmeasured.
const cpuMinuteCompleteness = 0.90

// judgeInput is what the judge decides a run's measures from: the window's summed series, the
// (family, kind) the mix drove and the routes of more than 1,000 a day it judges alone, the
// clone's CPU over the window, the pod restarts, and Part E's probe lines.
type judgeInput struct {
	Window             windowSeries
	Families           []routeClass
	RouteDaily         map[string]int64
	CPU                *cloudsqlCPUFile
	CPUMinutesExpected int
	PodRestarts        int
	Probe              []measure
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
	unmeasured := func(id, unit string, limit float64) measure {
		l := limit
		return measure{ID: id, Unit: unit, Limit: &l, Comparison: compareAtMost, Gated: true, State: measureUnmeasured, Reason: in.Window.Reason}
	}

	// Per family and kind: p95, p99 and the family's 5xx share.
	for _, class := range in.Families {
		p95Limit, p99Limit := percentileLimitsFor(class.Family, class.Kind)
		id95 := fmt.Sprintf(measureFamilyIDFormat, class.Family, class.Kind, "p95")
		id99 := fmt.Sprintf(measureFamilyIDFormat, class.Family, class.Kind, "p99")
		if in.Window.Unmeasured {
			measures = append(measures, unmeasured(id95, unitSeconds, p95Limit), unmeasured(id99, unitSeconds, p99Limit))
			continue
		}
		h := aggregateHistogram(in.Window.Delta, httpDurationMetric, keepClass(class))
		measures = append(measures,
			percentileMeasure(id95, h, 0.95, p95Limit),
			percentileMeasure(id99, h, 0.99, p99Limit))
	}
	// One 5xx-share measure per family the mix drove.
	for _, family := range distinctFamilies(in.Families) {
		id := fmt.Sprintf("family.%s.5xx_rate", family)
		if in.Window.Unmeasured {
			measures = append(measures, unmeasured(id, unitRatio, errorShareLimitFamily))
			continue
		}
		measures = append(measures, errorShareMeasure(id, in.Window.Delta, keepFamily(family), errorShareLimitFamily))
	}

	// Per route of more than 1,000 a day in the mix's source day.
	for _, route := range sortedKeys(in.RouteDaily) {
		if in.RouteDaily[route] <= routeDailyJudged {
			continue
		}
		method, pattern, _ := strings.Cut(route, " ")
		class := classifyRoute(method, pattern)
		p95Limit, p99Limit := percentileLimitsFor(class.Family, class.Kind)
		id95 := fmt.Sprintf(measureRouteIDFormat, method, pattern, "p95")
		id99 := fmt.Sprintf(measureRouteIDFormat, method, pattern, "p99")
		if in.Window.Unmeasured {
			measures = append(measures, unmeasured(id95, unitSeconds, p95Limit), unmeasured(id99, unitSeconds, p99Limit))
			continue
		}
		h := aggregateHistogram(in.Window.Delta, httpDurationMetric, keepRoute(method, pattern))
		measures = append(measures,
			percentileMeasure(id95, h, 0.95, p95Limit),
			percentileMeasure(id99, h, 0.99, p99Limit))
	}

	// The global 5xx rate.
	if in.Window.Unmeasured {
		measures = append(measures, unmeasured(measureErrorsAll5xx, unitRatio, errorShareLimitGlobal))
	} else {
		measures = append(measures, errorShareMeasure(measureErrorsAll5xx, in.Window.Delta, func(map[string]string) bool { return true }, errorShareLimitGlobal))
	}

	// Live delivery, socket and bus.
	for _, path := range []events.DeliveryPath{events.DeliveredSocket, events.DeliveredBus} {
		id := measureLiveSocketP99
		if path == events.DeliveredBus {
			id = measureLiveBusP99
		}
		if in.Window.Unmeasured {
			measures = append(measures, unmeasured(id, unitSeconds, liveDeliveryLimit))
			continue
		}
		h := aggregateHistogram(in.Window.Delta, liveDeliveryMetric, func(labels map[string]string) bool { return labels["path"] == string(path) })
		measures = append(measures, percentileMeasure(id, h, 0.99, liveDeliveryLimit))
	}
	// The unstamped total, a diagnostic.
	unstamped := float64(in.Window.Unstamped)
	measures = append(measures, measure{ID: measureLiveUnstamped, Value: &unstamped, Unit: unitCount, State: measurePass})

	// The clone's CPU.
	measures = append(measures, cpuMeasures(in.CPU, in.CPUMinutesExpected)...)

	// Pod restarts.
	restarts := float64(in.PodRestarts)
	restartLimit := 0.0
	restartState := measurePass
	if in.PodRestarts > 0 {
		restartState = measureFail
	}
	measures = append(measures, measure{ID: measurePodsRestarts, Value: &restarts, Unit: unitCount, Limit: &restartLimit, Comparison: compareAtMost, Gated: true, State: restartState})

	// Part E's probe lines.
	measures = append(measures, in.Probe...)
	return measures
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

// distinctFamilies are the families of classes, in the order they first appear.
func distinctFamilies(classes []routeClass) []routeFamily {
	var out []routeFamily
	for _, c := range classes {
		if !slices.Contains(out, c.Family) {
			out = append(out, c.Family)
		}
	}
	return out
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

// cpuMeasures are db.cpu.p95_1m and db.cpu.max_1m: the clone's CPU over the window, unmeasured
// when no file was read or fewer than 90% of the window's minutes were.
func cpuMeasures(cpu *cloudsqlCPUFile, minutesExpected int) []measure {
	p95Limit, maxLimit := cpuP95Limit, cpuMaxLimit
	unmeasured := func(reason string) []measure {
		return []measure{
			{ID: measureDBCPUP95, Unit: unitRatio, Limit: &p95Limit, Comparison: compareAtMost, Gated: true, State: measureUnmeasured, Reason: reason},
			{ID: measureDBCPUMax, Unit: unitRatio, Limit: &maxLimit, Comparison: compareAtMost, Gated: true, State: measureUnmeasured, Reason: reason},
		}
	}
	switch {
	case cpu == nil:
		return unmeasured("no Cloud SQL CPU was read")
	case minutesExpected > 0 && float64(cpu.Samples) < cpuMinuteCompleteness*float64(minutesExpected):
		return unmeasured(fmt.Sprintf("the window held %d of %d minutes, below 90%%", cpu.Samples, minutesExpected))
	}
	return []measure{
		atMostMeasure(measureDBCPUP95, cpu.UtilizationP95, p95Limit, unitRatio),
		atMostMeasure(measureDBCPUMax, cpu.UtilizationMax, maxLimit, unitRatio),
	}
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

// renderReportMarkdown writes REPORT.md: the run's identity and a table of its measures, each with
// its state, value, limit and basis.
func renderReportMarkdown(r report) string {
	var b strings.Builder
	fmt.Fprintf(&b, "# Load test report\n\nRun %s, image %s, commit %s.\n\n", r.Run.RunID, r.Run.ServerImageDigest, r.Run.ServerCommit)
	fmt.Fprintln(&b, "| measure | state | value | limit | basis |")
	fmt.Fprintln(&b, "| --- | --- | --- | --- | --- |")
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
		fmt.Fprintf(&b, "| %s | %s | %s | %s | %s |\n", m.ID, m.State, value, limit, basis)
	}
	return b.String()
}

func runJudge(args []string) error {
	fs := flag.NewFlagSet("judge", flag.ExitOnError)
	step := fs.String("step", "", "the step directory holding the sampler's series, the CPU and the probe report (required)")
	out := fs.String("out", "", "where report.json and REPORT.md are written (default <step>)")
	fs.Usage = func() {
		fmt.Fprintln(fs.Output(), "usage: loadgen judge -step <step dir> [-out <dir>]")
		fmt.Fprintln(fs.Output(), "Reads the run's four series, the clone's CPU and the probe report from the step and writes")
		fmt.Fprintln(fs.Output(), "report.json and REPORT.md; exits 0 all pass, 1 naming each fail, 2 naming each unmeasured.")
		fs.PrintDefaults()
	}
	_ = fs.Parse(args)
	switch {
	case fs.NArg() > 0:
		return fmt.Errorf("unexpected argument %q", fs.Arg(0))
	case *step == "":
		return errors.New("-step is required: the step directory the run wrote its series into")
	}
	if *out == "" {
		*out = *step
	}
	in, run, err := readJudgeInput(*step)
	if err != nil {
		return err
	}
	measures := runJudgeMeasures(in)
	rep := report{Schema: reportSchema, Run: run, Measures: measures}
	rep.Run.FamiliesVersion = familiesVersion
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
	log := newLogger("judge")
	switch code {
	case exitAllPass:
		log.Printf("every gated measure passed; wrote %s", filepath.Join(*out, reportFile))
	case exitFailed:
		for _, id := range named {
			log.Printf("FAIL %s", id)
		}
	case exitUnmeasured:
		for _, id := range named {
			log.Printf("UNMEASURED %s", id)
		}
	}
	if code != exitAllPass {
		os.Exit(code)
	}
	return nil
}

// judgeInputFile is the assembled input a run writes into the step directory for the judge: the
// window's series, the families the mix drove, the routes of more than 1,000 a day, the pod
// restarts and the probe lines. The CPU is cloudsql-cpu.json beside it.
const judgeInputFile = "judge-input.json"

// judgeInputJSON is judgeInputFile on disk, with the report's run identity.
type judgeInputJSON struct {
	Run                reportRun        `json:"run"`
	Window             windowSeries     `json:"window"`
	Families           []routeClass     `json:"families"`
	RouteDaily         map[string]int64 `json:"route_daily"`
	CPUMinutesExpected int              `json:"cpu_minutes_expected"`
	PodRestarts        int              `json:"pod_restarts"`
	Probe              []measure        `json:"probe"`
}

// readJudgeInput reads judge-input.json and cloudsql-cpu.json from step into a judgeInput.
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
		Window:             j.Window,
		Families:           j.Families,
		RouteDaily:         j.RouteDaily,
		CPUMinutesExpected: j.CPUMinutesExpected,
		PodRestarts:        j.PodRestarts,
		Probe:              j.Probe,
	}
	if cpuBytes, err := os.ReadFile(filepath.Join(step, "cloudsql-cpu.json")); err == nil {
		var cpu cloudsqlCPUFile
		if err := json.Unmarshal(cpuBytes, &cpu); err != nil {
			return judgeInput{}, reportRun{}, fmt.Errorf("cloudsql-cpu.json is not a CPU file: %w", err)
		}
		in.CPU = &cpu
	}
	return in, j.Run, nil
}

// judgeLimitBuckets exposes metrics.LimitBuckets to the judge's test of its limits.
var judgeLimitBuckets = metrics.LimitBuckets
