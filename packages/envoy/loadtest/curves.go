package main

import (
	"cmp"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

type curveSeries struct {
	name           string
	grid           []float64
	bracket        float64
	crits          []int
	voidsStarved   bool
	ownFactorsOnly bool
}

var clusterSeries = &curveSeries{
	name: "cluster", grid: []float64{1, 2, 3, 5, 7, 10}, bracket: 1.0,
	crits: []int{critCommits, critRequests, critDelivery, critCPULimit, critPool, critFailed},
}

var loopSeries = &curveSeries{
	name: "loop", grid: []float64{1, 2, 3, 4, 6, 8, 12, 16, 20}, bracket: 0.5,
	crits:        []int{critCommits, critRequests, critDelivery, critCPULimit, critPool, critFailed, critLost, critCloudSQLCPU},
	voidsStarved: true, ownFactorsOnly: true,
}

var curveSeriesByName = map[string]*curveSeries{clusterSeries.name: clusterSeries, loopSeries.name: loopSeries}

func curveSeriesNames() string {
	return strings.Join(slices.Sorted(maps.Keys(curveSeriesByName)), " or ")
}

type curveKind int

const (
	kindSeries curveKind = iota
	kindControl
	kindHour
	kindDB4
)

type verdict string

const (
	verdictOK   verdict = "ok"
	verdictFail verdict = "FAIL"
	verdictNA   verdict = "n/a"
)

const (
	critCommits = iota
	critRequests
	critDelivery
	critCPULimit
	critPool
	critFailed
	critLost
	critCloudSQLCPU
)

const (
	curveMinCommits     = 0.95
	curveMinRequestOK   = 0.99
	curveMinRequestRate = 0.95
	curveDeliveryP99Ms  = 1000
	clusterBaselineRPS  = 60
	clusterBaselineEPS  = 4
	curveRefineStep     = 0.5
	curveRefineLimit    = 2
)

var passCriteria = []struct{ id, csv, text, when string }{
	{"a", "pass_a_commits", fmt.Sprintf("committed events/s ≥ %g × offered", curveMinCommits), "n/a when offered is 0; FAIL when the commit rows were not read"},
	{"b", "pass_b_requests", fmt.Sprintf("requests 2xx ≥ %g × sent, and sent/s ≥ %g × target", curveMinRequestOK, curveMinRequestRate), "n/a when the target is 0"},
	{"c", "pass_c_delivery", fmt.Sprintf("delivery p99 from arrival ≤ %s ms", num(curveDeliveryP99Ms, 0)), "n/a with no events; FAIL when it was not measured"},
	{"d", "pass_d_cpu_limit", "no container's cores mean ≥ " + fmtFloat(cpuLimitShare) + " × its CPU limit, from cgroup.json, Dispatch's own container among them", "n/a without cgroup.json, which fails (f); FAIL when cgroup.json holds no dispatch role"},
	{"e", "pass_e_pool", "Dispatch's pool acquire waiters p50 = 0", "FAIL when the sampler measured none"},
	{"f", "pass_f_no_failure", "no failed row: no step-failed.json, and cgroup.json present, not failed and holding the dispatch role", ""},
	{"g", "pass_g_lost", "no notification a loop session was owed is lost: every class of events.by_class lost 0", "n/a for a step with no loop session class; a write on the boundary of a session's life is no loss"},
	{"h", "pass_h_cloudsql_cpu", "the Cloud SQL instance's cores mean < " + fmtFloat(cpuLimitShare) + " × its vCPUs, from cloudsql-cpu.json", "n/a without cloudsql-cpu.json, which a step on a database that is not Cloud SQL has none of"},
}

const cpuLimitShare = 0.9

const generatorStarved = 0.7

const (
	failedKindNoSummary = "no summary.json"
	failedKindCgroup    = "cgroup.json failed"
)

type curveStep struct {
	stepData
	dir         string
	noSummary   bool
	factor      float64
	kind        curveKind
	verdicts    []verdict
	overLimit   []string
	lostClasses []string
	cloudsql    *cloudsqlCPUFile
	se          *curveSeries
	void        bool
	voidWhy     string
}

func readCurveStep(se *curveSeries, dir string) (*curveStep, error) {
	cs := &curveStep{dir: dir, se: se}
	_, err := os.Stat(filepath.Join(dir, "summary.json"))
	switch {
	case errors.Is(err, fs.ErrNotExist):
		cs.noSummary = true
		cs.name = filepath.Base(filepath.Clean(dir))
		cs.meta = readMetaFile(dir)
		if cs.cgroup, err = readCgroupFile(dir); err != nil {
			return nil, err
		}
		cs.failedKinds, _ = readFailedKinds(dir)
		cs.failedKinds, cs.failed = append(cs.failedKinds, failedKindNoSummary), true
		f, ok := nameFactor(cs.name)
		if !ok {
			return nil, fmt.Errorf("step %s has no summary.json, and its name gives no factor (<f>x)", dir)
		}
		cs.factor = f
	case err != nil:
		return nil, fmt.Errorf("step %s: %w", dir, err)
	default:
		if cs.stepData, err = readStep(dir); err != nil {
			return nil, err
		}
		cs.factor = se.stepFactor(cs.sum.Config)
	}
	if cs.cloudsql, err = readCloudSQLCPUFile(dir); err != nil {
		return nil, err
	}
	if cs.cgroup != nil && cs.cgroup.Failed && !slices.Contains(cs.failedKinds, stepFailedKindSamplerGap) {
		cs.failedKinds, cs.failed = append(cs.failedKinds, failedKindCgroup), true
	}
	cs.kind = cs.classify()
	cs.judge()
	if err := cs.markVoid(); err != nil {
		return nil, err
	}
	return cs, nil
}

func readCloudSQLCPUFile(dir string) (*cloudsqlCPUFile, error) {
	b, err := os.ReadFile(filepath.Join(dir, "cloudsql-cpu.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("step %s: %w", dir, err)
	}
	var f cloudsqlCPUFile
	if err := json.Unmarshal(b, &f); err != nil {
		return nil, fmt.Errorf("step %s: cloudsql-cpu.json: %w", dir, err)
	}
	if !finite(f.LimitCores) || f.LimitCores <= 0 || !finite(f.CoresMean) {
		return nil, fmt.Errorf("step %s: cloudsql-cpu.json: cores_mean %v of limit_cores %v: no CPU to judge criterion (h) by", dir, f.CoresMean, f.LimitCores)
	}
	return &f, nil
}

func configFactor(c summaryConfig) float64 {
	if c.LoopFactor > 0 {
		return c.LoopFactor
	}
	if c.RequestsPerS > 0 {
		return c.RequestsPerS / clusterBaselineRPS
	}
	return c.EventsPerS / clusterBaselineEPS
}

func (se *curveSeries) stepFactor(c summaryConfig) float64 {
	if se.noOwnFactor(c) {
		return 0
	}
	return configFactor(c)
}

func (se *curveSeries) noOwnFactor(c summaryConfig) bool {
	return se.ownFactorsOnly && c.LoopFactor <= 0
}

func nameFactor(name string) (float64, bool) {
	head, _, ok := strings.Cut(name, "x")
	if !ok {
		return 0, false
	}
	f, err := strconv.ParseFloat(head, 64)
	return f, err == nil && finite(f) && f > 0
}

const seriesPGCPUs = 16

func (s *curveStep) classify() curveKind {
	if c, ok := readStepCopy(s.meta); ok && c.Phase != "" {
		cpus, haveCPUs := c.pgCPUs()
		switch {
		case c.Phase == phaseSoak || s.sum.Config.DurationS >= 3600:
			return kindHour
		case haveCPUs && cpus < seriesPGCPUs:
			return kindDB4
		case c.ReadsOnly || s.droveNoSeriesLoad():
			return kindControl
		}
		return kindSeries
	}
	switch {
	case s.sum.Config.DurationS >= 3600 || strings.HasSuffix(s.name, "-hour"):
		return kindHour
	case strings.HasSuffix(s.name, "-db4"):
		return kindDB4
	case strings.HasSuffix(s.name, "-reads") || s.droveNoSeriesLoad():
		return kindControl
	}
	return kindSeries
}

func (s *curveStep) droveNoSeriesLoad() bool {
	if s.noSummary {
		return false
	}
	return s.sum.Config.EventsPerS == 0 || s.se.noOwnFactor(s.sum.Config)
}

func (s *curveStep) kindName() string {
	switch s.kind {
	case kindControl:
		return "control"
	case kindHour:
		return "hour"
	case kindDB4:
		return "db4"
	}
	if slices.Contains(s.se.grid, s.factor) {
		return "grid"
	}
	return "refinement"
}

func (s *curveStep) judge() {
	v := make([]verdict, len(passCriteria))
	for i := range v {
		v[i] = verdictNA
	}
	s.verdicts = v
	if s.failed {
		v[critFailed] = verdictFail
		return
	}
	check := func(ok bool) verdict {
		if ok {
			return verdictOK
		}
		return verdictFail
	}
	e, q, c := s.sum.Events, s.sum.Requests, s.sum.Config
	if e.OfferedPerS > 0 {
		v[critCommits] = check(!e.commitsUnread() && e.CommittedPerS >= curveMinCommits*e.OfferedPerS)
	}
	if q.TargetPerS > 0 {
		v[critRequests] = check(q.Sent > 0 && float64(q.OK2xx) >= curveMinRequestOK*float64(q.Sent) && q.SentPerS >= curveMinRequestRate*q.TargetPerS)
	}
	if c.EventsPerS > 0 || e.Offered > 0 {
		d := e.DeliveryMsFromArrival
		v[critDelivery] = check(!e.commitsUnread() && d.N > 0 && d.P99 <= curveDeliveryP99Ms)
	}
	if s.cgroup != nil {
		for _, name := range slices.Sorted(maps.Keys(s.cgroup.Roles)) {
			r := s.cgroup.Roles[name]
			if _, cores, limit := r.hottest(); cores != nil && limit != nil && *cores >= cpuLimitShare**limit {
				s.overLimit = append(s.overLimit, name)
			}
		}
		v[critCPULimit] = check(s.sampledDispatch() && len(s.overLimit) == 0)
	}
	if len(e.ByClass) > 0 {
		for _, name := range slices.Sorted(maps.Keys(e.ByClass)) {
			if e.ByClass[name].Lost > 0 {
				s.lostClasses = append(s.lostClasses, name)
			}
		}
		v[critLost] = check(len(s.lostClasses) == 0)
	}
	if s.cloudsql != nil {
		v[critCloudSQLCPU] = check(s.cloudsql.CoresMean < cpuLimitShare*s.cloudsql.LimitCores)
	}
	r := s.sum.Resources
	v[critPool] = check(r != nil && r.PoolAcquireGoroutines.N > 0 && r.PoolAcquireGoroutines.P50 == 0)
	v[critFailed] = check(s.sampledDispatch())
}

func (s *curveStep) sampledDispatch() bool { return len(s.dispatchRoles()) > 0 }

func (s *curveStep) markVoid() error {
	if !s.se.voidsStarved || s.failed {
		return nil
	}
	name := s.sum.Config.GeneratorRole
	switch {
	case name == "":
		s.void, s.voidWhy = true, "the step records no config.generator_role, so nothing says its generator kept up"
		return nil
	case s.cgroup == nil:
		s.void, s.voidWhy = true, fmt.Sprintf("the step has no cgroup.json, so nothing says %s kept up", name)
		return nil
	}
	r := s.role(name)
	if r == nil {
		return fmt.Errorf("step %s: config.generator_role is %q, which cgroup.json holds no role for; its roles are %s",
			s.dir, name, strings.Join(slices.Sorted(maps.Keys(s.cgroup.Roles)), ", "))
	}
	share, ok := limitShare(r)
	switch {
	case !ok:
		s.void, s.voidWhy = true, fmt.Sprintf("cgroup.json gives %s no cores mean against its processors", name)
	case share >= generatorStarved:
		s.void, s.voidWhy = true, fmt.Sprintf("%s at %s of its %s processors", name, num(share, 2), num(*r.LimitCores, 2))
	}
	return nil
}

func (s *curveStep) passes() bool {
	if s.void || s.setAside() {
		return false
	}
	for _, c := range s.se.crits {
		if s.verdicts[c] == verdictFail {
			return false
		}
	}
	return true
}

func (s *curveStep) setAside() bool { return s.sum.SetAside != nil }

func (s *curveStep) tripped() []int {
	var out []int
	for _, c := range s.se.crits {
		if s.verdicts[c] == verdictFail {
			out = append(out, c)
		}
	}
	return out
}

func sortCurveSteps(steps []*curveStep) {
	slices.SortStableFunc(steps, func(a, b *curveStep) int {
		return cmp.Or(cmp.Compare(a.kind, b.kind), cmp.Compare(a.factor, b.factor), strings.Compare(a.name, b.name))
	})
}

type curveCol struct {
	csv, md string
	d       int
	pct     bool
	value   func(s *curveStep) (v float64, ok bool)
}

func (c curveCol) cell(s *curveStep) string {
	if s.failed {
		return "-"
	}
	v, ok := c.value(s)
	if !ok {
		return "-"
	}
	if c.pct {
		return num(100*v, 1) + "%"
	}
	return num(v, c.d)
}

func (c curveCol) csvCell(s *curveStep) string {
	if s.failed {
		return ""
	}
	v, ok := c.value(s)
	if !ok || !finite(v) {
		return ""
	}
	return fmtFloat(v)
}

type curveTable struct {
	title, about             string
	cols                     []curveCol
	commits, cgroup, sampler bool
}

const (
	noCgroupMark  = "(no cgroup.json)"
	noSamplerMark = "(no sampler window)"
)

func fromCommits(get func(eventsSummary) (float64, bool)) func(*curveStep) (float64, bool) {
	return func(s *curveStep) (float64, bool) {
		if s.sum.Events.commitsUnread() {
			return 0, false
		}
		return get(s.sum.Events)
	}
}

func statOf(st stat, f func(stat) float64) (float64, bool) {
	if st.N == 0 {
		return 0, false
	}
	return f(st), true
}

func perS(s *curveStep, n int) (float64, bool) {
	if d := s.sum.Config.DurationS; d > 0 {
		return float64(n) / d, true
	}
	return 0, false
}

func (s *curveStep) role(name string) *cgroupRole {
	if s.cgroup == nil {
		return nil
	}
	r, ok := s.cgroup.Roles[name]
	if !ok {
		return nil
	}
	return &r
}

func (s *curveStep) natsRoles() []cgroupRole {
	if s.cgroup == nil {
		return nil
	}
	return s.cgroup.rolesNamed(s.cgroup.natsRoleNames())
}

func (s *curveStep) dispatchRoles() []cgroupRole {
	if r := s.role(dispatchRoleName); r != nil {
		return []cgroupRole{*r}
	}
	if s.cgroup == nil {
		return nil
	}
	return s.cgroup.rolesNamed(s.cgroup.podRoleNames(dispatchRoleName))
}

func coresSum(of func(*curveStep) []cgroupRole) func(*curveStep) (float64, bool) {
	return func(s *curveStep) (float64, bool) {
		roles := of(s)
		sum := 0.0
		for _, r := range roles {
			if r.CoresMean == nil {
				return 0, false
			}
			sum += *r.CoresMean
		}
		return sum, len(roles) > 0
	}
}

func highestShare(of func(*curveStep) []cgroupRole) func(*curveStep) (float64, bool) {
	return func(s *curveStep) (float64, bool) {
		roles := of(s)
		top := 0.0
		for i := range roles {
			v, ok := limitShare(&roles[i])
			if !ok {
				return 0, false
			}
			top = max(top, v)
		}
		return top, len(roles) > 0
	}
}

func coresMean(name string) func(*curveStep) (float64, bool) {
	return func(s *curveStep) (float64, bool) {
		if r := s.role(name); r != nil && r.CoresMean != nil {
			return *r.CoresMean, true
		}
		return 0, false
	}
}

func coresPeak(name string) func(*curveStep) (float64, bool) {
	return func(s *curveStep) (float64, bool) {
		if r := s.role(name); r != nil && r.CoresPeak5s != nil {
			return *r.CoresPeak5s, true
		}
		return 0, false
	}
}

func limitShare(r *cgroupRole) (float64, bool) {
	if r == nil {
		return 0, false
	}
	_, cores, limit := r.hottest()
	if cores == nil || limit == nil || *limit <= 0 {
		return 0, false
	}
	return *cores / *limit, true
}

func roleShare(name string) func(*curveStep) (float64, bool) {
	return func(s *curveStep) (float64, bool) { return limitShare(s.role(name)) }
}

func mib(b float64) float64 { return b / (1 << 20) }

func activeConns(f func(stat) float64) func(*curveStep) (float64, bool) {
	return func(s *curveStep) (float64, bool) {
		r := s.sum.Resources
		if r == nil || r.PGConnsTotal.N == 0 {
			return 0, false
		}
		sum := 0.0
		for k, st := range r.PGConnsByState {
			if strings.HasPrefix(k, "active") {
				sum += f(st)
			}
		}
		return sum, true
	}
}

func resStat(get func(*resourcesSummary) stat, f func(stat) float64) func(*curveStep) (float64, bool) {
	return func(s *curveStep) (float64, bool) {
		if s.sum.Resources == nil {
			return 0, false
		}
		return statOf(get(s.sum.Resources), f)
	}
}

func memStatsHeap(r *resourcesSummary) stat {
	if r.MemStatsHeapInuseMiB == nil {
		return stat{}
	}
	return *r.MemStatsHeapInuseMiB
}

var (
	colCommitted = curveCol{"events_committed_per_s", "events/s committed", 2, false,
		fromCommits(func(e eventsSummary) (float64, bool) { return e.CommittedPerS, true })}
	colSucceeded = curveCol{"requests_succeeded_per_s", "requests/s succeeded (2xx)", 1, false,
		func(s *curveStep) (float64, bool) { return perS(s, s.sum.Requests.OK2xx) }}
	colSent = curveCol{"requests_sent_per_s", "requests/s sent", 1, false,
		func(s *curveStep) (float64, bool) { return s.sum.Requests.SentPerS, true }}
	colReqP99 = curveCol{"request_ms_p99", "request ms p99", 0, false,
		func(s *curveStep) (float64, bool) { return statOf(s.sum.Requests.LatencyMs, p99) }}
	colArrivalP99 = curveCol{"delivery_ms_from_arrival_p99", "from arrival p99", 0, false,
		fromCommits(func(e eventsSummary) (float64, bool) { return statOf(e.DeliveryMsFromArrival, p99) })}
	colPoolP50 = curveCol{"pool_acquire_waiters_p50", "pool acquire waiters p50", 0, false,
		resStat(func(r *resourcesSummary) stat { return r.PoolAcquireGoroutines }, p50)}
	colDispatchCores = curveCol{"dispatch_cores_mean", "Dispatch cores mean", 2, false, coresSum((*curveStep).dispatchRoles)}
	colPGCores       = curveCol{"postgres_cores_mean", "Postgres cores mean", 2, false, coresMean("postgres")}
	colPGPeak        = curveCol{"postgres_cores_peak_5s", "Postgres cores peak 5 s", 2, false, coresPeak("postgres")}
)

var curveTables = []curveTable{
	{
		title:   "Delivery latency",
		about:   "Milliseconds over the issue-topic receipts of the window's committed writes: from the write's arrival at Dispatch, and from its transaction's commit.",
		commits: true,
		cols: []curveCol{
			{"delivery_ms_from_arrival_p50", "from arrival p50", 0, false,
				fromCommits(func(e eventsSummary) (float64, bool) { return statOf(e.DeliveryMsFromArrival, p50) })},
			colArrivalP99,
			{"delivery_ms_from_commit_p99", "from commit p99", 0, false,
				fromCommits(func(e eventsSummary) (float64, bool) { return statOf(e.DeliveryMsFromCommit, p99) })},
		},
	},
	{
		title:   "Throughput",
		about:   "Per second of the window. Delivered is the issue-topic receipts over the window, and their share of the expected receipts (committed writes × the issue's subscribed sessions). Succeeded is the 2xx responses.",
		commits: true,
		cols: []curveCol{
			{"events_offered_per_s", "events/s offered", 2, false,
				func(s *curveStep) (float64, bool) { return s.sum.Events.OfferedPerS, true }},
			colCommitted,
			{"events_delivered_per_s", "receipts/s delivered", 1, false, func(s *curveStep) (float64, bool) {
				if s.sum.Events.commitsUnread() {
					return 0, false
				}
				return perS(s, s.sum.Events.IssueTopicReceipts)
			}},
			{"delivered_share_of_expected", "delivered share of expected", 0, true,
				fromCommits(func(e eventsSummary) (float64, bool) {
					if e.ExpectedIssueTopicReceipts == 0 {
						return 0, false
					}
					return float64(e.IssueTopicReceipts) / float64(e.ExpectedIssueTopicReceipts), true
				})},
			{"requests_target_per_s", "requests/s target", 1, false,
				func(s *curveStep) (float64, bool) { return s.sum.Requests.TargetPerS, true }},
			colSent,
			colSucceeded,
			colReqP99,
		},
	},
	{
		title:  "CPU",
		about:  "Cores (CPU-seconds per second) over the window from cgroup.json, and each container's mean as a share of its CPU limit. NATS is the sum of the three pods, and its share the highest pod's; so is Dispatch where several of its pods ran at once, with no peak where they have an entry each.",
		cgroup: true,
		cols: []curveCol{
			colDispatchCores,
			{"dispatch_cores_peak_5s", "Dispatch cores peak 5 s", 2, false, coresPeak("dispatch")},
			{"dispatch_limit_share", "Dispatch % of limit", 0, true, highestShare((*curveStep).dispatchRoles)},
			colPGCores,
			{"postgres_limit_share", "Postgres % of limit", 0, true, roleShare("postgres")},
			{"listener_cores_mean", "listener cores mean", 3, false, coresMean("listener")},
			{"listener_limit_share", "listener % of limit", 0, true, roleShare("listener")},
			{"dispatch_listener_cores_mean", "dispatch-listener cores mean", 3, false, coresMean("dispatch-listener")},
			{"dispatch_listener_limit_share", "dispatch-listener % of limit", 0, true, roleShare("dispatch-listener")},
			{"nats_cores_mean", "NATS cores mean (sum)", 3, false, coresSum((*curveStep).natsRoles)},
			{"nats_limit_share_max", "NATS highest pod % of limit", 0, true, highestShare((*curveStep).natsRoles)},
			{"runner_cores_mean", "runner cores mean", 2, false, coresMean("runner")},
			{"runner_limit_share", "runner % of limit", 0, true, roleShare("runner")},
		},
	},
	{
		title:   "Memory",
		about:   fmt.Sprintf("Dispatch's working set (memory.current less inactive_file) over the window's cgroup samples (of several pods in one entry, the mean of all their samples and the highest pod's maximum; blank where each has an entry of its own in cgroup.json), and its Go heap over the heap reads (every %s). Heap live is the in-use bytes of the heap profile (`/debug/pprof/heap`), a sampled estimate of the live heap. MemStats HeapInuse is an older run's heap read, runtime.MemStats HeapInuse from `/debug/pprof/heap?debug=1`: a different metric, in its own columns, so a step shows one pair or the other and the two are never one series.", heapReadEvery),
		cgroup:  true,
		sampler: true,
		cols: []curveCol{
			{"dispatch_working_set_mib_mean", "Dispatch working set mean MiB", 0, false, func(s *curveStep) (float64, bool) {
				if r := s.role("dispatch"); r != nil && r.WorkingSetBytesMean != nil {
					return mib(*r.WorkingSetBytesMean), true
				}
				return 0, false
			}},
			{"dispatch_working_set_mib_max", "Dispatch working set max MiB", 0, false, func(s *curveStep) (float64, bool) {
				if r := s.role("dispatch"); r != nil && r.WorkingSetBytesMax != nil {
					return mib(float64(*r.WorkingSetBytesMax)), true
				}
				return 0, false
			}},
			{"heap_live_mib_p50", "Go heap live p50 MiB (heap profile)", 0, false, resStat(func(r *resourcesSummary) stat { return r.HeapLiveMiB }, p50)},
			{"heap_live_mib_max", "Go heap live max MiB (heap profile)", 0, false, resStat(func(r *resourcesSummary) stat { return r.HeapLiveMiB }, smax)},
			{"memstats_heap_inuse_mib_p50", "MemStats HeapInuse p50 MiB (older run)", 0, false, resStat(memStatsHeap, p50)},
			{"memstats_heap_inuse_mib_max", "MemStats HeapInuse max MiB (older run)", 0, false, resStat(memStatsHeap, smax)},
		},
	},
	{
		title:   "Database connections",
		about:   fmt.Sprintf("Connections to database dispatch in pg_stat_activity, every %s. Active is the sum, over the states whose name starts with `active` (`active|<wait event type>`), of each state's p50 and of each state's max: a bound on the p50 and max of their total, which summary.json does not hold.", sampleInterval),
		sampler: true,
		cols: []curveCol{
			{"postgres_connections_max", "Postgres connections max", 0, false,
				resStat(func(r *resourcesSummary) stat { return r.PGConnsTotal }, smax)},
			{"active_connections_p50", "active connections p50", 0, false, activeConns(p50)},
			{"active_connections_max", "active connections max", 0, false, activeConns(smax)},
		},
	},
	{
		title:  "Database CPU",
		about:  "Postgres's cores over the window from cgroup.json.",
		cgroup: true,
		cols:   []curveCol{colPGCores, colPGPeak},
	},
	{
		title:   "Pool acquire waiters",
		about:   fmt.Sprintf("Dispatch's goroutines waiting in pgx's pool Acquire, every %s unless -goroutine-interval sets longer.", sampleInterval),
		sampler: true,
		cols: []curveCol{
			colPoolP50,
			{"pool_acquire_waiters_max", "pool acquire waiters max", 0, false,
				resStat(func(r *resourcesSummary) stat { return r.PoolAcquireGoroutines }, smax)},
		},
	},
	{
		title: "Commit-order lock",
		about: fmt.Sprintf("The commit-order lock probe (summary.json `commit_order_lock`) samples every %s from %s into the window. If the window is shorter, it samples from the start.", lockProbeInterval, lockProbeDelay),
		cols: []curveCol{
			{"commit_order_lock_waiters_p50", "lock waiters p50", 0, false, lockFigure(func(l lockSummary) float64 { return l.Waiters.P50 })},
			{"commit_order_lock_waiters_max", "lock waiters max", 0, false, lockFigure(func(l lockSummary) float64 { return l.Waiters.Max })},
			{"commit_order_lock_held_share", "time held", 0, true, lockFigure(func(l lockSummary) float64 { return l.HeldFraction })},
		},
	},
}

func lockFigure(f func(lockSummary) float64) func(*curveStep) (float64, bool) {
	return func(s *curveStep) (float64, bool) {
		l := s.sum.CommitOrderLock
		if l.Samples == 0 {
			return 0, false
		}
		return f(l), true
	}
}

type knee struct {
	pass, fail *curveStep
}

func findKnees(series []*curveStep) []knee {
	var out []knee
	var prev *curveStep
	for _, s := range series {
		if s.failed || s.void || s.setAside() {
			continue
		}
		if !s.passes() {
			switch {
			case prev == nil:
				out = append(out, knee{fail: s})
			case prev.passes():
				out = append(out, knee{pass: prev, fail: s})
			}
		}
		prev = s
	}
	return out
}

func refineFactors(se *curveSeries, knees []knee, steps []*curveStep) []float64 {
	var out []float64
	taken := func(f float64) bool {
		return slices.Contains(out, f) || slices.ContainsFunc(steps, func(s *curveStep) bool { return s.factor == f })
	}
	for _, k := range knees {
		if k.pass == nil {
			continue
		}
		lo, hi := k.pass.factor, k.fail.factor
		if hi-lo <= se.bracket {
			continue
		}
		gLo, gHi := lo, hi
		for _, g := range se.grid {
			if g <= lo {
				gLo = g
			}
			if g >= hi {
				gHi = g
				break
			}
		}
		inside := 0
		for _, s := range steps {
			if s.kindName() == "refinement" && s.factor > gLo && s.factor < gHi {
				inside++
			}
		}
		if inside >= curveRefineLimit {
			continue
		}
		mid := math.Round((lo+hi)/(2*curveRefineStep)) * curveRefineStep
		for d := 0.0; mid-d > lo || mid+d < hi; d += curveRefineStep {
			if f := mid + d; f < hi && !taken(f) {
				out = append(out, f)
				break
			}
			if f := mid - d; f > lo && !taken(f) {
				out = append(out, f)
				break
			}
		}
	}
	return out
}

func fmtFloat(f float64) string { return strconv.FormatFloat(f, 'f', -1, 64) }

func runCurves(args []string) error {
	fs := newCommandFlagSet("curves", "", "")
	fs.Usage = func() {
		w := fs.Output()
		_, _ = fmt.Fprintf(w, "usage: loadgen curves -out <dir> [-series %s] <step dir>...\n", strings.ReplaceAll(curveSeriesNames(), " or ", "|"))
		_, _ = fmt.Fprint(w, `
Reads the step directories and writes CURVES.md and curves.csv (measurements and pass
results), KNEES.md (where the series stops passing), and refine.txt (one next factor
per line). With an hour step it also writes TREND.md (measurements over time).

Pass rule: a step passes when no criterion for its series is FAIL.
`)
		for _, series := range []*curveSeries{clusterSeries, loopSeries} {
			_, _ = fmt.Fprintf(w, "The %s series uses", series.name)
			for i, c := range series.crits {
				if i > 0 {
					_, _ = fmt.Fprint(w, ",")
				}
				_, _ = fmt.Fprintf(w, " (%s)", passCriteria[c].id)
			}
			_, _ = fmt.Fprintln(w, ".")
		}
		for _, c := range passCriteria {
			if c.when == "" {
				_, _ = fmt.Fprintf(w, "  (%s) %s\n", c.id, c.text)
			} else {
				_, _ = fmt.Fprintf(w, "  (%s) %s (%s)\n", c.id, c.text, c.when)
			}
		}
		_, _ = fmt.Fprintf(w, "\nCommit-order lock samples in CURVES.md: every %s.\n", lockProbeInterval)
		_, _ = fmt.Fprintf(w, `
A loop step with generator CPU at least %s of capacity or missing generator
measurements is void. Neither a void nor a set-aside step counts as a pass
or a failure.

Knee rule: in factor order, a judged failure after a pass is a knee. So is a
failure at the first judged factor. Control, hour, small-Postgres and failed runs
do not enter the knee series. For each pass/fail bracket wider than %gx (%s)
or %gx (%s), refine.txt proposes an untried factor near the midpoint in %gx
increments, with at most %d refinements per grid bracket.

`, percent(generatorStarved), clusterSeries.bracket, clusterSeries.name, loopSeries.bracket, loopSeries.name, curveRefineStep, curveRefineLimit)
		fs.PrintDefaults()
	}
	out := fs.String("out", "", "the directory that receives CURVES.md, curves.csv, KNEES.md, refine.txt and, with an hour step, TREND.md (required)")
	seriesName := fs.String("series", clusterSeries.name, "the series rule these steps are judged by, "+curveSeriesNames()+": its grid, how narrow a knee's bracket is refined to, the criteria of its Pass table, and whether a starved generator voids a step")
	if err := parseCommandFlags(fs, args); err != nil {
		return err
	}
	if *out == "" || fs.NArg() == 0 {
		fs.Usage()
		return fmt.Errorf("name -out and at least one step directory")
	}
	se := curveSeriesByName[*seriesName]
	if se == nil {
		return fmt.Errorf("-series must be %s, not %q", curveSeriesNames(), *seriesName)
	}
	var steps []*curveStep
	for _, dir := range fs.Args() {
		s, err := readCurveStep(se, dir)
		if err != nil {
			return err
		}
		steps = append(steps, s)
	}
	sortCurveSteps(steps)
	var series []*curveStep
	for _, s := range steps {
		if s.kind == kindSeries {
			series = append(series, s)
		}
	}
	knees := findKnees(series)
	refine := refineFactors(se, knees, steps)

	if err := os.MkdirAll(*out, 0o755); err != nil {
		return err
	}
	files := map[string]string{
		"CURVES.md":  renderCurves(se, steps),
		"KNEES.md":   renderKnees(series, knees),
		"refine.txt": renderRefine(refine),
	}
	csvText, err := renderCurvesCSV(se, steps)
	if err != nil {
		return err
	}
	files["curves.csv"] = csvText
	if trend := renderTrend(steps); trend != "" {
		files["TREND.md"] = trend
	}
	names := slices.Sorted(maps.Keys(files))
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(*out, name), []byte(files[name]), 0o644); err != nil {
			return err
		}
	}
	fmt.Fprintf(os.Stderr, "loadgen curves: wrote %s for %d steps: %d knees, %d refinement steps in refine.txt\n",
		strings.Join(names, ", "), len(steps), len(knees), len(refine))
	return nil
}

