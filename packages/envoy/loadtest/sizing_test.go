package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// TestSizingRuleGivesTheCountsOfItsReadings: the rule gives each role the fewest replicas whose
// CPU requests hold its p95 minute at 60% of them, and an autoscaler maximum whose pods, one lost,
// hold its highest minute at their requests. The API's 7 cores at p95 over pods of 4 cores need 3
// pods (7 / 2.4 = 2.92), and its highest minute of 10 cores needs 3 pods with one lost, a maximum
// of 4; the worker's 1 core at p95 over pods of 2 cores needs 1 pod, and its 1.5 cores at the
// highest minute a maximum of 2. The readings of a quieter span (the first ten minutes of the same
// run) give lower counts, so the counts follow the readings.
func TestSizingRuleGivesTheCountsOfItsReadings(t *testing.T) {
	t.Parallel()
	cores := func(v float64) *float64 { return &v }
	api := sizingRoleReading{Deployment: "dispatch", Roles: []string{"api", "rooms"}, Replicas: 2, CPU: "4", Memory: "8Gi",
		CPUCoresP95: cores(7), CPUCoresMax: cores(10), MemoryBytesMax: cores(6 << 30), MemoryLimitBytes: cores(8 << 30), Restarts: new(0), OOMKills: new(0)}
	worker := sizingRoleReading{Deployment: "dispatch-worker", Roles: []string{"worker"}, Replicas: 2, CPU: "2000m", Memory: "4Gi",
		CPUCoresP95: cores(1), CPUCoresMax: cores(1.5), MemoryBytesMax: cores(5 << 30), MemoryLimitBytes: cores(4 << 30), Restarts: new(0), OOMKills: new(0)}
	for _, c := range []struct {
		reading                 sizingRoleReading
		replicas, autoscalerMax int
		p95OfRequests           float64
		memoryFits              bool
	}{
		{api, 3, 4, 7.0 / 8, true},
		{worker, 1, 2, 1.0 / 4, false},
	} {
		got := sizeRole(c.reading)
		if got.Replicas == nil || *got.Replicas != c.replicas || *got.AutoscalerMin != c.replicas || *got.AutoscalerMax != c.autoscalerMax {
			t.Errorf("%s: replicas %v, autoscaler %v to %v; want %d, %d to %d", c.reading.Deployment, shown(got.Replicas), shown(got.AutoscalerMin), shown(got.AutoscalerMax), c.replicas, c.replicas, c.autoscalerMax)
		}
		if got.CPUP95OfRequests == nil || *got.CPUP95OfRequests != c.p95OfRequests {
			t.Errorf("%s: p95 of the run's requests %v, want %g", c.reading.Deployment, shown(got.CPUP95OfRequests), c.p95OfRequests)
		}
		if got.MemoryFits == nil || *got.MemoryFits != c.memoryFits {
			t.Errorf("%s: memory fits %v, want %t", c.reading.Deployment, shown(got.MemoryFits), c.memoryFits)
		}
	}
	quiet := api
	quiet.CPUCoresP95, quiet.CPUCoresMax = cores(3), cores(5)
	if got := sizeRole(quiet); *got.Replicas != 2 || *got.AutoscalerMax != 3 {
		t.Errorf("the quieter readings give %d replicas and a maximum of %d, want 2 and 3", *got.Replicas, *got.AutoscalerMax)
	}
}

