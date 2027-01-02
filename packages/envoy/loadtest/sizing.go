package main

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

var memoryQuantitySuffixes = []struct {
	suffix string
	factor float64
}{
	{"Ki", 1 << 10}, {"Mi", 1 << 20}, {"Gi", 1 << 30}, {"Ti", 1 << 40},
	{"k", 1e3}, {"K", 1e3}, {"M", 1e6}, {"G", 1e9}, {"T", 1e12},
}

func parseMemoryQuantity(q string) (float64, error) {
	q = strings.TrimSpace(q)
	for _, s := range memoryQuantitySuffixes {
		if n, ok := strings.CutSuffix(q, s.suffix); ok {
			v, err := strconv.ParseFloat(n, 64)
			return v * s.factor, err
		}
	}
	return strconv.ParseFloat(q, 64)
}

const (
	sizingCPUShare = 0.6
	sizingMaxSurge = 1
)

const (
	instanceMaxConnections = 2000
	otherDatabasesReserve  = 544
	postgresReservedConns  = 3
	otherDispatchProcConns = 4
	dispatchShareConns     = instanceMaxConnections - otherDatabasesReserve - postgresReservedConns
	instanceDispatchBudget = dispatchShareConns - otherDispatchProcConns
)

const cgroupDispatchContainer = "envoy-dispatch"

const rolesBootMessage = "dispatch: roles"

var rolesBootPoolKeys = []string{"shared", "rooms", "room_appends", "compaction", "event_horizon", "outbox", "text_trees", "leases"}

const (
	sizingMemoryShare = 0.8
	sizingMemoryStep  = 256 << 20
)

var sizingRule = fmt.Sprintf("Replicas: the fewest pods whose CPU requests hold the role's p95 minute of CPU at %.0f%% of them, "+
	"ceil(p95 cores / (%.1f × the pod's CPU request)). Autoscaler: the minimum is those replicas, the target %.0f%% CPU, and the maximum "+
	"the fewest pods that hold the role's highest minute at their requests with one pod lost, ceil(highest cores / request) + 1, never "+
	"below the minimum. Memory: a role fits where its largest pod's highest minute of working set is at most %.0f%% of its pods' memory "+
	"limit (the containers' memory.max) and none of its server containers was killed for memory or restarted in the window; where the "+
	"share alone is over, the pod size is the least whole %d MiB that holds that minute at %.0f%%, and where a container was killed or "+
	"restarted the report says why the readings give no size. Pool sizes: the run's, as each pod's `%s` boot line names them, at which "+
	"the run met the API families' limits or did not, as the families say. Connections: the measured role peak counts the pools' open "+
	"connections alone; sizing demand is each pod's boot ceiling times its pods at the worst roll, independent of that measurement. Worst roll (INFRA-7287): "+
	"each role at its autoscaler maximum N rolls with 2N + %d pods holding connections (N new, %d surge, N old in their grace period), "+
	"and the roles' connections together are at most max_connections %d less the other databases' %d, PostgreSQL's %d reserved and the "+
	"other Dispatch processes' %d: %d. The counts are for production only from a run of R21's: the data at ten times, the planned load of "+
	"%d agents, one peak hour, and the background work at ten times.",
	sizingCPUShare*100, sizingCPUShare, sizingCPUShare*100, sizingMemoryShare*100, sizingMemoryStep>>20, sizingMemoryShare*100,
	rolesBootMessage, sizingMaxSurge, sizingMaxSurge,
	instanceMaxConnections, otherDatabasesReserve, postgresReservedConns, otherDispatchProcConns, instanceDispatchBudget, tenfoldLiveSessions)

type sizingReadings struct {
	Roles []sizingRoleReading `json:"roles"`
}

type sizingRoleReading struct {
	Deployment        string              `json:"deployment"`
	Roles             []string            `json:"roles"`
	Replicas          int                 `json:"replicas"`
	CPU               string              `json:"cpu"`
	Memory            string              `json:"memory"`
	Minutes           int                 `json:"minutes"`
	MinutesExpected   int                 `json:"minutes_expected"`
	CPUCoresP95       *float64            `json:"cpu_cores_p95"`
	CPUCoresMax       *float64            `json:"cpu_cores_max"`
	MemoryBytesP95    *float64            `json:"memory_bytes_p95"`
	MemoryBytesMax    *float64            `json:"memory_bytes_max"`
	MemoryLimitBytes  *float64            `json:"memory_limit_bytes"`
	Restarts          *int                `json:"restarts"`
	OOMKills          *int                `json:"oom_kills"`
	ConnectionsMax    *float64            `json:"connections_max"`
	ConnectionsPerPod *int                `json:"connections_per_pod"`
	PoolSizes         map[string]int      `json:"pool_sizes,omitempty"`
	Pools             []sizingPoolReading `json:"pools"`
	PoolPods          []string            `json:"pool_pods,omitempty"`
	AcquireUnmeasured string              `json:"acquire_unmeasured,omitempty"`
	Pods              []sizingPodReading  `json:"pods,omitempty"`
	BusiestPod        *sizingPodReading   `json:"busiest_pod,omitempty"`
	sizingThrottling
	Gaps []string `json:"gaps,omitempty"`
}

type sizingPodReading struct {
	Pod              string   `json:"pod"`
	Minutes          int      `json:"minutes"`
	CPUCoresP95      *float64 `json:"cpu_cores_p95"`
	CPUCoresMax      *float64 `json:"cpu_cores_max"`
	CPULimitCores    *float64 `json:"cpu_limit_cores"`
	CPUP95OfLimit    *float64 `json:"cpu_p95_of_limit"`
	MemoryBytesMax   *float64 `json:"memory_bytes_max"`
	MemoryLimitBytes *float64 `json:"memory_limit_bytes"`
	sizingThrottling
}

type sizingThrottling struct {
	ThrottledS       *float64 `json:"throttled_s"`
	ThrottledPeriods *float64 `json:"throttled_periods"`
	CPUPeriods       *float64 `json:"cpu_periods"`
}

type sizingPoolReading struct {
	Pool             string   `json:"pool"`
	Size             *float64 `json:"size"`
	InUseP99         *float64 `json:"in_use_p99"`
	InUseMax         *float64 `json:"in_use_max"`
	AcquireP99       *float64 `json:"acquire_p99_s"`
	AcquireMax       *float64 `json:"acquire_max_s"`
	AcquireAboveLast bool     `json:"acquire_above_last_bucket,omitempty"`
	AcquireEdges     string   `json:"acquire_edges,omitempty"`
}