func renderRefine(factors []float64) string {
	var b strings.Builder
	for _, f := range factors {
		b.WriteString(fmtFloat(f) + "\n")
	}
	return b.String()
}

func renderCurvesCSV(se *curveSeries, steps []*curveStep) (string, error) {
	var cols []curveCol
	for _, t := range curveTables {
		for _, c := range t.cols {
			if !slices.ContainsFunc(cols, func(x curveCol) bool { return x.csv == c.csv }) {
				cols = append(cols, c)
			}
		}
	}
	header := []string{"step", "factor", "kind", "failed"}
	if se.voidsStarved {
		header = append(header, "void")
	}
	for _, c := range cols {
		header = append(header, c.csv)
	}
	for _, i := range se.crits {
		header = append(header, passCriteria[i].csv)
	}
	var b strings.Builder
	w := csv.NewWriter(&b)
	if err := w.Write(append(header, "passes")); err != nil {
		return "", err
	}
	for _, s := range steps {
		row := []string{s.name, fmtFloat(s.factor), s.kindName(), strings.Join(s.failedKinds, ";")}
		if se.voidsStarved {
			row = append(row, s.voidWhy)
		}
		for _, c := range cols {
			row = append(row, c.csvCell(s))
		}
		for _, i := range se.crits {
			row = append(row, string(s.verdicts[i]))
		}
		result := strconv.FormatBool(s.passes())
		switch {
		case s.setAside():
			result = setAsideWord
		case s.void:
			result = voidWord
		}
		if err := w.Write(append(row, result)); err != nil {
			return "", err
		}
	}
	w.Flush()
	return b.String(), w.Error()
}

