package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/logtest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/pgmigrate"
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

var testGraphKind = MeaningGraphKind{Key: "test", BytesPerRow: 1 << 20}

type fakeGraph struct {
	partition, name string
	needMB          int64
	build, wait     time.Duration
	behind          string
	fails, refused  error
	progress        error
	beforeStatement bool
}

func (g fakeGraph) asBuild() MeaningGraphBuild {
	return MeaningGraphBuild{Partition: g.partition, Kind: testGraphKind, Rows: 4 * g.needMB / 5,
		Index: pgmigrate.IndexBuild{Name: "test graph " + g.name, Table: g.partition, Index: g.name}}
}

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
	f.launched = append(f.launched, name)
	if refused := f.graphs[name].refused; refused != nil {
		return graphLaunch{}, refused
	}
	f.next++
	backend := f.next
	f.running[backend] = graph
	f.most = max(f.most, len(f.running))
	spec := f.graphs[name]
	go func() {
		f.sleep(spec.build)
		f.mu.Lock()
		f.past[backend] = !spec.beforeStatement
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
		done <- graphReturn{backend: backend, err: spec.fails}
	}()
	return graphLaunch{started: true, backend: backend}, nil
}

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
		if err := f.graphs[f.running[b].Index.Index].progress; err != nil {
			return nil, err
		}
		if f.past[b] {
			past = append(past, b)
		}
	}
	return past, nil
}

func runScheduler(t *testing.T, budget, check GraphBuildBudget, graphs []fakeGraph) *fakeLauncher {
	t.Helper()
	f, built, err := playScheduler(t, budget, check, graphs)
	if err != nil || len(built) != len(graphs) {
		t.Errorf("the scheduler built %d graphs %v, %v; want all %d", len(built), built, err, len(graphs))
	}
	return f
}

func playScheduler(t *testing.T, budget, check GraphBuildBudget, graphs []fakeGraph) (f *fakeLauncher, built []string, err error) {
	t.Helper()
	f = &fakeLauncher{t: t, check: check.resolved(), graphs: map[string]fakeGraph{}, running: map[uint32]plannedGraph{},
		past: map[uint32]bool{}, returned: map[string]chan struct{}{}}
	builds := make([]MeaningGraphBuild, 0, len(graphs))
	for _, g := range graphs {
		f.graphs[g.name] = g
		builds = append(builds, g.asBuild())
	}
	synctest.Test(t, func(t *testing.T) {
		for _, g := range graphs {
			f.returned[g.name] = make(chan struct{})
		}
		f.sleep = time.Sleep
		built, err = graphScheduler{budget: budget.resolved(), launcher: f, clock: clock.Real()}.run(context.Background(), planMeaningGraphs(builds, budget))
	})
	return f, built, err
}

// TestAGraphBuildThatFailsHoldsNoGraphBehindIt holds a pass to building every other graph past one
// whose build fails: the largest graph, which every pass starts first, fails, and the pass builds
// the two behind it and answers their names with the failure. Control: a graph that cannot be
// started, as where the coordinator's connection is gone, ends the pass before the graph behind it,
// and the pass answers both errors.
func TestAGraphBuildThatFailsHoldsNoGraphBehindIt(t *testing.T) {
	t.Parallel()
	failure, refusal := errors.New("the build failed"), errors.New("the start failed")
	budget := GraphBuildBudget{MemoryBytes: 1 << 30, CPUs: 1}
	graphs := []fakeGraph{
		{partition: "a", name: "a_300", needMB: 300, build: time.Minute, fails: failure},
		{partition: "b", name: "b_200", needMB: 200, build: time.Minute},
		{partition: "c", name: "c_100", needMB: 100, build: time.Minute},
	}
	_, built, err := playScheduler(t, budget, budget, graphs)
	if !errors.Is(err, failure) || !slices.Equal(built, []string{"b_200", "c_100"}) {
		t.Errorf("the pass whose largest graph fails built %v and answered %v, want b_200 and c_100 built and the failure", built, err)
	}
	graphs[1].refused = refusal
	f, built, err := playScheduler(t, budget, budget, graphs)
	if !errors.Is(err, failure) || !errors.Is(err, refusal) || len(built) != 0 || !slices.Equal(f.launched, []string{"a_300", "b_200"}) {
		t.Errorf("control: the pass that could not start b_200 started %v, built %v and answered %v, want no start of c_100 and both errors", f.launched, built, err)
	}
}

