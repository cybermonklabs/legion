package store

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/pgmigrate"
)

// TestMeaningGraphNeedIsCountTimesBytesWithMargin: a graph's need is its row count times its kind's
// bytes a row times 1.25, rounded up to a whole MB, and at least 64MB, for the prefix graphs (2,769
// bytes a row) and the bit graphs (845); the rows are the largest projects' graphs today and at ten
// times. A graph builds at its need, or at the memory budget where its need passes the budget, and
// its build settings say so in PostgreSQL's units with the budget's workers.
func TestMeaningGraphNeedIsCountTimesBytesWithMargin(t *testing.T) {
	t.Parallel()
	kind := func(key string) MeaningGraphKind {
		k, ok := MeaningGraphKindOf(key)
		if !ok {
			t.Fatalf("no graph kind %q", key)
		}
		return k
	}
	today := GraphBuildBudget{MemoryBytes: 52 << 30, CPUs: 4}
	for _, row := range []struct {
		name   string
		kind   MeaningGraphKind
		rows   int64
		budget GraphBuildBudget
		needMB int64
		memory string
	}{
		{"INFRA's documents", kind("document"), 2055263, today, 2071, "2071MB"},
		{"INFRA's comments", kind("comment"), 1057215, today, 1065, "1065MB"},
		{"INFRA's messages", kind("message"), 52563, today, 174, "174MB"},
		{"INFRA's asks", kind("ask"), 21453, today, 71, "71MB"},
		{"INFRA's issues, under the floor", kind("issue"), 9484, today, 64, "64MB"},
		{"LINUX's documents", kind("document"), 1208021, today, 1217, "1217MB"},
		{"an empty partition's issues", kind("issue"), 0, GraphBuildBudget{}, 64, "64MB"},
		{"INFRA's documents at ten times, within 52GB", kind("document"), 20552630, today, 20704, "20704MB"},
		{"INFRA's documents at ten times, past 13GB", kind("document"), 20552630, GraphBuildBudget{MemoryBytes: 13 << 30, CPUs: 2, Workers: 1}, 20704, "13312MB"},
		{"LINUX's documents past the default 1GB", kind("document"), 1208021, GraphBuildBudget{}, 1217, "1024MB"},
		{"a budget in kB", kind("comment"), 1057215, GraphBuildBudget{MemoryBytes: 1000000 << 10}, 1065, "1000000kB"},
	} {
		planned := planMeaningGraphs([]MeaningGraphBuild{{Partition: "meaning_vectors_p_x", Kind: row.kind, Rows: row.rows}}, row.budget)
		if len(planned) != 1 {
			t.Fatalf("%s: planned %d graphs, want 1", row.name, len(planned))
		}
		g := planned[0]
		if g.need != row.needMB<<20 {
			t.Errorf("%s: %d rows of %d bytes need %d bytes (%.2f MB), want %d MB", row.name, row.rows, row.kind.BytesPerRow, g.need, float64(g.need)/(1<<20), row.needMB)
		}
		resolved := row.budget.resolved()
		wantMemory := min(row.needMB<<20, resolved.MemoryBytes)
		if g.memory != wantMemory || g.overCap() != (row.needMB<<20 > resolved.MemoryBytes) {
			t.Errorf("%s: builds at %d bytes, over the budget %t; want %d bytes within a budget of %d", row.name, g.memory, g.overCap(), wantMemory, resolved.MemoryBytes)
		}
		if got := g.settings(resolved.Workers); got != (pgmigrate.BuildSettings{MaintenanceWorkMem: row.memory, ParallelWorkers: resolved.Workers}) {
			t.Errorf("%s: build settings %+v, want maintenance_work_mem %s and %d workers", row.name, got, row.memory, resolved.Workers)
		}
	}
	if got := (GraphBuildBudget{}).resolved(); got.MemoryBytes != 1<<30 || got.CPUs != 1 || got.Workers != 0 || got.lockTimeout != meaningGraphLockTimeout {
		t.Errorf("the zero budget resolves to %+v, want 1GB, 1 CPU, no worker and the day-long lock bound", got)
	}
}

// testGraphKind is a graph kind whose rows take 1 MiB each, so a graph of 4·M/5 rows needs M MB
// exactly where M is a multiple of 5.
var testGraphKind = MeaningGraphKind{Key: "test", BytesPerRow: 1 << 20}

// fakeGraph is one graph of a scheduler case: its partition and name, its need in MB (a multiple
// of 5), how long its build phase lasts, and how long it then waits before it returns. Where it is
// behind a graph that still runs when its build phase ends, it waits for that one's return too, as
// a build waits for an older partial build's snapshot.
type fakeGraph struct {
	partition, name string
	needMB          int64
	build, wait     time.Duration
	behind          string
}