func renderCurves(se *curveSeries, steps []*curveStep) string {
	var md markdown
	md.line("# Scaling curves\n")
	md.line("One row per step: the knee series (the grid and refinement steps) in factor order, then the control, the hour and the 4 vCPU database. `-` is a number the step did not measure or that could not be read, never 0.")
	if se.ownFactorsOnly {
		md.line("\nA step's factor is the `config.loop_factor` its run was given (`loadgen run -loop-factor`), since every step of this series offers its own rates. A step whose summary.json carries none drove none of this series' load: it reads factor 0 and is a control row, never a point of the curve.")
	} else {
		md.line("\nA step's factor is its requests/s target ÷ 60 (events/s ÷ 4 without requests).")
		if slices.ContainsFunc(steps, func(s *curveStep) bool { return s.sum.Config.LoopFactor > 0 }) {
			md.line("\nA step whose summary.json carries `config.loop_factor` reads at that factor instead (`loadgen run -loop-factor`): the steps of a series whose every step has its own baseline rates would all read as factor 1 otherwise.")
		}
	}
	if slices.ContainsFunc(steps, func(s *curveStep) bool { return s.failed }) {
		md.line("\n(failed: <kinds>), in every table: the step failed, so its row shows no number. The kinds are step-failed.json's `reasons[].kind` ("+failedKindsText+"; `sampler_gap`: a role went over %s without a good cgroup sample in the window), `%s` (cgroup.json is marked failed) and `%s` (the step directory holds none).",
			seconds(cgroupMaxGap), failedKindCgroup, failedKindNoSummary)
	}
	for _, t := range curveTables {
		curveTableMD(&md, t, steps)
	}
	passTableMD(&md, se, steps)
	controlMD(&md, steps)
	return md.String()
}

