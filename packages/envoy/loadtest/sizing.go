package main

import (
	"bufio"
	"cmp"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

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
	"the run met the API families' limits or did not, as the families say. Connections: the measured role peak counts pooled and direct "+
	"backends once; sizing demand is each pod's boot ceiling times its pods at the worst roll, independent of that measurement. Worst roll (INFRA-7287): "+
	"each role at its autoscaler maximum N rolls with 2N + %d pods holding connections (N new, %d surge, N old in their grace period), "+
	"and the roles' connections together are at most max_connections %d less the other databases' %d, PostgreSQL's %d reserved and the "+
	"other Dispatch processes' %d: %d. The counts are for production only from a run of R21's: the data and R2's load at ten times, one "+
	"peak hour, and the background work at ten times.",
	sizingCPUShare*100, sizingCPUShare, sizingCPUShare*100, sizingMemoryShare*100, sizingMemoryStep>>20, sizingMemoryShare*100,
	rolesBootMessage, sizingMaxSurge, sizingMaxSurge,
	instanceMaxConnections, otherDatabasesReserve, postgresReservedConns, otherDispatchProcConns, instanceDispatchBudget)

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
	Gaps              []string            `json:"gaps,omitempty"`
}

type sizingPoolReading struct {
	Pool             string   `json:"pool"`
	Size             *float64 `json:"size"`
	InUseP99         *float64 `json:"in_use_p99"`
	InUseMax         *float64 `json:"in_use_max"`
	AcquireP99       *float64 `json:"acquire_p99_s"`
	AcquireMax       *float64 `json:"acquire_max_s"`
	AcquireAboveLast bool     `json:"acquire_above_last_bucket,omitempty"`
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
		if samples == nil {
			role.Gaps = append(role.Gaps, "the step holds no cgroup.jsonl, so CPU and memory were not read")
		} else {
			readRoleCgroup(&role, samples, d.Name, ws, we)
		}
		var mine []dispatchProcess
		for _, p := range procs {
			if podDeployment[p.Pod] == d.Name {
				mine = append(mine, p)
			}
		}
		if len(mine) == 0 {
			role.Gaps = append(role.Gaps, "no scraped process names a pod of this Deployment, so its pools were not read")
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

func readRoleCgroup(role *sizingRoleReading, samples map[string]*roleSamples, deployment string, ws, we time.Time) {
	type podMinutes struct {
		minutes []*cgroupMinute
		in      []cgroupSample
	}
	var pods []podMinutes
	for key, rs := range samples {
		if d, _, _ := strings.Cut(key, "\x00"); d != deployment {
			continue
		}
		in, good, cut := rs.series()
		pods = append(pods, podMinutes{minutes: cgroupMinutes(good, cut, ws, we), in: in})
	}
	if len(pods) == 0 {
		role.Gaps = append(role.Gaps, "cgroup.jsonl holds no sample of this Deployment's "+cgroupDispatchContainer+" containers")
		return
	}
	for _, p := range pods {
		for _, s := range p.in {
			if limit, err := strconv.ParseFloat(s.MemoryMax, 64); err == nil && limit > 0 && (role.MemoryLimitBytes == nil || limit > *role.MemoryLimitBytes) {
				role.MemoryLimitBytes = new(limit)
			}
		}
	}
	if role.MemoryLimitBytes == nil {
		role.Gaps = append(role.Gaps, "no sample of this Deployment's "+cgroupDispatchContainer+" containers states a memory.max, so its pods' memory limit was not read")
	}
	var cores, memory []float64
	for m := range role.MinutesExpected {
		from := ws.Add(time.Duration(m) * time.Minute)
		to := from.Add(time.Minute)
		total, largest, read := 0.0, 0.0, true
		for _, p := range pods {
			sampled := slices.ContainsFunc(p.in, func(s cgroupSample) bool { return !s.At.Before(from) && s.At.Before(to) })
			switch {
			case p.minutes[m] != nil:
				total += p.minutes[m].Cores
				largest = max(largest, p.minutes[m].WorkingSetBytesMean)
			case sampled:
				read = false
			}
		}
		if read && largest > 0 {
			cores = append(cores, total)
			memory = append(memory, largest)
		}
	}
	role.Minutes = len(cores)
	if role.Minutes < role.MinutesExpected {
		role.Gaps = append(role.Gaps, fmt.Sprintf("%d of the window's %d minutes have no reading of every pod", role.MinutesExpected-role.Minutes, role.MinutesExpected))
	}
	if len(cores) == 0 {
		return
	}
	slices.Sort(cores)
	slices.Sort(memory)
	role.CPUCoresP95, role.CPUCoresMax = new(nearestRank(cores, 0.95)), new(cores[len(cores)-1])
	role.MemoryBytesP95, role.MemoryBytesMax = new(nearestRank(memory, 0.95)), new(memory[len(memory)-1])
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
	case "rooms":
		return "document rooms"
	case "room-appends":
		return "document room appends"
	case "health":
		return "health probe"
	case "listen":
		return "listener"
	case "leases":
		return "loop leases"
	case "outbox":
		return "events outbox"
	case "relay":
		return "delivery relay"
	case "compaction":
		return "document compaction"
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
	backendGap := false
	for _, p := range procs {
		var mine []openAt
		for _, s := range p.Scrapes {
			if s.Series == nil || s.At.Before(ws) || s.At.After(we) {
				continue
			}
			open, held := s.Series[store.BackendConnectionsMetric]
			if !held {
				backendGap = true
			}
			for key, v := range s.Series {
				name, labels := splitMetricKey(key)
				pool := sizingPoolName(labels["pool"])
				switch name {
				case poolInUseGauge:
					inUse[pool] = append(inUse[pool], v)
				case poolMaxGauge:
					size[pool] = max(size[pool], v)
				}
			}
			if held {
				mine = append(mine, openAt{s.At, open})
				moments = append(moments, s.At)
			}
		}
		if len(mine) == 0 {
			backendGap = true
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
	if backendGap || connectionsMax == nil {
		role.Gaps = append(role.Gaps, "the actual backend peak is unmeasured: not every process scrape holds "+store.BackendConnectionsMetric+"; pool totals exclude hijacked and direct backends")
	} else {
		role.ConnectionsMax = connectionsMax
	}

	window := sampleWindow(ws, we, procs, judgeScrapeInterval)
	if window.Unmeasured {
		role.Gaps = append(role.Gaps, "the acquire waits are unmeasured: "+window.Reason)
	}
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
			if reason := h.edgeReason(); reason != "" {
				role.Gaps = append(role.Gaps, name+" acquire waits: "+reason)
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
	f, err := os.Open(path)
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
	return 0, nil, false, sc.Err()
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
	TenfoldRateMultiple float64           `json:"tenfold_rate_multiple"`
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
	sizingLoadTenfold       = "R2's load at ten times"
	sizingPeakHour          = "one peak hour"
	sizingBackgroundTenfold = "the background work at ten times"
)

func sizingRunOf(in judgeInput) *sizingRun {
	r := &sizingRun{Window: in.Measured}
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
		r.RateMultiple, r.TenfoldRateMultiple, r.MixHour, r.BusiestHour = l.RateMultiple, l.TenfoldRateMultiple, l.MixHour, l.BusiestHour
		switch {
		case l.TenfoldRateMultiple <= 0:
			add(sizingLoadTenfold, false, fmt.Sprintf("the run's rate multiple is %g, and its record states no rate multiple of the kept mix", l.RateMultiple))
		default:
			add(sizingLoadTenfold, l.RateMultiple >= l.TenfoldRateMultiple,
				fmt.Sprintf("the run's rate multiple is %g, R2's of the kept mix %g", l.RateMultiple, l.TenfoldRateMultiple))
		}
		atPeak := l.MixHour == mixHourPeak || l.MixHour == fmt.Sprintf("%02d", l.BusiestHour)
		add(sizingPeakHour, atPeak && l.WindowSeconds >= time.Hour.Seconds(),
			fmt.Sprintf("the window is %s of -mix-hour %s, the busiest hour of the lines the replay offers %02d:00Z",
				time.Duration(l.WindowSeconds*float64(time.Second)).Round(time.Second), cmp.Or(l.MixHour, "unnamed"), l.BusiestHour))
	}
	switch b := in.Background.Start; b {
	case nil:
		add(sizingBackgroundTenfold, false, "the step holds no "+backgroundStartFile)
	default:
		r.BackgroundMultiple = new(b.Multiple)
		add(sizingBackgroundTenfold, b.Multiple == 10, fmt.Sprintf("the background work's multiple is %g", b.Multiple))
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
	fmt.Fprintln(b, "| deployment | roles | run's replicas | pod CPU / memory | CPU cores p95 / highest minute | p95 of the run's requests | largest pod's memory p95 / highest minute | actual pooled and direct backends, highest | connections a pod (boot ceiling) | replicas | autoscaler | memory share of its limit | memory fits | pod memory the rule gives | pods at the roll | connections at the roll |")
	fmt.Fprintln(b, "| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |")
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
		fmt.Fprintf(b, "| %s | %s | %d | %s / %s | %s / %s | %s | %s / %s | %s | %s | %s | %s | %s | %s | %s | %s | %s |\n",
			r.Deployment, strings.Join(r.Roles, ","), r.sizingRoleReading.Replicas, r.CPU, r.Memory,
			num(r.CPUCoresP95, "%.2f"), num(r.CPUCoresMax, "%.2f"), share, gib(r.MemoryBytesP95), gib(r.MemoryBytesMax),
			num(r.ConnectionsMax, "%.0f"), whole(r.ConnectionsPerPod), whole(r.Replicas), autoscaler, memoryShare, fits,
			cmp.Or(r.MemoryPodSize, "—"), whole(r.RollPods), whole(r.RollConnections))
	}
	for _, r := range s.Roles {
		if r.MemoryWhy != "" {
			fmt.Fprintf(b, "\n%s's memory: %s.\n", r.Deployment, r.MemoryWhy)
		}
	}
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