func (g fakeGraph) asBuild() MeaningGraphBuild {
	return MeaningGraphBuild{Partition: g.partition, Kind: testGraphKind, Rows: 4 * g.needMB / 5,
		Index: pgmigrate.IndexBuild{Name: "test graph " + g.name, Table: g.partition, Index: g.name}}
}

// fakeLauncher plays each build the scheduler launches on the bubble's clock. At every launch it
// holds what really runs, which the scheduler learns of only later, to check's budget: the memory
// of every build that has not returned, the CPUs (1 + workers) of every build still in its build
// phase, fewer than twice the CPUs in flight, a free partition, and a graph over the memory budget
// alone. It records the launches in order and the most builds in flight at once.
type fakeLauncher struct {
	t      *testing.T
	check  GraphBuildBudget
	graphs map[string]fakeGraph
	sleep  func(time.Duration)

	mu       sync.Mutex
	next     uint32
	running  map[uint32]plannedGraph
	past     map[uint32]bool
	returned map[string]chan struct{}
	launched []string
	most     int
}

func (f *fakeLauncher) launch(_ context.Context, graph plannedGraph, done chan<- graphReturn) (graphLaunch, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	name := graph.Index.Index
	var memory int64
	cpus := 0
	for backend, g := range f.running {
		memory += g.memory
		if !f.past[backend] {
			cpus += 1 + f.check.Workers
		}
		if g.Partition == graph.Partition {
			f.t.Errorf("%s started on %s while %s still builds there", name, graph.Partition, g.Index.Index)
		}
		if g.overCap() {
			f.t.Errorf("%s started while %s, over the memory budget, builds; that one builds alone", name, g.Index.Index)
		}
	}
	if graph.overCap() && len(f.running) != 0 {
		f.t.Errorf("%s, over the memory budget, started beside %d builds; it builds alone", name, len(f.running))
	}
	if memory+graph.memory > f.check.MemoryBytes {
		f.t.Errorf("%s started with %d MB of builds that have not returned, %d MB with its own, past the budget of %d MB", name, memory>>20, (memory+graph.memory)>>20, f.check.MemoryBytes>>20)
	}
	if cpus+1+f.check.Workers > f.check.CPUs {
		f.t.Errorf("%s started with %d CPUs of builds in their build phase, %d with its own, past the budget of %d", name, cpus, cpus+1+f.check.Workers, f.check.CPUs)
	}
	if len(f.running) >= 2*f.check.CPUs {
		f.t.Errorf("%s started with %d builds in flight, at least twice the %d CPUs", name, len(f.running), f.check.CPUs)
	}
	f.next++
	backend := f.next
	f.running[backend] = graph
	f.launched = append(f.launched, name)
	f.most = max(f.most, len(f.running))
	spec := f.graphs[name]
	go func() {
		f.sleep(spec.build)
		f.mu.Lock()
		f.past[backend] = true
		var behind chan struct{}
		if spec.behind != "" && slices.ContainsFunc(f.runningNames(), func(n string) bool { return n == spec.behind }) {
			behind = f.returned[spec.behind]
		}
		f.mu.Unlock()
		f.sleep(spec.wait)
		if behind != nil {
			<-behind
		}
		f.mu.Lock()
		delete(f.running, backend)
		delete(f.past, backend)
		close(f.returned[name])
		f.mu.Unlock()
		done <- graphReturn{backend: backend}
	}()
	return graphLaunch{started: true, backend: backend}, nil
}

// runningNames is the names of the builds that have not returned; the caller holds mu.
func (f *fakeLauncher) runningNames() []string {
	names := make([]string, 0, len(f.running))
	for _, g := range f.running {
		names = append(names, g.Index.Index)
	}
	return names
}

func (f *fakeLauncher) pastBuild(_ context.Context, backends []uint32) ([]uint32, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var past []uint32
	for _, b := range backends {
		if f.past[b] {
			past = append(past, b)
		}
	}
	return past, nil
}

// runScheduler runs the scheduler at budget over graphs in a bubble, the launcher holding it to
// check, and answers the launcher once the scheduler has returned, having built every graph.
func runScheduler(t *testing.T, budget, check GraphBuildBudget, graphs []fakeGraph) *fakeLauncher {
	t.Helper()
	f := &fakeLauncher{t: t, check: check.resolved(), graphs: map[string]fakeGraph{}, running: map[uint32]plannedGraph{},
		past: map[uint32]bool{}, returned: map[string]chan struct{}{}}
	builds := make([]MeaningGraphBuild, 0, len(graphs))
	for _, g := range graphs {
		f.graphs[g.name] = g
		builds = append(builds, g.asBuild())
	}
	synctest.Test(t, func(t *testing.T) {
		// A goroutine of the bubble that waits on a channel made outside it is not durably
		// blocked, so the bubble's clock would never move past it.
		for _, g := range graphs {
			f.returned[g.name] = make(chan struct{})
		}
		// The builds' phases pass on the bubble's clock, so their sleeps are made here.
		f.sleep = time.Sleep
		built, err := graphScheduler{budget: budget.resolved(), launcher: f, clock: clock.Real()}.run(context.Background(), planMeaningGraphs(builds, budget))
		if err != nil || len(built) != len(graphs) {
			t.Errorf("the scheduler built %d graphs %v, %v; want all %d", len(built), built, err, len(graphs))
		}
	})
	return f
}