func rowLabel(s *curveStep, t curveTable) (label string, unread, noCgroup, noSampler bool) {
	label = s.label()
	if s.failed {
		return label, false, false, false
	}
	unread = t.commits && s.sum.Events.commitsUnread()
	noCgroup = t.cgroup && s.cgroup == nil
	noSampler = t.sampler && s.sum.Resources == nil
	if unread {
		label += " " + commitsUnreadMark
	}
	if noCgroup {
		label += " " + noCgroupMark
	}
	if noSampler {
		label += " " + noSamplerMark
	}
	return label, unread, noCgroup, noSampler
}

func curveTableMD(md *markdown, t curveTable, steps []*curveStep) {
	md.line("\n## %s\n", t.title)
	md.line("%s\n", t.about)
	header := []string{"step", "factor"}
	for _, c := range t.cols {
		header = append(header, c.md)
	}
	md.header(header...)
	var unread, noCgroup, noSampler bool
	for _, s := range steps {
		label, u, c, sm := rowLabel(s, t)
		unread, noCgroup, noSampler = unread || u, noCgroup || c, noSampler || sm
		cells := []string{label, fmtFloat(s.factor)}
		for _, c := range t.cols {
			cells = append(cells, c.cell(s))
		}
		md.row(cells...)
	}
	commitsUnreadNote(md, unread, "its cells from the commit rows", "show")
	if noCgroup {
		md.line("\n%s: the step directory holds no cgroup.json (loadgen cgroup-merge), so its cells from cgroup.json show `-`.", noCgroupMark)
	}
	if noSampler {
		md.line("\n%s: summary.json has no `resources` (the 5 s sampler took fewer than two samples in the window), so its sampler cells show `-`.", noSamplerMark)
	}
}