func sizingReadingsOf(step string, layout *stepLayout, procs []dispatchProcess, ws, we time.Time, restarts *podRestarts) (*sizingReadings, error) {
	if layout == nil || layout.Layout != layoutSplit {
		return nil, nil
	}
	podDeployment := map[string]string{}
	for _, p := range layout.Pods {
		podDeployment[p.Pod] = p.Deployment
	}
	var samples map[string]*roleSamples
	samplesPath := filepath.Join(step, "cgroup.jsonl")
	if _, err := os.Stat(samplesPath); err == nil {
		samples, err = readCgroupSamplesBy(samplesPath, ws, we, we, func(s *cgroupSample) string {
			if s.Deployment == "" || s.Container != cgroupDispatchContainer {
				return ""
			}
			return s.Deployment + "\x00" + s.Pod
		})
		if err != nil {
			return nil, err
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	out := &sizingReadings{}
	for _, d := range layout.Deployments {
		role := sizingRoleReading{Deployment: d.Name, Roles: d.Roles, Replicas: d.Replicas, CPU: d.CPU, Memory: d.Memory,
			MinutesExpected: int(we.Sub(ws) / time.Minute)}
		if d.Replicas == 0 {
			role.AcquireUnmeasured = "no pod of this Deployment ran in this window"
			role.Gaps = append(role.Gaps, role.AcquireUnmeasured)
			out.Roles = append(out.Roles, role)
			continue
		}
		if samples == nil {
			role.Gaps = append(role.Gaps, "the step holds no cgroup.jsonl, so CPU and memory were not read")
		} else {
			readRoleCgroup(&role, samples, layout.Pods, procs, ws, we)
		}
		var mine []dispatchProcess
		for _, p := range procs {
			if podDeployment[p.Pod] == d.Name {
				mine = append(mine, p)
			}
		}
		if len(mine) == 0 {
			role.AcquireUnmeasured = "no scraped process names a pod of this Deployment, so its pools were not read"
			role.Gaps = append(role.Gaps, role.AcquireUnmeasured)
		} else {
			readRolePools(&role, mine, ws, we)
		}
		if err := readRoleBootLines(&role, step, layout.Pods); err != nil {
			return nil, err
		}
		readRoleRestarts(&role, restarts, layout.Pods)
		out.Roles = append(out.Roles, role)
	}
	return out, nil
}

type sizingPod struct {
	sizingPodReading
	in, good     []cgroupSample
	prev         []int
	minutes      []*cgroupMinute
	began, ended time.Time
	missing      []time.Time
}

func (p *sizingPod) sampledIn(from, to time.Time) bool {
	return slices.ContainsFunc(p.in, func(s cgroupSample) bool { return !s.At.Before(from) && s.At.Before(to) })
}

func (p *sizingPod) ranIn(from, to time.Time) bool {
	return p.began.Before(to) && !p.ended.Before(from)
}

func newSizingPod(name string, rs *roleSamples, inLayout bool, procs []dispatchProcess, ws, we time.Time) sizingPod {
	p := sizingPod{sizingPodReading: sizingPodReading{Pod: name}, began: ws, ended: we}
	if rs != nil {
		p.in, p.good, p.prev = rs.series()
	}
	p.minutes = cgroupMinutes(p.good, p.prev, ws, we)
	startKnown, endKnown := !inLayout, !inLayout
	var seen []time.Time
	for _, s := range slices.Concat(p.in, p.good) {
		seen = append(seen, s.At)
	}
	for _, proc := range procs {
		if proc.Pod != name {
			continue
		}
		if !proc.StartTime.IsZero() {
			startKnown, seen = true, append(seen, proc.StartTime)
		}
		endKnown = proc.Ended
		for _, s := range proc.Scrapes {
			if s.Series != nil {
				seen = append(seen, s.At)
			}
		}
	}
	if len(seen) == 0 {
		return p
	}
	if startKnown {
		p.began = slices.MinFunc(seen, time.Time.Compare)
	}
	if endKnown {
		p.ended = slices.MaxFunc(seen, time.Time.Compare)
	}
	return p
}

func roleSizingPods(deployment string, samples map[string]*roleSamples, layoutPods []layoutPod, procs []dispatchProcess, ws, we time.Time) []sizingPod {
	inLayout := map[string]bool{}
	for _, p := range layoutPods {
		if p.Deployment == deployment {
			inLayout[p.Pod] = true
		}
	}
	names := maps.Clone(inLayout)
	for key, rs := range samples {
		if d, pod, _ := strings.Cut(key, "\x00"); d == deployment && len(rs.in) > 0 {
			names[pod] = true
		}
	}
	var pods []sizingPod
	for _, name := range sortedKeys(names) {
		pods = append(pods, newSizingPod(name, samples[deployment+"\x00"+name], inLayout[name], procs, ws, we))
	}
	return pods
}

func readRoleCgroup(role *sizingRoleReading, samples map[string]*roleSamples, layoutPods []layoutPod, procs []dispatchProcess, ws, we time.Time) {
	pods := roleSizingPods(role.Deployment, samples, layoutPods, procs, ws, we)
	if !slices.ContainsFunc(pods, func(p sizingPod) bool { return len(p.in) > 0 }) {
		role.Gaps = append(role.Gaps, "cgroup.jsonl holds no sample of this Deployment's "+cgroupDispatchContainer+" containers in the window")
		return
	}
	for i := range pods {
		pods[i].readLimits()
		if limit := pods[i].MemoryLimitBytes; limit != nil && (role.MemoryLimitBytes == nil || *limit > *role.MemoryLimitBytes) {
			role.MemoryLimitBytes = limit
		}
	}
	if role.MemoryLimitBytes == nil {
		role.Gaps = append(role.Gaps, "no sample of this Deployment's "+cgroupDispatchContainer+" containers states a memory.max, so its pods' memory limit was not read")
	}
	var cores, memory []float64
	for m := range role.MinutesExpected {
		from := ws.Add(time.Duration(m) * time.Minute)
		to := from.Add(time.Minute)
		total, largest, broken, whole := 0.0, 0.0, false, true
		for i := range pods {
			p := &pods[i]
			sampled := p.sampledIn(from, to)
			switch {
			case p.minutes[m] != nil:
				total += p.minutes[m].Cores
				largest = max(largest, p.minutes[m].WorkingSetBytesMean)
			case sampled || p.ranIn(from, to):
				broken, whole = broken || sampled, false
				p.missing = append(p.missing, from)
			}
		}
		if largest > 0 && !broken {
			memory = append(memory, largest)
			if whole {
				cores = append(cores, total)
			}
		}
	}
	role.Minutes = len(cores)
	if role.Minutes < role.MinutesExpected {
		role.Gaps = append(role.Gaps, minutesGap(role, pods))
	}
	role.CPUCoresP95, role.CPUCoresMax = p95AndMax(cores)
	role.MemoryBytesP95, role.MemoryBytesMax = p95AndMax(memory)
	for i := range pods {
		pods[i].readCPU()
	}
	readRoleThrottling(role, pods, ws, we)
	for i := range pods {
		role.Pods = append(role.Pods, pods[i].sizingPodReading)
	}
	role.BusiestPod = busiestPod(role.Pods)
}

func minutesGap(role *sizingRoleReading, pods []sizingPod) string {
	gap := fmt.Sprintf("%d of the window's %d minutes have no reading of every pod, so the role's CPU leaves them out", role.MinutesExpected-role.Minutes, role.MinutesExpected)
	var lacking []string
	for _, p := range pods {
		if len(p.missing) > 0 {
			lacking = append(lacking, p.Pod+" has none in "+minuteSpans(p.missing))
		}
	}
	if len(lacking) > 0 {
		gap += ": " + strings.Join(lacking, "; ") + " (UTC)"
	}
	return gap
}

func minuteSpans(minutes []time.Time) string {
	var spans []string
	for i := 0; i < len(minutes); i++ {
		span := minutes[i].UTC().Format("15:04")
		from := i
		for i+1 < len(minutes) && minutes[i+1].Sub(minutes[i]) == time.Minute {
			i++
		}
		if i > from {
			span += " to " + minutes[i].UTC().Format("15:04")
		}
		spans = append(spans, span)
	}
	return strings.Join(spans, ", ")
}

func p95AndMax(values []float64) (p95, highest *float64) {
	if len(values) == 0 {
		return nil, nil
	}
	slices.Sort(values)
	return new(nearestRank(values, 0.95)), new(values[len(values)-1])
}

func (p *sizingPod) readLimits() {
	for _, s := range p.in {
		if limit, err := strconv.ParseFloat(s.MemoryMax, 64); err == nil && limit > 0 && (p.MemoryLimitBytes == nil || limit > *p.MemoryLimitBytes) {
			p.MemoryLimitBytes = new(limit)
		}
		if limit := cpuMaxCores(s.CPUMax); limit != nil {
			p.CPULimitCores = limit
		}
	}
}

func (p *sizingPod) readCPU() {
	var cores, memory []float64
	for _, m := range p.minutes {
		if m != nil {
			cores, memory = append(cores, m.Cores), append(memory, m.WorkingSetBytesMean)
		}
	}
	p.Minutes = len(cores)
	p.CPUCoresP95, p.CPUCoresMax = p95AndMax(cores)
	_, p.MemoryBytesMax = p95AndMax(memory)
	if p.CPUCoresP95 != nil && p.CPULimitCores != nil {
		p.CPUP95OfLimit = new(*p.CPUCoresP95 / *p.CPULimitCores)
	}
}

func busiestPod(pods []sizingPodReading) *sizingPodReading {
	var busiest *sizingPodReading
	for i := range pods {
		p := &pods[i]
		if p.CPUCoresP95 == nil {
			continue
		}
		if busiest == nil || cmp.Or(compareFloats(p.CPUP95OfLimit, busiest.CPUP95OfLimit), compareFloats(p.CPUCoresP95, busiest.CPUCoresP95)) > 0 {
			busiest = p
		}
	}
	return busiest
}

func compareFloats(a, b *float64) int {
	switch {
	case a == nil && b == nil:
		return 0
	case a == nil:
		return -1
	case b == nil:
		return 1
	}
	return cmp.Compare(*a, *b)
}

func readRoleThrottling(role *sizingRoleReading, pods []sizingPod, ws, we time.Time) {
	const noSpan = "its good samples do not span the window"
	var gaps []string
	for i := range pods {
		p := &pods[i]
		rise := func(good []cgroupSample, value func(*cgroupSample) int64) *float64 {
			if len(good) == 0 {
				return nil
			}
			from, to := ws, we
			if p.began.After(ws) {
				from = good[0].At
			}
			if p.ended.Before(we) {
				to = good[len(good)-1].At
			}
			if v, ok := counterBetween(good, counterPrev(good), from, to, value); ok {
				return new(v)
			}
			return nil
		}
		if usec := rise(p.good, throttledUsec); usec != nil {
			p.ThrottledS = new(*usec / 1e6)
		} else {
			gaps = append(gaps, "the throttled time of "+p.Pod+": "+noSpan)
		}
		counted := slices.DeleteFunc(slices.Clone(p.good), func(s cgroupSample) bool { return s.Periods == nil || s.Throttled == nil })
		p.CPUPeriods, p.ThrottledPeriods = rise(counted, cpuPeriods), rise(counted, throttledPeriods)
		switch {
		case p.CPUPeriods != nil:
		case len(p.good) > 0 && len(counted) == 0:
			gaps = append(gaps, "the throttled periods of "+p.Pod+": its samples hold no nr_periods and nr_throttled")
		default:
			gaps = append(gaps, "the throttled periods of "+p.Pod+": "+noSpan)
		}
	}
	role.Gaps = append(role.Gaps, gaps...)
	sum := func(of func(*sizingPod) *float64) *float64 {
		total := 0.0
		for i := range pods {
			v := of(&pods[i])
			if v == nil {
				return nil
			}
			total += *v
		}
		return &total
	}
	role.ThrottledS = sum(func(p *sizingPod) *float64 { return p.ThrottledS })
	role.ThrottledPeriods = sum(func(p *sizingPod) *float64 { return p.ThrottledPeriods })
	role.CPUPeriods = sum(func(p *sizingPod) *float64 { return p.CPUPeriods })
}

func readRoleRestarts(role *sizingRoleReading, restarts *podRestarts, pods []layoutPod) {
	role.Restarts, role.OOMKills = nil, nil
	if restarts == nil || restarts.Unread != "" {
		role.Gaps = append(role.Gaps, "the run holds no complete pod listing at the window's start and end, so its restarts and OOM kills are not known")
		return
	}
	n, oom := 0, 0
	for _, c := range restarts.Containers {
		if c.Container != cgroupDispatchContainer || !slices.ContainsFunc(pods, func(p layoutPod) bool { return p.Pod == c.Pod && p.Deployment == role.Deployment }) {
			continue
		}
		n += c.Restarts
		if c.Reason == oomKilledReason {
			oom += c.Restarts
		}
	}
	if n == 0 && slices.ContainsFunc(restarts.Gone, func(gone string) bool {
		return slices.ContainsFunc(pods, func(p layoutPod) bool { return p.Pod == gone && p.Deployment == role.Deployment })
	}) {
		role.Gaps = append(role.Gaps, "a pod of this role was gone before its final status was read, so its restarts and OOM kills in the window are not known")
		return
	}
	role.Restarts, role.OOMKills = new(n), new(oom)
}

func sizingPoolName(name string) string {
	switch name {
	case "requests":
		return "shared"
	case "room-appends":
		return "room appends"
	case "listen":
		return "listener"
	case "leases":
		return "lease"
	case "relay":
		return "delivery relay"
	case "horizon":
		return "event horizon"
	case "text-trees":
		return "display tree fill"
	case "github-graphql-bulk":
		return "GitHub bulk GraphQL"
	case "github-graphql-targeted":
		return "GitHub targeted GraphQL"
	default:
		return name
	}
}

func readRolePools(role *sizingRoleReading, procs []dispatchProcess, ws, we time.Time) {
	inUse := map[string][]float64{}
	size := map[string]float64{}
	type openAt struct {
		at   time.Time
		open float64
	}
	var opens [][]openAt
	var moments []time.Time
	openGap := false
	for _, p := range procs {
		var mine []openAt
		for _, s := range p.Scrapes {
			if s.Series == nil || s.At.Before(ws) || s.At.After(we) {
				continue
			}
			open, held := 0.0, false
			for key, v := range s.Series {
				name, labels := splitMetricKey(key)
				pool := sizingPoolName(labels["pool"])
				switch name {
				case poolInUseGauge:
					inUse[pool] = append(inUse[pool], v)
				case poolMaxGauge:
					size[pool] = max(size[pool], v)
				case poolOpenGauge:
					open, held = open+v, true
				}
			}
			if held {
				mine = append(mine, openAt{s.At, open})
				moments = append(moments, s.At)
			} else {
				openGap = true
			}
		}
		if len(mine) == 0 {
			openGap = true
		}
		opens = append(opens, mine)
	}
	if len(inUse) == 0 {
		role.Gaps = append(role.Gaps, "no scrape holds the pool gauges ("+poolInUseGauge+"), so the pools' connections in use were not read")
	}
	var connectionsMax *float64
	for _, at := range moments {
		total := 0.0
		complete := true
		for _, mine := range opens {
			i := slices.IndexFunc(mine, func(o openAt) bool { return o.at.After(at) }) - 1
			if i == -2 {
				i = len(mine) - 1
			}
			if i >= 0 && at.Sub(mine[i].at) <= 2*judgeScrapeInterval {
				total += mine[i].open
			}
			if i < 0 || at.Sub(mine[i].at) > 2*judgeScrapeInterval {
				complete = false
			}
		}
		if complete && (connectionsMax == nil || total > *connectionsMax) {
			connectionsMax = new(total)
		}
	}
	if openGap || connectionsMax == nil {
		role.Gaps = append(role.Gaps, "the peak of the pools' open connections is unmeasured: not every process scrape holds "+poolOpenGauge)
	} else {
		role.ConnectionsMax = connectionsMax
	}

	window := sampleWindow(ws, we, procs, judgeScrapeInterval)
	if window.Unmeasured {
		role.AcquireUnmeasured = "the acquire waits are unmeasured: " + window.Reason
		role.Gaps = append(role.Gaps, role.AcquireUnmeasured)
	}
	for _, p := range procs {
		if !slices.Contains(role.PoolPods, p.Pod) {
			role.PoolPods = append(role.PoolPods, p.Pod)
		}
	}
	slices.Sort(role.PoolPods)
	pools := map[string]bool{}
	for p := range inUse {
		pools[p] = true
	}
	for _, p := range distinctLabel(window.Delta, poolAcquireMetric+"_count", "pool") {
		pools[sizingPoolName(p)] = true
	}
	for _, name := range sortedKeys(pools) {
		reading := sizingPoolReading{Pool: name}
		if v, ok := size[name]; ok {
			reading.Size = new(v)
		}
		if xs := slices.Sorted(slices.Values(inUse[name])); len(xs) > 0 {
			reading.InUseP99, reading.InUseMax = new(nearestRank(xs, 0.99)), new(xs[len(xs)-1])
		}
		if !window.Unmeasured {
			h := window.histogram(poolAcquireMetric, func(labels map[string]string) bool { return sizingPoolName(labels["pool"]) == name })
			if reading.AcquireEdges = h.edgeReason(); reading.AcquireEdges != "" {
				role.Gaps = append(role.Gaps, name+" acquire waits: "+reading.AcquireEdges)
			}
			if p99, ok := h.interpolatedPercentile(0.99); ok {
				reading.AcquireP99 = new(p99)
				reading.AcquireMax, reading.AcquireAboveLast = highestWaitBound(h)
			}
		}
		role.Pools = append(role.Pools, reading)
	}
}

func highestWaitBound(h seriesHist) (*float64, bool) {
	below, lastFinite := 0.0, math.NaN()
	top, above, found := 0.0, false, false
	for _, b := range h.Buckets {
		if b.count > below {
			found = true
			top, above = b.le, false
			if math.IsInf(b.le, 1) {
				top, above = lastFinite, true
			}
		}
		below = b.count
		if !math.IsInf(b.le, 1) {
			lastFinite = b.le
		}
	}
	if !found || math.IsNaN(top) {
		return nil, false
	}
	return new(top), above
}

func readRoleBootLines(role *sizingRoleReading, step string, pods []layoutPod) error {
	var missing []string
	for _, p := range pods {
		if p.Deployment != role.Deployment {
			continue
		}
		connections, sizes, found, err := readRolesBootLine(filepath.Join(step, finalLogPrefix+p.Pod+finalLogSuffix))
		if err != nil {
			return err
		}
		if !found {
			missing = append(missing, p.Pod)
			continue
		}
		if role.ConnectionsPerPod == nil || connections > *role.ConnectionsPerPod {
			role.ConnectionsPerPod = new(connections)
		}
		if role.PoolSizes == nil {
			role.PoolSizes = sizes
		}
	}
	if len(missing) > 0 {
		role.Gaps = append(role.Gaps, "no "+rolesBootMessage+" boot line in the log of "+strings.Join(missing, ", "))
	}
	return nil
}

func readRolesBootLine(path string) (connections int, sizes map[string]int, found bool, err error) {
	f, err := openStepLog(path)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil, false, nil
	} else if err != nil {
		return 0, nil, false, err
	}
	defer func() { _ = f.Close() }()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<16), 1<<20)
	for sc.Scan() {
		text := sc.Text()
		if !strings.Contains(text, rolesBootMessage) {
			continue
		}
		fields, err := parseLineFields(strings.TrimSpace(text))
		if err != nil {
			continue
		}
		values := map[string]string{}
		for _, f := range fields {
			values[f.Key] = f.Value
		}
		if values["msg"] != rolesBootMessage {
			continue
		}
		connections, err := strconv.Atoi(values["connections"])
		if err != nil {
			return 0, nil, false, fmt.Errorf("%s: the %s line names no whole connections count: %q", path, rolesBootMessage, values["connections"])
		}
		sizes := map[string]int{}
		for _, key := range rolesBootPoolKeys {
			if n, err := strconv.Atoi(values[key]); err == nil {
				sizes[key] = n
			}
		}
		return connections, sizes, true, nil
	}
	if err := sc.Err(); err != nil {
		return 0, nil, false, fmt.Errorf("%s: %w", path, err)
	}
	return 0, nil, false, nil
}