// TestADeferredGraphBuildEndsThePassAndHidesNoFailure: a graph build that finds another session's
// index build, right before its statement or where it would start, ends the pass with no later start.
// The pass answers the deferral where no build failed, and the failure alone where one did, since
// the caller logs a deferral as a wait and a failure as an error. A graph build, a start and a read
// of the builds' progress that a migration run cancelled end the pass in the same way.
func TestADeferredGraphBuildEndsThePassAndHidesNoFailure(t *testing.T) {
	t.Parallel()
	t.Run("deferred", func(t *testing.T) {
		t.Parallel()
		requireThePassEndsAndHidesNoFailure(t, ErrIndexBuildDeferred)
	})
	t.Run("gave way", func(t *testing.T) {
		t.Parallel()
		requireThePassEndsAndHidesNoFailure(t, ErrIndexBuildGaveWay)
		gaveWay := fmt.Errorf("read the progress: %w", ErrIndexBuildGaveWay)
		budget := GraphBuildBudget{MemoryBytes: 1 << 30, CPUs: 1}
		f, built, err := playScheduler(t, budget, budget, []fakeGraph{
			{partition: "a", name: "a_300", needMB: 300, build: time.Minute, progress: gaveWay},
			{partition: "b", name: "b_200", needMB: 200, build: time.Minute},
		})
		if !slices.Equal(f.launched, []string{"a_300"}) || !slices.Equal(built, []string{"a_300"}) || !errors.Is(err, ErrIndexBuildGaveWay) {
			t.Errorf("the pass whose progress read gave way started %v, built %v and answered %v, want a_300 alone started and built, and the give-way", f.launched, built, err)
		}
		cancelled := fmt.Errorf("build the graph: %w", ErrIndexBuildGaveWay)
		f, built, err = playScheduler(t, budget, budget, []fakeGraph{
			{partition: "a", name: "a_300", needMB: 300, build: time.Minute, wait: 15 * time.Second, fails: cancelled},
			{partition: "b", name: "b_200", needMB: 200, build: time.Minute},
			{partition: "c", name: "c_100", needMB: 100, build: time.Minute},
		})
		if !slices.Equal(f.launched, []string{"a_300", "b_200"}) || f.most != 2 || !slices.Equal(built, []string{"b_200"}) || !errors.Is(err, ErrIndexBuildGaveWay) {
			t.Errorf("the pass whose build gave way past its build phase started %v, at most %d at once, built %v and answered %v, want b_200 started beside it and built, c_100 not started, and the give-way", f.launched, f.most, built, err)
		}
	})
}

// TestAProgressReadThatGaveWayIsNoFailedRead: a migration cancels each read of the builds' progress
// while the pass's one build runs. The first says that the pass starts no more builds, and no later
// one is logged as a read that failed.
//
//nolint:paralleltest // it swaps the default logger (logtest.SetDefault) to read the pass's lines.
func TestAProgressReadThatGaveWayIsNoFailedRead(t *testing.T) {
	records := &logtest.Recorder{}
	logtest.SetDefault(t, records)
	budget := GraphBuildBudget{MemoryBytes: 1 << 30, CPUs: 1}
	playScheduler(t, budget, budget, []fakeGraph{
		{partition: "a", name: "a_300", needMB: 300, build: time.Minute, progress: fmt.Errorf("read the progress: %w", ErrIndexBuildGaveWay)},
	})
	lines := map[string]int{}
	for _, record := range records.Records() {
		lines[record.Message]++
	}
	if lines[meaningGraphPassStopsLine] != 1 || lines[meaningGraphPhaseReadFailedLine] != 0 {
		t.Errorf("the pass logged %v, want %q once and no failed read", lines, meaningGraphPassStopsLine)
	}
}

func requireThePassEndsAndHidesNoFailure(t *testing.T, end error) {
	t.Helper()
	failure := errors.New("the build failed")
	ended := fmt.Errorf("build the graph: %w", end)
	budget := GraphBuildBudget{MemoryBytes: 1 << 30, CPUs: 1}
	for _, row := range []struct {
		name            string
		first, second   fakeGraph
		launched, built []string
		failed          bool
	}{
		{"right before the first statement", fakeGraph{fails: ended, beforeStatement: true}, fakeGraph{}, []string{"a_300"}, nil, false},
		{"at the second start", fakeGraph{}, fakeGraph{refused: ended}, []string{"a_300", "b_200"}, []string{"a_300"}, false},
		{"at the second start after a failure", fakeGraph{fails: failure}, fakeGraph{refused: ended}, []string{"a_300", "b_200"}, nil, true},
		{"right before the second statement after a failure", fakeGraph{fails: failure}, fakeGraph{fails: ended, beforeStatement: true}, []string{"a_300", "b_200"}, nil, true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.first.partition, row.first.name, row.first.needMB, row.first.build = "a", "a_300", 300, time.Minute
			row.second.partition, row.second.name, row.second.needMB, row.second.build = "b", "b_200", 200, time.Minute
			f, built, err := playScheduler(t, budget, budget, []fakeGraph{row.first, row.second,
				{partition: "c", name: "c_100", needMB: 100, build: time.Minute}})
			if !slices.Equal(f.launched, row.launched) || !slices.Equal(built, row.built) {
				t.Errorf("the pass started %v and built %v, want %v started and %v built", f.launched, built, row.launched, row.built)
			}
			if errors.Is(err, failure) != row.failed || errors.Is(err, end) == row.failed {
				t.Errorf("the pass answered %v, want the failure alone %t and else %v", err, row.failed, end)
			}
		})
	}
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