func passTableMD(md *markdown, se *curveSeries, steps []*curveStep) {
	md.line("\n## Pass\n")
	md.line("The pass rule, each criterion per step. A step passes when no criterion is FAIL. A failed row is judged by (f) alone: the curves take no number from it, so its other criteria are n/a.\n")
	header := []string{"step", "factor"}
	for _, i := range se.crits {
		header = append(header, "("+passCriteria[i].id+")")
	}
	md.header(append(header, "passes")...)
	for _, s := range steps {
		cells := []string{s.label(), fmtFloat(s.factor)}
		for _, i := range se.crits {
			cells = append(cells, string(s.verdicts[i]))
		}
		md.row(append(cells, passWord(s))...)
	}
	md.line("")
	for _, i := range se.crits {
		p := passCriteria[i]
		if p.when == "" {
			md.line("- (%s) %s", p.id, p.text)
		} else {
			md.line("- (%s) %s (%s)", p.id, p.text, p.when)
		}
	}
	voidNoteMD(md, steps)
	setAsideNoteMD(md, steps)
}

func setAsideNoteMD(md *markdown, steps []*curveStep) {
	aside := setAsideSteps(steps)
	if len(aside) == 0 {
		return
	}
	md.line("\n`%s`: nothing shows the step's generator delivered the load the step claims (summary.json `set_aside`): in a second of the window it sent more than %s over that second's schedule, the burst of a generator the box stalled, or it recorded nothing scheduled of a kind the step was to send, which the rule refuses to judge. A set-aside step is neither a pass nor a failure: it ends no knee bracket, and it is run again where the generator keeps, and records, its schedule.", setAsideWord, percent(overScheduleLimit))
	for _, s := range aside {
		md.line("- %s: %s.", s.label(), s.sum.SetAside.Why)
	}
}