type reportSizing struct {
	Reason                 string             `json:"reason,omitempty"`
	Rule                   string             `json:"rule,omitempty"`
	Run                    *sizingRun         `json:"run,omitempty"`
	NamedChanges           []heldChange       `json:"named_changes,omitempty"`
	Roles                  []reportSizingRole `json:"roles,omitempty"`
	DatabaseConnectionsMax *float64           `json:"database_connections_max,omitempty"`
	Families               []sizingFamily     `json:"families,omitempty"`
	FamiliesPass           bool               `json:"families_pass"`
	WorstRoll              *sizingWorstRoll   `json:"worst_roll,omitempty"`
}

type sizingRun struct {
	CopyMultiple        int               `json:"copy_multiple"`
	CopyMultipleRule    string            `json:"copy_multiple_rule,omitempty"`
	RateMultiple        float64           `json:"rate_multiple"`
	PlannedRateMultiple float64           `json:"planned_rate_multiple,omitempty"`
	MixHour             string            `json:"mix_hour,omitempty"`
	BusiestHour         int               `json:"busiest_hour"`
	Window              reportWindow      `json:"window"`
	BackgroundMultiple  *float64          `json:"background_multiple"`
	Conditions          []sizingCondition `json:"conditions"`
	ForProduction       bool              `json:"for_production"`
}