// TestMeaningGraphSchedulerKeepsItsBudgets plays the scheduler against a launcher that checks, at
// every start, what really runs (fakeLauncher): the memory of the builds that have not returned
// within the memory budget, the CPUs of those still in their build phase within the CPU budget,
// fewer than twice the CPU budget in flight, the graph's partition free, and a graph over the
// memory budget alone and last. A build's CPU claim ends once the scheduler's read of the progress
// view shows it past its build phase, so others start beside a build that only waits; its memory,
// its partition and its place in flight end only when it returns. The largest graph that fits
// starts first.
func TestMeaningGraphSchedulerKeepsItsBudgets(t *testing.T) {
	t.Parallel()
	t.Run("graphs waiting behind a long partial build", func(t *testing.T) {
		t.Parallel()
		budget := GraphBuildBudget{MemoryBytes: 4000 << 20, CPUs: 2}
		graphs := []fakeGraph{{partition: "p0", name: "p0_long", needMB: 600, build: 40 * time.Minute, wait: time.Second}}
		for p := 1; p <= 6; p++ {
			for k, need := range []int64{400, 250, 100} {
				graphs = append(graphs, fakeGraph{partition: fmt.Sprintf("p%d", p), name: fmt.Sprintf("p%d_%d", p, k), needMB: need + int64(5*p),
					build: time.Duration(30+7*p+11*k) * time.Second, wait: time.Second, behind: "p0_long"})
			}
		}
		graphs = append(graphs, fakeGraph{partition: "p1", name: "p1_huge", needMB: 5000, build: time.Minute, wait: time.Second})
		f := runScheduler(t, budget, budget, graphs)
		if f.launched[len(f.launched)-1] != "p1_huge" {
			t.Errorf("the graph over the memory budget started at %d of %d (%v), want last", slices.Index(f.launched, "p1_huge"), len(f.launched), f.launched)
		}
		if f.most != 2*budget.CPUs {
			t.Errorf("at most %d builds were in flight at once, want the cap, %d, reached while builds wait behind the long one", f.most, 2*budget.CPUs)
		}
	})
	t.Run("the largest graph that fits starts first", func(t *testing.T) {
		t.Parallel()
		graphs := []fakeGraph{
			{partition: "a", name: "a_100", needMB: 100, build: time.Minute},
			{partition: "b", name: "b_300", needMB: 300, build: time.Minute},
			{partition: "c", name: "c_200", needMB: 200, build: time.Minute},
		}
		roomy := GraphBuildBudget{MemoryBytes: 1 << 30, CPUs: 4}
		if f := runScheduler(t, roomy, roomy, graphs); !slices.Equal(f.launched, []string{"b_300", "c_200", "a_100"}) {
			t.Errorf("with room for all three they started %v, want largest first", f.launched)
		}
		tight := GraphBuildBudget{MemoryBytes: 400 << 20, CPUs: 2}
		if f := runScheduler(t, tight, tight, graphs); !slices.Equal(f.launched, []string{"b_300", "a_100", "c_200"}) {
			t.Errorf("within 400MB they started %v, want b_300, then a_100, the largest that fits beside it, then c_200", f.launched)
		}
	})
	t.Run("a build that only waits frees its CPU and keeps its memory and its partition", func(t *testing.T) {
		t.Parallel()
		budget := GraphBuildBudget{MemoryBytes: 1 << 30, CPUs: 1}
		waiting := []fakeGraph{
			{partition: "a", name: "a_waits", needMB: 300, build: time.Minute, wait: time.Hour},
			{partition: "b", name: "b_beside", needMB: 200, build: time.Minute},
		}
		if f := runScheduler(t, budget, budget, waiting); f.most != 2 {
			t.Errorf("at most %d builds ran at once, want b_beside started beside a_waits once a_waits only waited", f.most)
		}
		short := GraphBuildBudget{MemoryBytes: 495 << 20, CPUs: 1}
		if f := runScheduler(t, short, short, waiting); f.most != 1 {
			t.Errorf("at most %d builds ran at once within 495MB, want b_beside to wait for a_waits's memory", f.most)
		}
		samePartition := []fakeGraph{waiting[0], {partition: "a", name: "a_after", needMB: 200, build: time.Minute}}
		if f := runScheduler(t, budget, budget, samePartition); f.most != 1 {
			t.Errorf("at most %d builds ran at once on one partition, want a_after to wait for a_waits's return", f.most)
		}
	})
}