func setAsideSteps(steps []*curveStep) []*curveStep {
	var out []*curveStep
	for _, s := range steps {
		if s.setAside() {
			out = append(out, s)
		}
	}
	return out
}

func voidNoteMD(md *markdown, steps []*curveStep) {
	voids := voidSteps(steps)
	if len(voids) == 0 {
		return
	}
	md.line("\n`%s`: the step's files do not show its own generator keeping up — the machine that ran loadgen held a cores mean of %s or more of its processors, or the step recorded nothing of that machine — so the step measures the generator, or nothing at all, rather than Dispatch. A void step is neither a pass nor a failure: it ends no knee bracket, and the deployment runs it again, on a larger generator or with the generator recorded.", voidWord, num(generatorStarved, 2))
	for _, s := range voids {
		md.line("- %s: %s.", s.label(), s.voidWhy)
	}
}

func voidSteps(steps []*curveStep) []*curveStep {
	var out []*curveStep
	for _, s := range steps {
		if s.void {
			out = append(out, s)
		}
	}
	return out
}

const voidWord = "void"

func passWord(s *curveStep) string {
	switch {
	case s.setAside():
		return setAsideWord
	case s.void:
		return voidWord
	}
	return yesNo(s.passes())
}

func yesNo(b bool) string {
	if b {
		return "yes"
	}
	return "no"
}