func TestGonePodRestartsLeaveOnlyItsRoleUnmeasured(t *testing.T) {
	t.Parallel()
	pods := []layoutPod{{Pod: "api-a", Deployment: "dispatch"}, {Pod: "worker-a", Deployment: "dispatch-worker"}}
	reading := func(deployment string, restarts *podRestarts) sizingRoleReading {
		role := sizingRoleReading{Deployment: deployment, MemoryBytesMax: new(float64(1 << 30)), MemoryLimitBytes: new(float64(4 << 30))}
		readRoleRestarts(&role, restarts, pods)
		return role
	}
	unread := &podRestarts{Gone: []string{"api-a"}}
	api := reading("dispatch", unread)
	worker := reading("dispatch-worker", unread)
	if api.Restarts != nil || api.OOMKills != nil || len(api.Gaps) == 0 || sizeRole(api).MemoryFits != nil {
		t.Errorf("the gone API pod gives a measured memory fit: %+v", api)
	}
	if worker.Restarts == nil || *worker.Restarts != 0 || worker.OOMKills == nil || *worker.OOMKills != 0 || sizeRole(worker).MemoryFits == nil || !*sizeRole(worker).MemoryFits {
		t.Errorf("the unaffected worker lost its measured zero restarts: %+v", worker)
	}
	unread.Containers = []containerRestart{{Pod: "api-a", Container: cgroupDispatchContainer, Restarts: 1, Reason: oomKilledReason}}
	failed := sizeRole(reading("dispatch", unread))
	if failed.MemoryFits == nil || *failed.MemoryFits || failed.Restarts == nil || *failed.Restarts != 1 {
		t.Errorf("the observed API restart did not preserve the memory failure: %+v", failed)
	}
}

func shown[T any](p *T) any {
	if p == nil {
		return nil
	}
	return *p
}

// TestTheWorstRollAtTheDefaultPoolsDoesNotFitTheInstance: two Deployments of 3 replicas each, at
// the default pools' 87 and 123 connections a pod, roll with 7 pods each (3 new, 1 surge, 3 old in
// their grace period): 7 × 87 + 7 × 123 = 1,470 connections, past the 1,449 the instance leaves
// Dispatch (2,000 less 544, 3 and 4), so the sizing says the roll does not fit; at pool sizes that
// bring the pods to 40 and 60 connections it is 700 and fits; and a role whose boot line was not
// read leaves the roll unproven.
func TestTheWorstRollAtTheDefaultPoolsDoesNotFitTheInstance(t *testing.T) {
	t.Parallel()
	role := func(name string, max, perPod int) reportSizingRole {
		return sizeRole(sizingRoleReading{Deployment: name, CPU: "1", CPUCoresP95: new(0.6), CPUCoresMax: new(float64(max - 1)), ConnectionsPerPod: &perPod})
	}
	defaults := worstRoll([]reportSizingRole{role("dispatch", 3, 87), role("dispatch-worker", 3, 123)})
	if defaults.Connections != 1470 || defaults.Budget != 1449 || defaults.Fits {
		t.Errorf("the default pools' roll: %d connections against %d, fits %t; want 1470 against 1449, not fitting", defaults.Connections, defaults.Budget, defaults.Fits)
	}
	if len(defaults.Terms) != 2 || defaults.Terms[0].Pods != 7 || defaults.Terms[1].Pods != 7 {
		t.Errorf("the roll's terms %+v, want 7 pods of each", defaults.Terms)
	}
	if smaller := worstRoll([]reportSizingRole{role("dispatch", 3, 40), role("dispatch-worker", 3, 60)}); smaller.Connections != 700 || !smaller.Fits {
		t.Errorf("the smaller pools' roll: %d connections, fits %t; want 700, fitting", smaller.Connections, smaller.Fits)
	}
	unread := sizeRole(sizingRoleReading{Deployment: "dispatch-worker", CPU: "1", CPUCoresP95: new(0.6), CPUCoresMax: new(1.0)})
	if partial := worstRoll([]reportSizingRole{role("dispatch", 2, 40), unread}); partial.Fits || len(partial.Missing) != 1 {
		t.Errorf("a roll with a role whose boot line was not read: fits %t, missing %v; want not fitting, the worker missing", partial.Fits, partial.Missing)
	}
}