type sizingCondition struct {
	Condition string `json:"condition"`
	Met       bool   `json:"met"`
	Detail    string `json:"detail"`
}

type reportSizingRole struct {
	sizingRoleReading
	CPURequestCores  *float64 `json:"cpu_request_cores"`
	CPUP95OfRequests *float64 `json:"cpu_p95_of_requests"`
	Replicas         *int     `json:"production_replicas"`
	AutoscalerMin    *int     `json:"autoscaler_min"`
	AutoscalerMax    *int     `json:"autoscaler_max"`
	MemoryShare      *float64 `json:"memory_share"`
	MemoryFits       *bool    `json:"memory_fits"`
	MemoryPodSize    string   `json:"memory_pod_size,omitempty"`
	MemoryWhy        string   `json:"memory_why,omitempty"`
	RollPods         *int     `json:"roll_pods"`
	RollConnections  *int     `json:"roll_connections"`
}

type sizingFamily struct {
	ID     string       `json:"id"`
	State  measureState `json:"state"`
	Reason string       `json:"reason,omitempty"`
}

type sizingWorstRoll struct {
	Terms       []sizingRollTerm `json:"terms"`
	Connections int              `json:"connections"`
	Budget      int              `json:"budget"`
	Fits        bool             `json:"fits"`
	Missing     []string         `json:"missing,omitempty"`
}

type sizingRollTerm struct {
	Deployment        string `json:"deployment"`
	Pods              int    `json:"pods"`
	ConnectionsPerPod int    `json:"connections_per_pod"`
	Connections       int    `json:"connections"`
}