func beside(steps []*curveStep, s *curveStep) *curveStep {
	for _, x := range steps {
		if x.kind == kindSeries && x.factor == s.factor {
			return x
		}
	}
	return nil
}

func controlMD(md *markdown, steps []*curveStep) {
	md.line("\n## Control\n")
	var reads, db4 [][2]*curveStep
	for _, s := range steps {
		if b := beside(steps, s); b != nil && (s.kind == kindControl || s.kind == kindDB4) {
			if s.kind == kindControl {
				reads = append(reads, [2]*curveStep{b, s})
			} else {
				db4 = append(db4, [2]*curveStep{b, s})
			}
		}
	}
	if len(reads) == 0 {
		md.line("No reads-only control with a knee-series step at its factor.")
	}
	for _, p := range reads {
		md.line("### Requests with and without events at %sx\n", fmtFloat(p[0].factor))
		cols := []curveCol{{md: "events/s offered", d: 2, value: func(s *curveStep) (float64, bool) { return s.sum.Events.OfferedPerS, true }}, colReqP99, colSucceeded}
		pairTableMD(md, p, cols)
		with, okW := colReqP99.value(p[0])
		without, okWo := colReqP99.value(p[1])
		if !p[0].failed && !p[1].failed && okW && okWo && without > 0 {
			md.line("\nWith events, request p99 is %s%% above %s's.", num(100*(with-without)/without, 1), p[1].name)
		}
		md.line("")
	}
	if len(db4) == 0 {
		md.line("No 4 vCPU database step with a knee-series step at its factor.")
	}
	for _, p := range db4 {
		md.line("### %sx on the 4 vCPU database\n", fmtFloat(p[0].factor))
		pairTableMD(md, p, []curveCol{colArrivalP99, colCommitted, colSucceeded, colReqP99, colPGCores, colPGPeak, colDispatchCores, colPoolP50})
		md.line("")
	}
}