func TestJudgeInputReadsEachRolesSizingReadings(t *testing.T) {
	t.Parallel()
	dir := judgeInputFixture(t)
	ws := winStart
	we := ws.Add(30 * time.Minute)
	write := func(name string, v any) {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(layoutFileName, stepLayout{Layout: layoutSplit,
		Deployments: []layoutDeployment{
			{Name: "dispatch", Roles: []string{"api", "rooms"}, Replicas: 2, CPU: "2", Memory: "4Gi", Pools: map[string]string{"DISPATCH_POOL_SIZE_SHARED": "32"}},
			{Name: "dispatch-worker", Roles: []string{"worker"}, Replicas: 1, CPU: "1", Memory: "2Gi"},
		},
		Pods: []layoutPod{
			{Pod: "api-a", Deployment: "dispatch", Roles: []string{"api", "rooms"}},
			{Pod: "api-b", Deployment: "dispatch", Roles: []string{"api", "rooms"}},
			{Pod: "worker-a", Deployment: "dispatch-worker", Roles: []string{"worker"}},
		}})
	write("summary.json", summary{Resources: &resourcesSummary{PGConnsTotal: stat{N: 10, Max: 250}}})

	type pod struct {
		name, deployment string
		cores            func(minute int) float64
		memory           int64
		open             float64
	}
	pods := []pod{
		{"api-a", "dispatch", func(m int) float64 {
			if m == 29 {
				return 4
			}
			return 1
		}, 1 << 30, 20},
		{"api-b", "dispatch", func(int) float64 { return 2 }, 3 << 30, 22},
		{"worker-a", "dispatch-worker", func(int) float64 { return 0.5 }, 1 << 30, 30},
	}
	var samples strings.Builder
	line := func(at time.Time, p pod, container string, usage, memory int64) {
		fmt.Fprintf(&samples, `{"at":%q,"role":"dispatch","pod":%q,"container":%q,"deployment":%q,"usage_usec":%d,"throttled_usec":0,"cpu_max":"200000 100000","memory_current":%d,"inactive_file":0,"error":""}`+"\n",
			at.Format(time.RFC3339Nano), p.name, container, p.deployment, usage, memory)
	}
	for _, p := range pods {
		var usage int64
		for at := ws.Add(-time.Minute); !at.After(we.Add(time.Minute)); at = at.Add(5 * time.Second) {
			line(at, p, cgroupDispatchContainer, usage, p.memory)
			line(at, p, "pprof", usage*100, 50<<30)
			minute := int(at.Sub(ws) / time.Minute)
			usage += int64(p.cores(minute) * 5e6)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, "cgroup.jsonl"), []byte(samples.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	var records strings.Builder
	for i, p := range pods {
		var scrapes []processScrape
		for at, n := ws, 0; !at.After(we); at, n = at.Add(judgeScrapeInterval), n+1 {
			series := map[string]float64{}
			inUse := 4.0
			if p.name == "api-a" && n == 100 {
				inUse = 9
			}
			series[metricKey(poolInUseGauge, map[string]string{"pool": "requests"})] = inUse
			series[metricKey(poolMaxGauge, map[string]string{"pool": "requests"})] = 32
			series[metricKey(poolOpenGauge, map[string]string{"pool": "requests"})] = p.open
			series["dispatch_db_pool_backend_conns"] = p.open + 3
			waits := map[string]float64{"0.005": 0, "0.025": 0, "0.1": 0, "+Inf": 0}
			count := 0.0
			if at.Equal(we) {
				waits = map[string]float64{"0.005": 90, "0.025": 99, "0.1": 100, "+Inf": 100}
				count = 100
			}
			for le, v := range waits {
				series[metricKey(poolAcquireMetric+"_bucket", map[string]string{"pool": "shared", "le": le})] = v
			}
			series[metricKey(poolAcquireMetric+"_count", map[string]string{"pool": "shared"})] = count
			scrapes = append(scrapes, processScrape{At: at, CompletedAt: at, Series: series})
		}
		b, err := json.Marshal(judgeProcessRecord{Address: fmt.Sprintf("10.0.0.%d:8080", i+1), Pod: p.name, FinalLog: finalLogPrefix + p.name + finalLogSuffix, Scrapes: scrapes})
		if err != nil {
			t.Fatal(err)
		}
		records.Write(append(b, '\n'))
		connections := map[string]int{"dispatch": 87, "dispatch-worker": 123}[p.deployment]
		log := fmt.Sprintf("time=2026-12-01T11:50:00Z level=INFO msg=\"dispatch: roles\" roles=%s shared=32 rooms=4 connections=%d lease_callers=3 process=%s\n"+
			"time=2026-12-01T12:40:00Z level=INFO msg=\"dispatch: final metrics end\" lines=0 complete=true\n", p.deployment, connections, p.name)
		if err := os.WriteFile(filepath.Join(dir, finalLogPrefix+p.name+finalLogSuffix), []byte(log), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(dir, judgeProcessesFile), []byte(records.String()), 0o600); err != nil {
		t.Fatal(err)
	}

	j := readAssembledInput(t, dir)
	if j.Sizing == nil || len(j.Sizing.Roles) != 2 {
		t.Fatalf("sizing readings %+v, want two roles", j.Sizing)
	}
	api, worker := j.Sizing.Roles[0], j.Sizing.Roles[1]
	check := func(what string, got *float64, want float64) {
		t.Helper()
		if got == nil || *got != want {
			t.Errorf("%s: %v, want %g", what, shown(got), want)
		}
	}
	check("the API's p95 cores", api.CPUCoresP95, 3)
	check("the API's highest minute's cores", api.CPUCoresMax, 6)
	check("the API's largest pod's memory at its highest minute", api.MemoryBytesMax, 3<<30)
	check("the worker's p95 cores", worker.CPUCoresP95, 0.5)
	check("the API's actual pooled and direct backends at their highest", api.ConnectionsMax, 48)
	check("the worker's actual pooled and direct backends at their highest", worker.ConnectionsMax, 33)
	check("the database's connections at their highest", j.DBConnectionsMax, 250)
	if api.Minutes != 30 || api.MinutesExpected != 30 {
		t.Errorf("the API's minutes read: %d of %d, want 30 of 30 (gaps %v)", api.Minutes, api.MinutesExpected, api.Gaps)
	}
	if api.ConnectionsPerPod == nil || *api.ConnectionsPerPod != 87 || worker.ConnectionsPerPod == nil || *worker.ConnectionsPerPod != 123 {
		t.Errorf("connections a pod: API %v, worker %v; want 87 and 123", shown(api.ConnectionsPerPod), shown(worker.ConnectionsPerPod))
	}
	if api.PoolSizes["shared"] != 32 {
		t.Errorf("the API's pool sizes from its boot line: %v, want shared=32", api.PoolSizes)
	}
	if len(api.Pools) != 1 {
		t.Fatalf("the API's pools %+v, want shared alone", api.Pools)
	}
	shared := api.Pools[0]
	check("the shared pool's size", shared.Size, 32)
	check("the shared pool's in use at p99", shared.InUseP99, 4)
	check("the shared pool's in use at its highest", shared.InUseMax, 9)
	check("the shared pool's acquire wait at p99", shared.AcquireP99, 0.025)
	check("the shared pool's highest acquire wait", shared.AcquireMax, 0.1)

	rep := report{Layout: j.Layout, Sizing: sizingOf(judgeInput{Layout: j.Layout, Sizing: j.Sizing}, nil)}
	if r := rep.Sizing.Roles[0]; r.Replicas == nil || *r.Replicas != 3 || *r.AutoscalerMax != 4 {
		t.Errorf("the API's counts: replicas %v, maximum %v; want 3 and 4", shown(r.Replicas), shown(r.AutoscalerMax))
	}
	if w := rep.Sizing.WorstRoll; w == nil || w.Connections != 9*87+5*123 || w.Budget != 1449 || !w.Fits {
		t.Errorf("the worst roll %+v, want 9 × 87 + 5 × 123 = %d against 1449, fitting", w, 9*87+5*123)
	}
	md := renderReportMarkdown(rep)
	if !strings.Contains(md, "| dispatch | api,rooms | 2 | 2 / 4Gi | 3.00 / 6.00 | 75% |") {
		t.Errorf("REPORT.md's sizing row of the API does not carry its readings:\n%s", md)
	}
}

func TestSizingKeepsLegacyPoolsReadableWithoutInventingAnActualBackendPeak(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		actual bool
		gap    bool
	}{
		{"legacy pool gauges alone", false, false},
		{"actual backend count", true, false},
		{"one scrape missing the actual backend count", true, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			role := sizingRoleReading{}
			var scrapes []processScrape
			for at, n := winStart, 0; n < 3; at, n = at.Add(judgeScrapeInterval), n+1 {
				series := map[string]float64{
					metricKey(poolInUseGauge, map[string]string{"pool": "rooms"}):                                     2,
					metricKey(poolMaxGauge, map[string]string{"pool": "rooms"}):                                       4,
					metricKey(poolOpenGauge, map[string]string{"pool": "rooms"}):                                      3,
					metricKey(poolAcquireMetric+"_count", map[string]string{"pool": "document rooms"}):                float64(n),
					metricKey(poolAcquireMetric+"_bucket", map[string]string{"pool": "document rooms", "le": "0.1"}):  float64(n),
					metricKey(poolAcquireMetric+"_bucket", map[string]string{"pool": "document rooms", "le": "+Inf"}): float64(n),
				}
				if row.actual && (!row.gap || n != 1) {
					series["dispatch_db_pool_backend_conns"] = 5
				}
				scrapes = append(scrapes, processScrape{At: at, CompletedAt: at, Series: series})
			}
			readRolePools(&role, []dispatchProcess{{Scrapes: scrapes}}, winStart, winStart.Add(2*judgeScrapeInterval))
			if len(role.Pools) != 1 || role.Pools[0].Pool != "document rooms" || role.Pools[0].Size == nil || *role.Pools[0].Size != 4 ||
				role.Pools[0].AcquireP99 == nil || *role.Pools[0].AcquireP99 != 0.099 {
				t.Fatalf("legacy gauges and deployed histogram identities did not join: %+v", role.Pools)
			}
			if row.actual && !row.gap {
				if role.ConnectionsMax == nil || *role.ConnectionsMax != 5 {
					t.Fatalf("actual peak = %v, want 5, without adding pooled connections again", shown(role.ConnectionsMax))
				}
			} else if role.ConnectionsMax != nil || len(role.Gaps) == 0 {
				t.Fatalf("legacy pool totals invented a measured actual peak: %+v", role)
			}
		})
	}
}

// TestSizingIsSkippedWithItsReasonWithoutTheRolesApart: a run of layout all, and a run with no
// layout.json, carry no sizing readings, and the report's Sizing section names why.
func TestSizingIsSkippedWithItsReasonWithoutTheRolesApart(t *testing.T) {
	t.Parallel()
	dir := judgeInputFixture(t)
	if j := readAssembledInput(t, dir); j.Sizing != nil {
		t.Errorf("a step with no layout.json gave sizing readings %+v", j.Sizing)
	}
	if s := sizingOf(judgeInput{}, nil); !strings.Contains(s.Reason, layoutFileName) {
		t.Errorf("the reason for no layout is %q", s.Reason)
	}
	all := &stepLayout{Layout: layoutAll}
	b, err := json.Marshal(all)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, layoutFileName), b, 0o600); err != nil {
		t.Fatal(err)
	}
	j := readAssembledInput(t, dir)
	if j.Sizing != nil {
		t.Errorf("a run of layout all gave sizing readings %+v", j.Sizing)
	}
	md := renderReportMarkdown(report{Layout: j.Layout, Sizing: sizingOf(judgeInput{Layout: j.Layout, Sizing: j.Sizing}, nil)})
	if section := md[strings.Index(md, "## Sizing"):]; !strings.Contains(section, "Skipped: the run's layout is all") {
		t.Errorf("the Sizing section of a run of layout all gives no reason:\n%s", section)
	}
}