func sizingOf(in judgeInput, measures []measure) *reportSizing {
	switch {
	case in.Layout == nil:
		return &reportSizing{Reason: "the step holds no " + layoutFileName + ", so the run's roles were not known apart"}
	case in.Layout.Layout != layoutSplit:
		return &reportSizing{Reason: fmt.Sprintf("the run's layout is %s: the sizing reads each role apart, which needs the layout %s", in.Layout.Layout, layoutSplit)}
	case in.Sizing == nil:
		return &reportSizing{Reason: "judge-input read no sizing readings for the run"}
	}
	s := &reportSizing{Rule: sizingRule, Run: sizingRunOf(in), NamedChanges: in.NamedChanges, DatabaseConnectionsMax: in.DBConnectionsMax, FamiliesPass: true}
	for _, m := range measures {
		if m.Gated && strings.HasPrefix(m.ID, "family.") {
			s.Families = append(s.Families, sizingFamily{ID: m.ID, State: m.State, Reason: m.Reason})
			s.FamiliesPass = s.FamiliesPass && m.State == measurePass
		}
	}
	if len(s.Families) == 0 {
		s.FamiliesPass = false
	}
	for _, r := range in.Sizing.Roles {
		s.Roles = append(s.Roles, sizeRole(r))
	}
	s.WorstRoll = worstRoll(s.Roles)
	return s
}

const (
	sizingDataTenfold       = "the data at ten times"
	sizingLoadTenfold       = "the planned load of 22,890 agents"
	sizingPeakHour          = "one peak hour"
	sizingBackgroundTenfold = "the background work at ten times"
)

func sizingRunOf(in judgeInput) *sizingRun {
	r, after := &sizingRun{Window: in.Measured}, false
	add := func(condition string, met bool, detail string) {
		r.Conditions = append(r.Conditions, sizingCondition{Condition: condition, Met: met, Detail: detail})
	}
	switch c := in.Copy; c {
	case nil:
		add(sizingDataTenfold, false, "the step holds no "+copyRecordFile)
	default:
		r.CopyMultiple, r.CopyMultipleRule = c.Multiple, c.MultipleRule
		add(sizingDataTenfold, c.Multiple == 10 || c.MultipleRule == copyRuleSmallestMultiple,
			fmt.Sprintf("the copy's multiple is %d, %s", c.Multiple, cmp.Or(c.MultipleRule, "by no rule copy.json names")))
	}
	switch l := in.Load; l {
	case nil:
		add(sizingLoadTenfold, false, "the run drove no saved mix")
		add(sizingPeakHour, false, "the run drove no saved mix")
	default:
		r.RateMultiple, r.MixHour, r.BusiestHour = l.RateMultiple, l.MixHour, l.BusiestHour
		agents, _, why := in.agentsPlan()
		after = why == "" && agents.afterJudgedHour()
		switch {
		case why != "":
			add(sizingLoadTenfold, false, fmt.Sprintf("the run's rate multiple is %g, and the judge has no plan for it: %s", l.RateMultiple, why))
		default:
			r.PlannedRateMultiple = agents.Multiple
			share := cmp.Or(l.Share, 1)
			add(sizingLoadTenfold, l.RateMultiple == agents.Multiple && share == 1 && agents.Target == tenfoldLiveSessions,
				fmt.Sprintf("the run's rate multiple is %g, at a share of %g; the mix file's is %g, for %d agents", l.RateMultiple, share, agents.Multiple, agents.Target))
		}
		window := time.Duration(l.WindowSeconds * float64(time.Second)).Round(time.Second)
		if after {
			add(sizingPeakHour, false, fmt.Sprintf("%s: the window is %s of an hour chosen by %s, after the judged hour's", notPartOfThisStep, window, agents.ChosenBy))
			break
		}
		if in.Schedule.atMeanRate() {
			add(sizingPeakHour, false, fmt.Sprintf("%s: the window is %s %s", notPartOfThisStep, window, in.Schedule.MeanRate))
			break
		}
		atPeak := l.MixHour == mixHourPeak || l.MixHour == fmt.Sprintf("%02d", l.BusiestHour)
		add(sizingPeakHour, atPeak && l.WindowSeconds >= time.Hour.Seconds(),
			fmt.Sprintf("the window is %s of -mix-hour %s, the busiest hour of the lines the replay offers %02d:00Z", window, cmp.Or(l.MixHour, "unnamed"), l.BusiestHour))
	}
	switch b := in.Background.Start; b {
	case nil:
		add(sizingBackgroundTenfold, false, "the step holds no "+backgroundStartFile)
	default:
		r.BackgroundMultiple = new(b.Multiple)
		detail := fmt.Sprintf("the background work's multiple is %g", b.Multiple)
		if after && in.Background.Prewindow == nil {
			detail = notPartOfThisStep + ": the phase that raises the background work comes before the judged hour's window; " + detail
		}
		add(sizingBackgroundTenfold, b.Multiple == 10, detail)
	}
	r.ForProduction = !slices.ContainsFunc(r.Conditions, func(c sizingCondition) bool { return !c.Met })
	return r
}

func sizeRole(r sizingRoleReading) reportSizingRole {
	out := reportSizingRole{sizingRoleReading: r}
	if cores, err := parseCPUQuantity(r.CPU); err == nil && cores > 0 {
		out.CPURequestCores = new(cores)
	}
	if out.CPURequestCores != nil && r.CPUCoresP95 != nil && r.CPUCoresMax != nil {
		request := *out.CPURequestCores
		if r.Replicas > 0 {
			out.CPUP95OfRequests = new(*r.CPUCoresP95 / (float64(r.Replicas) * request))
		}
		replicas := max(1, int(math.Ceil(*r.CPUCoresP95/(sizingCPUShare*request))))
		out.Replicas = new(replicas)
		out.AutoscalerMin = new(replicas)
		out.AutoscalerMax = new(max(replicas, int(math.Ceil(*r.CPUCoresMax/request))+1))
	}
	sizeMemory(&out)
	if out.AutoscalerMax != nil && r.ConnectionsPerPod != nil {
		out.RollPods = new(2**out.AutoscalerMax + sizingMaxSurge)
		out.RollConnections = new(*out.RollPods * *r.ConnectionsPerPod)
	}
	return out
}

func sizeMemory(r *reportSizingRole) {
	switch {
	case r.MemoryBytesMax == nil:
		r.MemoryWhy = "its working set was not read"
		return
	case r.MemoryLimitBytes == nil:
		r.MemoryWhy = "its pods' memory limit (memory.max) was not read"
		return
	}
	limit := *r.MemoryLimitBytes
	r.MemoryShare = new(*r.MemoryBytesMax / limit)
	switch {
	case r.Restarts == nil:
		r.MemoryWhy = "the run holds no complete restart evidence for this role, so whether a container was killed for memory or restarted in the window is not known"
	case *r.OOMKills > 0:
		r.MemoryFits = new(false)
		r.MemoryWhy = fmt.Sprintf("%d of its containers' runs ended killed for memory (%s) in the window, so its need is above its limit of %s, "+
			"by more than a working set capped at the limit can show: a run at a larger limit reads it", *r.OOMKills, oomKilledReason, memoryQuantity(limit))
	case *r.Restarts > 0:
		r.MemoryFits = new(false)
		r.MemoryWhy = fmt.Sprintf("its containers restarted %d times in the window, none killed for memory, which the rule counts as not fitting; "+
			"no pod size follows from a restart the memory did not cause", *r.Restarts)
	case *r.MemoryShare > sizingMemoryShare:
		r.MemoryFits = new(false)
		r.MemoryPodSize = memoryQuantity(math.Ceil(*r.MemoryBytesMax/sizingMemoryShare/sizingMemoryStep) * sizingMemoryStep)
	default:
		r.MemoryFits = new(true)
	}
}

func memoryQuantity(bytes float64) string {
	return fmt.Sprintf("%.0fMi", math.Ceil(bytes/(1<<20)))
}