func pairTableMD(md *markdown, p [2]*curveStep, cols []curveCol) {
	header := []string{"step"}
	for _, c := range cols {
		header = append(header, c.md)
	}
	md.header(append(header, "passes")...)
	for _, s := range p {
		cells := []string{s.label()}
		for _, c := range cols {
			cells = append(cells, c.cell(s))
		}
		md.row(append(cells, passWord(s))...)
	}
}

func renderKnees(series []*curveStep, knees []knee) string {
	var md markdown
	md.line("# Knees\n")
	names := make([]string, len(series))
	var failed []*curveStep
	for i, s := range series {
		names[i] = s.name
		if s.failed {
			failed = append(failed, s)
		}
	}
	md.line("The knee series is the grid and refinement steps in factor order: %s. A knee is each step that fails a criterion of CURVES.md's Pass table after the previous judged step passed, and the series' first judged step when it fails. A failed step is not judged: it gives no number, so it is neither a knee nor the end of a bracket. The control, hour and 4 vCPU database steps are judged in the Pass table but are not in the series.", mdCell(strings.Join(names, ", ")))
	if len(failed) > 0 {
		md.line("")
		for _, s := range failed {
			md.line("- %sx (step %s): not judged %s.", fmtFloat(s.factor), s.name, failedMark(s.failedKinds))
		}
	}
	if voids := voidSteps(series); len(voids) > 0 {
		md.line("")
		for _, s := range voids {
			md.line("- %sx (step %s): %s (%s): its files do not show its own generator keeping up, so the step measures the generator, or nothing at all, rather than Dispatch. It is neither a pass nor a failure and ends no bracket; run it again, from a larger generator or with the generator recorded.",
				fmtFloat(s.factor), s.name, voidWord, s.voidWhy)
		}
	}
	if aside := setAsideSteps(series); len(aside) > 0 {
		md.line("")
		for _, s := range aside {
			md.line("- %sx (step %s): %s (%s): nothing shows its generator delivered the load the step claims, so it is neither a pass nor a failure and ends no bracket; run it again where the generator keeps, and records, its schedule.",
				fmtFloat(s.factor), s.name, setAsideWord, s.sum.SetAside.Why)
		}
	}
	if len(knees) == 0 {
		md.line("\nNo knee: every judged step of the knee series passes.")
	}
	for _, k := range knees {
		f := k.fail
		md.line("\n## Knee at %sx (step %s)\n", fmtFloat(f.factor), f.label())
		md.line("- Tripped:")
		for _, c := range f.tripped() {
			md.line("  - (%s) %s", passCriteria[c].id, passCriteria[c].text)
		}
		if k.pass == nil {
			md.line("- Bracket: (none, %s): the series' first judged step fails, so no step passed before it.", fmtFloat(f.factor))
		} else {
			md.line("- Bracket: (%s, %s): last passing factor %s (step %s), failing factor %s.", fmtFloat(k.pass.factor), fmtFloat(f.factor),
				fmtFloat(k.pass.factor), k.pass.name, fmtFloat(f.factor))
		}
		md.line("- Measured limit:")
		for _, c := range f.tripped() {
			md.line("  - (%s) %s", passCriteria[c].id, kneeLimit(k, c))
		}
		md.line("- Evidence: %s.", strings.Join(evidence(f.dir), ", "))
	}
	return md.String()
}

const noPassBefore = "no step passed before it"

func kneeLimit(k knee, c int) string {
	f, p := k.fail, k.pass
	both := func(col curveCol, extra string) string {
		s := col.cell(f) + " at " + f.name + extra
		if p == nil {
			return s + "; " + noPassBefore
		}
		return s + ", " + col.cell(p) + " at " + p.name
	}
	switch c {
	case critCommits:
		return "events/s committed: " + both(colCommitted, " (offered "+num(f.sum.Events.OfferedPerS, 2)+")") + "."
	case critRequests:
		return "requests/s succeeded (2xx): " + both(colSucceeded,
			fmt.Sprintf(" (target %s, sent %s)", num(f.sum.Requests.TargetPerS, 1), colSent.cell(f))) + "."
	case critDelivery:
		committed := noPassBefore
		if p != nil {
			committed = colCommitted.cell(p) + " at " + p.name
		}
		return fmt.Sprintf("events/s committed at the last passing step: %s; delivery p99 from arrival at %s: %s ms.", committed, f.name, colArrivalP99.cell(f))
	case critCPULimit:
		var roles []string
		for _, name := range f.overLimit {
			r := f.cgroup.Roles[name]
			pod, cores, limit := r.hottest()
			if pod != "" {
				name += " pod " + pod
			}
			roles = append(roles, fmt.Sprintf("%s at %s of its %s-core limit", name, num(*cores, 2), num(*limit, 2)))
		}
		return fmt.Sprintf("cores mean at %s: %s.", f.name, strings.Join(roles, "; "))
	case critPool:
		return "requests/s sent: " + both(colSent, "") + "; pool acquire waiters p50 at " + f.name + ": " + colPoolP50.cell(f) + "."
	case critLost:
		var classes []string
		for _, name := range f.lostClasses {
			d := f.sum.Events.ByClass[name]
			classes = append(classes, fmt.Sprintf("%s lost %s of the %s receipts it was owed, %s of them on the boundary of a session's life",
				name, num(float64(d.Lost), 0), num(float64(d.Expected), 0), num(float64(d.Boundary), 0)))
		}
		return fmt.Sprintf("notifications lost at %s: %s.", f.name, strings.Join(classes, "; "))
	case critCloudSQLCPU:
		return fmt.Sprintf("the Cloud SQL instance's cores mean at %s: %s of its %s vCPUs.", f.name,
			num(f.cloudsql.CoresMean, 2), num(f.cloudsql.LimitCores, 2))
	}
	return "the step directory holds no cgroup.json."
}

func evidence(dir string) []string {
	var out []string
	for _, name := range []string{"cpu.top.txt", "goroutines.summary.txt", "TABLES.md"} {
		path := filepath.Join(dir, name)
		cell := "`" + path + "`"
		if _, err := os.Stat(path); err != nil {
			cell += " (absent)"
		}
		out = append(out, cell)
	}
	return out
}