type dispatchPoolRow struct {
	setting, logKey string
	roles           []string
}

var dispatchPoolTable = map[string]dispatchPoolRow{
	"Shared":      {"DISPATCH_POOL_SIZE_SHARED", "shared", []string{"api", "rooms", "worker"}},
	"Rooms":       {"DISPATCH_POOL_SIZE_ROOMS", "rooms", []string{"api", "rooms", "worker"}},
	"RoomAppends": {"DISPATCH_POOL_SIZE_ROOM_APPENDS", "room_appends", []string{"api", "rooms", "worker"}},
	"Compaction":  {"DISPATCH_POOL_SIZE_COMPACTION", "compaction", []string{"api", "rooms", "worker"}},
	"Horizon":     {"DISPATCH_POOL_SIZE_EVENT_HORIZON", "event_horizon", []string{"api", "worker"}},
	"Outbox":      {"DISPATCH_POOL_SIZE_OUTBOX", "outbox", []string{"worker"}},
	"TextTrees":   {"DISPATCH_POOL_SIZE_TEXT_TREES", "text_trees", []string{"worker"}},
	"Leases":      {"DISPATCH_POOL_SIZE_LEASES", "leases", []string{"api", "rooms", "worker"}},
}

var dispatchUnsizedPools = map[string]string{
	"GitHubGraphQLBulk":     "the GitHub GraphQL lane of bulk reads, which INFRA-7369's branch, older than the lanes, does not open",
	"GitHubGraphQLTargeted": "the GitHub GraphQL lane of targeted reads, which INFRA-7369's branch, older than the lanes, does not open",
	"Relay":                 "the delivery relay's pool, which INFRA-7369's branch, older than the relay, does not open",
}