func worstRoll(roles []reportSizingRole) *sizingWorstRoll {
	w := &sizingWorstRoll{Budget: instanceDispatchBudget}
	for _, r := range roles {
		if r.RollPods == nil || r.RollConnections == nil || r.ConnectionsPerPod == nil {
			w.Missing = append(w.Missing, r.Deployment)
			continue
		}
		term := sizingRollTerm{Deployment: r.Deployment, Pods: *r.RollPods, ConnectionsPerPod: *r.ConnectionsPerPod, Connections: *r.RollConnections}
		w.Terms = append(w.Terms, term)
		w.Connections += term.Connections
	}
	w.Fits = len(w.Missing) == 0 && w.Connections <= w.Budget
	return w
}

func databaseConnectionsMeasure(in judgeInput) measure {
	share := fmt.Sprintf("Dispatch's share, %d (production's max_connections %d less the other databases' %d and PostgreSQL's %d reserved)",
		dispatchShareConns, instanceMaxConnections, otherDatabasesReserve, postgresReservedConns)
	copied := fmt.Sprintf("the copy's max_connections is not known: copy-meta.json's postgres.settings.max_connections, which meta.json holds as copy, is %q", in.CopyMaxConnections)
	if n, err := strconv.Atoi(in.CopyMaxConnections); err == nil {
		copied = fmt.Sprintf("the copy's max_connections is %d (copy-meta.json's postgres.settings.max_connections, which meta.json holds as copy)", n)
		if n == instanceMaxConnections {
			copied += ", production's own"
		} else {
			copied += fmt.Sprintf(", not production's %d", instanceMaxConnections)
		}
		if n > dispatchShareConns {
			copied += fmt.Sprintf(", and the copy holds Dispatch alone, so it lets Dispatch open %d connections that production does not give it", n-dispatchShareConns)
		} else {
			copied += ", at most Dispatch's share, so the copy gives Dispatch no connection that production does not"
		}
	}
	if in.DBConnectionsMax == nil {
		return measure{ID: measureDBConnectionsMax, Unit: unitCount, State: measureUnmeasured,
			Reason: fmt.Sprintf("summary.json holds no resources.pg_conns_total reading, so the run's peak is not known beside %s; %s", share, copied)}
	}
	peak := *in.DBConnectionsMax
	m := atMostMeasure(measureDBConnectionsMax, peak, dispatchShareConns, unitCount)
	m.Gated = false
	read := fmt.Sprintf("the run's peak of Postgres connections to database dispatch, %.0f (summary.json resources.pg_conns_total.max)", peak)
	if peak > dispatchShareConns {
		m.Reason = fmt.Sprintf("the run used %.0f connections that production does not give Dispatch: %s, is above %s; %s", peak-dispatchShareConns, read, share, copied)
	} else {
		m.Reason = fmt.Sprintf("%s, is within %s; %s", read, share, copied)
	}
	return m
}

const (
	measureRunnerMemoryPeak = "runner.memory.peak"
	cgroupRunnerRole        = "runner"
)

type runnerMemoryReading struct {
	PeakBytes  int64     `json:"peak_bytes,omitempty"`
	At         time.Time `json:"at,omitzero"`
	MemoryMax  string    `json:"memory_max,omitempty"`
	Samples    int       `json:"samples,omitempty"`
	From       time.Time `json:"from,omitzero"`
	To         time.Time `json:"to,omitzero"`
	Unmeasured string    `json:"unmeasured,omitempty"`
}

func readStepRunnerMemory(step string) *runnerMemoryReading {
	path := filepath.Join(step, "cgroup.jsonl")
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return &runnerMemoryReading{Unmeasured: "the step holds no cgroup.jsonl, the sampler's readings of each container every 5 s"}
	}
	end := time.Date(9999, time.December, 31, 0, 0, 0, 0, time.UTC)
	samples, err := readCgroupSamplesBy(path, time.Time{}, end, end, func(s *cgroupSample) string {
		if s.Role != cgroupRunnerRole || s.Container != cgroupRunnerRole {
			return ""
		}
		return cgroupRunnerRole
	})
	if err != nil {
		return &runnerMemoryReading{Unmeasured: "cgroup.jsonl was not read: " + err.Error()}
	}
	rs := samples[cgroupRunnerRole]
	if rs == nil {
		return &runnerMemoryReading{Unmeasured: "cgroup.jsonl holds no sample of the runner pod's runner container"}
	}
	_, good, _ := rs.series()
	if len(good) == 0 {
		return &runnerMemoryReading{Unmeasured: fmt.Sprintf("cgroup.jsonl holds %d samples of the runner pod's runner container, and none read its memory", len(rs.in))}
	}
	r := &runnerMemoryReading{Samples: len(good), From: good[0].At, To: good[len(good)-1].At}
	for i := range good {
		if ws := good[i].workingSet(); i == 0 || ws > r.PeakBytes {
			r.PeakBytes, r.At, r.MemoryMax = ws, good[i].At, good[i].MemoryMax
		}
	}
	return r
}

func runnerMemoryMeasure(r *runnerMemoryReading) measure {
	switch {
	case r == nil:
		return unmeasuredReport(measureRunnerMemoryPeak, unitGiB, judgeInputFile+" holds no runner_memory: the loadgen judge-input that wrote it read no cgroup.jsonl")
	case r.Unmeasured != "":
		return unmeasuredReport(measureRunnerMemoryPeak, unitGiB, r.Unmeasured)
	}
	gib := func(bytes float64) float64 { return math.Round(gibOf(bytes)*100) / 100 }
	peak := gib(float64(r.PeakBytes))
	read := fmt.Sprintf("the runner container's highest working set (memory.current less inactive_file), at %s, of its %d good samples in cgroup.jsonl from %s to %s",
		r.At.UTC().Format(time.RFC3339), r.Samples, r.From.UTC().Format(time.RFC3339), r.To.UTC().Format(time.RFC3339))
	limit, err := strconv.ParseFloat(r.MemoryMax, 64)
	if err != nil || limit <= 0 {
		m := unmeasuredReport(measureRunnerMemoryPeak, unitGiB, fmt.Sprintf("%s; that sample's memory.max, %q, is no limit in bytes", read, r.MemoryMax))
		m.Value = &peak
		return m
	}
	m := atMostMeasure(measureRunnerMemoryPeak, peak, gib(limit), unitGiB)
	m.Gated = false
	m.Reason = read + ", beside that sample's memory.max"
	return m
}

const (
	measureNATSMemoryPeak       = "nats.memory.peak"
	measureNATSMemoryPeakFormat = "nats.memory.%s.peak"
	cgroupNATSRolePrefix        = "nats-"
	cgroupNATSContainer         = "nats"
)

type natsMemoryReading struct {
	Servers    []natsServerMemory `json:"servers,omitempty"`
	Unmeasured string             `json:"unmeasured,omitempty"`
}

type natsServerMemory struct {
	Server  string                `json:"server"`
	Samples int                   `json:"samples"`
	Failed  int                   `json:"failed,omitempty"`
	First   containerMemorySample `json:"first,omitzero"`
	Last    containerMemorySample `json:"last,omitzero"`
	Largest containerMemorySample `json:"largest,omitzero"`
}

type containerMemorySample struct {
	At    time.Time `json:"at"`
	Bytes int64     `json:"bytes"`
}

func (s containerMemorySample) String() string {
	return fmt.Sprintf("%.0f MiB at %s", mib(float64(s.Bytes)), s.At.UTC().Format(time.RFC3339))
}

func readStepNATSMemory(step string, ws, we time.Time) *natsMemoryReading {
	path := filepath.Join(step, "cgroup.jsonl")
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) {
		return &natsMemoryReading{Unmeasured: "the step holds no cgroup.jsonl, the sampler's readings of each container every 5 s"}
	}
	samples, err := readCgroupSamplesBy(path, ws, we, we, func(s *cgroupSample) string {
		if s.Container != cgroupNATSContainer || !strings.HasPrefix(s.Role, cgroupNATSRolePrefix) {
			return ""
		}
		return s.Role
	})
	if err != nil {
		return &natsMemoryReading{Unmeasured: "cgroup.jsonl was not read: " + err.Error()}
	}
	r := &natsMemoryReading{}
	for _, server := range sortedKeys(samples) {
		in := samples[server].in
		if len(in) == 0 {
			continue
		}
		slices.SortStableFunc(in, func(a, b cgroupSample) int { return a.At.Compare(b.At) })
		m := natsServerMemory{Server: server}
		for i := range in {
			if !in[i].good() {
				m.Failed++
				continue
			}
			read := containerMemorySample{At: in[i].At, Bytes: in[i].workingSet()}
			if m.Samples == 0 {
				m.First, m.Largest = read, read
			}
			if read.Bytes > m.Largest.Bytes {
				m.Largest = read
			}
			m.Last = read
			m.Samples++
		}
		r.Servers = append(r.Servers, m)
	}
	if len(r.Servers) == 0 {
		r.Unmeasured = "cgroup.jsonl holds no sample of a NATS server's nats container in the window"
	}
	return r
}

func natsMemoryMeasures(r *natsMemoryReading) []measure {
	switch {
	case r == nil:
		return []measure{unmeasuredReport(measureNATSMemoryPeak, unitMiB, judgeInputFile+" holds no nats_memory: the loadgen judge-input that wrote it read no NATS server's samples")}
	case r.Unmeasured != "":
		return []measure{unmeasuredReport(measureNATSMemoryPeak, unitMiB, r.Unmeasured)}
	}
	out := make([]measure, len(r.Servers))
	for i, s := range r.Servers {
		id := fmt.Sprintf(measureNATSMemoryPeakFormat, s.Server)
		if s.Samples == 0 {
			out[i] = unmeasuredReport(id, unitMiB, fmt.Sprintf("cgroup.jsonl holds %d samples of %s's nats container in the window, and none read its memory", s.Failed, s.Server))
			continue
		}
		growth := "one good sample gives no growth"
		if hours := s.Last.At.Sub(s.First.At).Hours(); hours > 0 {
			growth = fmt.Sprintf("growth %+.0f MiB an hour, from the first to the last", mib(float64(s.Last.Bytes-s.First.Bytes))/hours)
		}
		out[i] = diagnostic(id, math.Round(mib(float64(s.Largest.Bytes))), unitMiB)
		out[i].Reason = fmt.Sprintf("the nats container's working set (memory.current less inactive_file) over the window, of its %d good samples in cgroup.jsonl: first %s, last %s, largest %s; %s",
			s.Samples, s.First, s.Last, s.Largest, growth)
	}
	return out
}

func parseCPUQuantity(q string) (float64, error) {
	q = strings.TrimSpace(q)
	if milli, ok := strings.CutSuffix(q, "m"); ok {
		v, err := strconv.ParseFloat(milli, 64)
		return v / 1000, err
	}
	return strconv.ParseFloat(q, 64)
}

func renderSizingMarkdown(b *strings.Builder, s *reportSizing) {
	fmt.Fprint(b, "\n## Sizing\n\n")
	if s == nil {
		fmt.Fprintln(b, "Skipped: the judge made no sizing.")
		return
	}
	if s.Reason != "" {
		fmt.Fprintf(b, "Skipped: %s.\n", s.Reason)
		return
	}
	fmt.Fprintf(b, "The rule: %s\n\n", s.Rule)
	if r := s.Run; r != nil {
		verdict := "The counts are for production: the run met every condition of R21's run."
		if !r.ForProduction {
			verdict = "The counts are not for production: the run did not meet every condition of R21's run, so they only show what its readings give."
		}
		fmt.Fprintf(b, "%s\n\n| condition | met | the run |\n| --- | --- | --- |\n", verdict)
		for _, c := range r.Conditions {
			fmt.Fprintf(b, "| %s | %s | %s |\n", c.Condition, map[bool]string{true: "yes", false: "no"}[c.Met], strings.ReplaceAll(c.Detail, "|", "\\|"))
		}
		fmt.Fprintln(b)
	}
	renderNamedChangesMarkdown(b, s.NamedChanges)
	num := func(p *float64, format string) string {
		if p == nil {
			return "—"
		}
		return fmt.Sprintf(format, *p)
	}
	whole := func(p *int) string {
		if p == nil {
			return "—"
		}
		return strconv.Itoa(*p)
	}
	gib := func(p *float64) string {
		if p == nil {
			return "—"
		}
		return fmt.Sprintf("%.2f GiB", *p/(1<<30))
	}
	fmt.Fprintln(b, "| deployment | roles | run's replicas | pod CPU / memory | CPU cores p95 / highest minute | p95 of the run's requests | busiest pod's p95 | largest pod's memory p95 / highest minute | pools' open connections, highest | connections a pod (boot ceiling) | replicas | autoscaler | memory share of its limit | memory fits | pod memory the rule gives | pods at the roll | connections at the roll |")
	fmt.Fprintln(b, "| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |")
	for _, r := range s.Roles {
		autoscaler := "—"
		if r.AutoscalerMin != nil && r.AutoscalerMax != nil {
			autoscaler = fmt.Sprintf("%d to %d at %.0f%% CPU", *r.AutoscalerMin, *r.AutoscalerMax, sizingCPUShare*100)
		}
		fits := "—"
		if r.MemoryFits != nil {
			fits = map[bool]string{true: "yes", false: "no"}[*r.MemoryFits]
		}
		share := "—"
		if r.CPUP95OfRequests != nil {
			share = fmt.Sprintf("%.0f%%", *r.CPUP95OfRequests*100)
		}
		memoryShare := "—"
		if r.MemoryShare != nil {
			memoryShare = fmt.Sprintf("%.0f%% of %s", *r.MemoryShare*100, gib(r.MemoryLimitBytes))
		}
		busiest := "—"
		if p := r.BusiestPod; p != nil {
			busiest = fmt.Sprintf("%s: %.2f cores, %s", p.Pod, *p.CPUCoresP95, p.ofLimit())
		}
		fmt.Fprintf(b, "| %s | %s | %d | %s / %s | %s / %s | %s | %s | %s / %s | %s | %s | %s | %s | %s | %s | %s | %s | %s |\n",
			r.Deployment, strings.Join(r.Roles, ","), r.sizingRoleReading.Replicas, r.CPU, r.Memory,
			num(r.CPUCoresP95, "%.2f"), num(r.CPUCoresMax, "%.2f"), share, busiest, gib(r.MemoryBytesP95), gib(r.MemoryBytesMax),
			num(r.ConnectionsMax, "%.0f"), whole(r.ConnectionsPerPod), whole(r.Replicas), autoscaler, memoryShare, fits,
			cmp.Or(r.MemoryPodSize, "—"), whole(r.RollPods), whole(r.RollConnections))
	}
	for _, r := range s.Roles {
		if r.Replicas != nil && r.BusiestPod != nil {
			fmt.Fprintf(b, "\n%s: its replicas and autoscaler follow from the sum of its pods. %s\n", r.Deployment, busiestPodSentence(r.BusiestPod))
		}
		if r.MemoryWhy != "" {
			fmt.Fprintf(b, "\n%s's memory: %s.\n", r.Deployment, r.MemoryWhy)
		}
	}
	renderSizingPodsMarkdown(b, s.Roles, num, gib)
	for _, r := range s.Roles {
		fmt.Fprintf(b, "\n%s: %d of %d whole minutes read; pool sizes ", r.Deployment, r.Minutes, r.MinutesExpected)
		if len(r.PoolSizes) == 0 {
			fmt.Fprint(b, "not read")
		} else {
			keys := sortedKeys(r.PoolSizes)
			parts := make([]string, len(keys))
			for i, k := range keys {
				parts[i] = fmt.Sprintf("%s=%d", k, r.PoolSizes[k])
			}
			fmt.Fprint(b, strings.Join(parts, ", "))
		}
		fmt.Fprintln(b, ".")
		for _, gap := range r.Gaps {
			fmt.Fprintf(b, "- Not read: %s.\n", gap)
		}
		if len(r.Pools) == 0 {
			continue
		}
		fmt.Fprintln(b, "\n| pool | size | in use p99 / highest | acquire wait p99 / highest |")
		fmt.Fprintln(b, "| --- | --- | --- | --- |")
		for _, p := range r.Pools {
			highest := num(p.AcquireMax, "≤ %g s")
			if p.AcquireAboveLast {
				highest = num(p.AcquireMax, "> %g s")
			}
			fmt.Fprintf(b, "| %s | %s | %s / %s | %s / %s |\n", p.Pool, num(p.Size, "%.0f"), num(p.InUseP99, "%.0f"), num(p.InUseMax, "%.0f"),
				num(p.AcquireP99, "%.3f s"), highest)
		}
	}
	fmt.Fprintf(b, "\nThe database's connections at their highest: %s, against production's max_connections %d, of which Dispatch's share is %d.\n",
		num(s.DatabaseConnectionsMax, "%.0f"), instanceMaxConnections, dispatchShareConns)
	fmt.Fprint(b, "\nThe API families: ")
	if len(s.Families) == 0 {
		fmt.Fprintln(b, "none judged, so the run shows no family meeting its limits.")
	} else {
		parts := make([]string, len(s.Families))
		for i, f := range s.Families {
			parts[i] = fmt.Sprintf("%s %s", f.ID, f.State)
			if f.Reason != "" {
				parts[i] += " (" + f.Reason + ")"
			}
		}
		verdict := "every one passed"
		if !s.FamiliesPass {
			verdict = "not every one passed"
		}
		fmt.Fprintf(b, "%s; %s.\n", strings.Join(parts, ", "), verdict)
	}
	if w := s.WorstRoll; w != nil {
		terms := make([]string, len(w.Terms))
		for i, t := range w.Terms {
			terms[i] = fmt.Sprintf("%s %d × %d", t.Deployment, t.Pods, t.ConnectionsPerPod)
		}
		verdict := "fits"
		if !w.Fits {
			verdict = "does not fit"
		}
		fmt.Fprintf(b, "\nThe worst roll: %s = %d connections, against a budget of %d: it %s.", strings.Join(terms, " + "), w.Connections, w.Budget, verdict)
		if len(w.Missing) > 0 {
			fmt.Fprintf(b, " No term for %s: its autoscaler maximum or its boot line was not read.", strings.Join(w.Missing, ", "))
		}
		fmt.Fprintln(b)
	}
}