// TestEveryPoolOfTheServerHasARowOfThePoolTable: each pool whose size a Dispatch process sets, a
// field of the server's store.PoolSizes, has one row of the pool table or a reason in
// dispatchUnsizedPools, and each row and reason names one such pool, so a pool the server adds or
// drops fails here by name.
func TestEveryPoolOfTheServerHasARowOfThePoolTable(t *testing.T) {
	t.Parallel()
	pools := reflect.TypeFor[store.PoolSizes]()
	fields := map[string]bool{}
	for i := range pools.NumField() {
		name := pools.Field(i).Name
		fields[name] = true
		_, row := dispatchPoolTable[name]
		_, unsized := dispatchUnsizedPools[name]
		switch {
		case row && unsized:
			t.Errorf("the server's pool store.PoolSizes.%s has a row of the pool table and a reason it has none", name)
		case !row && !unsized:
			t.Errorf("the server's pool store.PoolSizes.%s has no row of the pool table, so neither its setting nor its boot line key is known", name)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(dispatchPoolTable)) {
		if !fields[name] {
			t.Errorf("the pool table's row %s (%s) names no pool of the server's store.PoolSizes", name, dispatchPoolTable[name].setting)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(dispatchUnsizedPools)) {
		if !fields[name] {
			t.Errorf("dispatchUnsizedPools names %s, which is no pool of the server's store.PoolSizes", name)
		}
	}
}

// TestTheBootLineCountsEachPoolOfThePoolTableAndNoOtherField: the `dispatch: roles` boot line's
// field of each pool of the pool table is read as that pool's size, and no other field is, whatever
// whole number it holds: not the connections, not the lease callers, and not a count the server
// adds to the line.
func TestTheBootLineCountsEachPoolOfThePoolTableAndNoOtherField(t *testing.T) {
	t.Parallel()
	want := map[string]int{}
	line := `time=2026-12-01T11:50:00Z level=INFO msg="dispatch: roles" roles=all`
	for i, name := range slices.Sorted(maps.Keys(dispatchPoolTable)) {
		want[dispatchPoolTable[name].logKey] = 10 + i
		line += fmt.Sprintf(" %s=%d", dispatchPoolTable[name].logKey, 10+i)
	}
	others := map[string]int{"connections": store.ConnectionsPerProcess, "lease_callers": 37, "listener_connections": 3}
	for _, key := range slices.Sorted(maps.Keys(others)) {
		line += fmt.Sprintf(" %s=%d", key, others[key])
	}
	path := filepath.Join(t.TempDir(), finalLogPrefix+"dispatch-5d9c"+finalLogSuffix)
	if err := os.WriteFile(path, []byte(line+" process=dispatch-5d9c\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	connections, sizes, found, err := readRolesBootLine(path)
	if err != nil || !found || connections != store.ConnectionsPerProcess {
		t.Fatalf("readRolesBootLine of %q gave connections %d, found %v, error %v; want %d, true and none", line, connections, found, err, store.ConnectionsPerProcess)
	}
	for _, key := range slices.Sorted(maps.Keys(want)) {
		if got, ok := sizes[key]; !ok || got != want[key] {
			t.Errorf("the boot line's pool %s=%d was read as %d (read %v), want its size", key, want[key], got, ok)
		}
	}
	for _, key := range slices.Sorted(maps.Keys(sizes)) {
		if _, ok := want[key]; !ok {
			t.Errorf("the boot line's field %s=%d was read as a pool size, but no pool of the pool table has that key", key, sizes[key])
		}
	}
}

// TestClusterShSizesEachPoolOfThePoolTable: cluster.sh's pool size settings, which up's --api-pools
// and --worker-pools take and dispatch.yaml renders, are the pool table's, and the ones it refuses on
// the Deployment of api,rooms (POOL_WORKER_ONLY) are those no process of api or rooms opens, so each
// setting cluster.sh lacks, adds or places on the wrong Deployment fails here by name. cluster.sh's
// --worker-pools refuses none, so a pool the worker role does not open fails too.
func TestClusterShSizesEachPoolOfThePoolTable(t *testing.T) {
	t.Parallel()
	out, err := exec.Command("bash", "-c", `source cluster/cluster.sh && printf 'setting %s\n' "${POOL_SETTINGS[@]}" && printf 'worker-only %s\n' $POOL_WORKER_ONLY`).CombinedOutput()
	if err != nil {
		t.Fatalf("reading cluster.sh's pool settings: %v\n%s", err, out)
	}
	settings, workerOnly := map[string]bool{}, map[string]bool{}
	for line := range strings.Lines(string(out)) {
		kind, name, _ := strings.Cut(strings.TrimSpace(line), " ")
		switch kind {
		case "setting":
			settings[name] = true
		case "worker-only":
			workerOnly[name] = true
		}
	}
	inTable := map[string]bool{}
	for _, name := range slices.Sorted(maps.Keys(dispatchPoolTable)) {
		row := dispatchPoolTable[name]
		inTable[row.setting] = true
		if !settings[row.setting] {
			t.Errorf("cluster.sh's POOL_SETTINGS lacks %s, the setting of the pool table's %s", row.setting, name)
		}
		apiRooms := slices.Contains(row.roles, "api") || slices.Contains(row.roles, "rooms")
		if apiRooms == workerOnly[row.setting] {
			t.Errorf("cluster.sh's POOL_WORKER_ONLY holds %s: %v, but the pool table opens %s for %v", row.setting, workerOnly[row.setting], name, row.roles)
		}
		if !slices.Contains(row.roles, "worker") {
			t.Errorf("the pool table opens %s (%s) for %v alone, and cluster.sh's --worker-pools takes it", name, row.setting, row.roles)
		}
	}
	for _, setting := range slices.Sorted(maps.Keys(settings)) {
		if !inTable[setting] {
			t.Errorf("cluster.sh's POOL_SETTINGS holds %s, which sizes no pool of the pool table", setting)
		}
	}
	for _, setting := range slices.Sorted(maps.Keys(workerOnly)) {
		if !inTable[setting] {
			t.Errorf("cluster.sh's POOL_WORKER_ONLY holds %s, which sizes no pool of the pool table", setting)
		}
	}
}