func (p *sizingPodReading) ofLimit() string {
	if p.CPUP95OfLimit == nil {
		return "its CPU limit not read"
	}
	return fmt.Sprintf("%.0f%% of its %g", *p.CPUP95OfLimit*100, *p.CPULimitCores)
}

func busiestPodSentence(p *sizingPodReading) string {
	held := fmt.Sprintf("Its busiest pod, %s, held %.2f cores at its p95 minute", p.Pod, *p.CPUCoresP95)
	if p.CPUP95OfLimit == nil {
		return held + "; its CPU limit was not read."
	}
	held += fmt.Sprintf(", %.0f%% of its own limit of %g", *p.CPUP95OfLimit*100, *p.CPULimitCores)
	if *p.CPUP95OfLimit <= sizingCPUShare {
		return held + "."
	}
	return held + fmt.Sprintf(": above the %.0f%% the count aims at, so another replica helps only where that pod's work can move to it.", sizingCPUShare*100)
}

func renderSizingPodsMarkdown(b *strings.Builder, roles []reportSizingRole, num func(*float64, string) string, gib func(*float64) string) {
	if !slices.ContainsFunc(roles, func(r reportSizingRole) bool { return len(r.Pods) > 0 }) {
		return
	}
	fmt.Fprintln(b, "\n| deployment | pod | CPU cores p95 / highest minute | p95 of its CPU limit | memory's highest minute | throttled in the window | CFS periods throttled | minutes read |")
	fmt.Fprintln(b, "| --- | --- | --- | --- | --- | --- | --- | --- |")
	for _, r := range roles {
		if len(r.Pods) == 0 {
			continue
		}
		fmt.Fprintf(b, "| %s | all %d, summed | %s / %s | — | — | %s | %d of %d |\n", r.Deployment, len(r.Pods),
			num(r.CPUCoresP95, "%.2f"), num(r.CPUCoresMax, "%.2f"), r.throttlingCells(), r.Minutes, r.MinutesExpected)
		for _, p := range r.Pods {
			ofLimit, memory := "—", gib(p.MemoryBytesMax)
			if p.CPUP95OfLimit != nil {
				ofLimit = fmt.Sprintf("%.0f%% of %g", *p.CPUP95OfLimit*100, *p.CPULimitCores)
			}
			if p.MemoryBytesMax != nil && p.MemoryLimitBytes != nil {
				memory = fmt.Sprintf("%.0f%% of %s", *p.MemoryBytesMax / *p.MemoryLimitBytes * 100, gib(p.MemoryLimitBytes))
			}
			fmt.Fprintf(b, "| %s | %s | %s / %s | %s | %s | %s | %d of %d |\n", r.Deployment, p.Pod,
				num(p.CPUCoresP95, "%.2f"), num(p.CPUCoresMax, "%.2f"), ofLimit, memory, p.throttlingCells(), p.Minutes, r.MinutesExpected)
		}
	}
}

func (t sizingThrottling) throttlingCells() string {
	throttled, periods := "unmeasured", "unmeasured"
	if t.ThrottledS != nil {
		throttled = fmt.Sprintf("%.1f s", *t.ThrottledS)
	}
	if t.ThrottledPeriods != nil && t.CPUPeriods != nil {
		periods = fmt.Sprintf("%.0f of %.0f", *t.ThrottledPeriods, *t.CPUPeriods)
		if *t.CPUPeriods > 0 {
			periods += fmt.Sprintf(" (%.0f%%)", *t.ThrottledPeriods / *t.CPUPeriods * 100)
		}
	}
	return throttled + " | " + periods
}

func rolePoolMeasures(s *sizingReadings) []measure {
	if s == nil {
		return nil
	}
	var out []measure
	for _, r := range s.Roles {
		idOf := func(pool string) string {
			return fmt.Sprintf(measurePoolAcquireFormat, pool) + "." + strings.Join(r.Roles, ",")
		}
		pods := fmt.Sprintf("the pods of %s alone: %s", r.Deployment, strings.Join(r.PoolPods, ", "))
		if r.AcquireUnmeasured != "" {
			if len(r.Pools) == 0 {
				out = append(out, unmeasuredReport(idOf("*"), unitSeconds, r.AcquireUnmeasured))
			}
			for _, p := range r.Pools {
				out = append(out, unmeasuredReport(idOf(p.Pool), unitSeconds, pods+"; "+r.AcquireUnmeasured))
			}
			continue
		}
		for _, p := range r.Pools {
			if p.AcquireP99 != nil {
				m := diagnostic(idOf(p.Pool), *p.AcquireP99, unitSeconds)
				m.Reason = joinReasons(pods, p.AcquireEdges)
				out = append(out, m)
			}
		}
	}
	return out
}
