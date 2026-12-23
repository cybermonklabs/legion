package runner

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/tools/models/internal/checker"
	"github.com/sjawhar/legion/tools/models/internal/manifest"
	"github.com/sjawhar/legion/tools/models/internal/selection"
	"github.com/sjawhar/legion/tools/models/internal/verdict"
)

// fitMeter counts the --jobs slots and the JVM heaps in use at once over a run, and their peaks.
type fitMeter struct {
	mu                sync.Mutex
	slots, peakSlots  int
	heapGiB, peakHeap float64
}

func (fm *fitMeter) add(slots int, gib float64) {
	fm.mu.Lock()
	defer fm.mu.Unlock()
	fm.slots, fm.heapGiB = fm.slots+slots, fm.heapGiB+gib
	fm.peakSlots, fm.peakHeap = max(fm.peakSlots, fm.slots), max(fm.peakHeap, fm.heapGiB)
}

// meteredServer is a fake Apalache server whose heap, its JVM_ARGS' -Xmx, counts from its start to
// its stop.
type meteredServer struct {
	Server
	meter *fitMeter
	gib   float64
	once  sync.Once
}

func (s *meteredServer) Stop() *time.Duration {
	s.once.Do(func() { s.meter.add(0, -s.gib) })
	return s.Server.Stop()
}

// xmxGiB reads the -Xmx size of a JVM command line or JVM_ARGS.
func xmxGiB(t *testing.T, args []string) float64 {
	t.Helper()
	for _, arg := range args {
		if size, ok := strings.CutPrefix(arg, "-Xmx"); ok {
			n, err := strconv.ParseFloat(size[:len(size)-1], 64)
			if err != nil || !strings.ContainsAny(size[len(size)-1:], "gG") {
				t.Fatalf("heap %q: want whole GiB", arg)
			}
			return n
		}
	}
	t.Fatalf("no -Xmx in %v", args)
	return 0
}

// fitTree writes what the runner reads of m into root: its main file, which declares the runs its
// faults' tests name, and each fault's patch, which changes one line of it; and, for its Go tests,
// their module and package.
func fitTree(t *testing.T, root string, m manifest.Model) {
	t.Helper()
	main := filepath.Join(m.Dir, m.Quint.Main)
	lines := []string{"module " + m.Quint.Module + " {"}
	for _, f := range m.Faults {
		for _, run := range f.Tests {
			if line := "  run " + run + " = true"; !slices.Contains(lines, line) {
				lines = append(lines, line)
			}
		}
	}
	lines = append(lines, "  val state = 0", "}")
	file(t, root, main, strings.Join(lines, "\n")+"\n")
	hunk := fmt.Sprintf("--- a/%s\n+++ b/%s\n@@ -1,%d +1,%d @@\n", main, main, len(lines), len(lines))
	for _, line := range lines {
		if line == "  val state = 0" {
			hunk += "-" + line + "\n+  val state = 1\n"
		} else {
			hunk += " " + line + "\n"
		}
	}
	for _, f := range m.Faults {
		file(t, root, f.Patch, hunk)
	}
	for _, test := range m.GoTests {
		file(t, root, filepath.Join(test.Module, "go.mod"), "go 1.27.3\n")
		file(t, root, filepath.Join(test.Module, test.Package, "lock_test.go"), "package lock\n")
	}
	file(t, root, manifest.ToolRows, "")
}

// fitModels pairs the repository's AgentSession model with a small test-only Quint schedule.
func fitModels(t *testing.T) []manifest.Model {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "..", manifest.Path))
	if err != nil {
		t.Fatal(err)
	}
	var catalog struct{ Models []json.RawMessage }
	if err := json.Unmarshal(data, &catalog); err != nil {
		t.Fatal(err)
	}
	var agentsession manifest.Model
	for _, raw := range catalog.Models {
		m, err := manifest.ModelOf(raw)
		if err != nil {
			t.Fatal(err)
		}
		if m.ID == "agentsession" {
			agentsession = m
			break
		}
	}
	if agentsession.ID == "" {
		t.Fatal("the manifest has no agentsession entry")
	}
	// Keep the ordinary and isolated TLC checks independent of retired catalog entries.
	fixture, err := manifest.ModelOf([]byte(`{
		"id":"fit-fixture", "kind":"quint", "dir":"fit-fixture",
		"quint":{"main":"fixture.qnt","module":"fixture","tests":["fixture.qnt"]},
		"properties":[
			{"name":"mutex","kind":"hold"},
			{"name":"mutexProved","kind":"hold","stage":"inductive"},
			{"name":"bothEntered","kind":"witness"},
			{"name":"lockAgrees","kind":"hold","go_test":"replay"}
		],
		"go_tests":[{"name":"replay","module":"example","package":"./lock","run":"^TestLock$"}],
		"faults":[
			{"name":"without-guard","patch":"fit-fixture/without-guard.patch","violates":"mutex"},
			{"name":"without-guard-proved","patch":"fit-fixture/without-guard.patch","violates":"mutexProved"}
		],
		"depths":{"deep":{
			"simulate":{"samples":200000,"steps":30,"timeout":"5m"},
			"exhaustive":{"workers":2,"heap":"4G","view":"SymView"},
			"inductive":{"invariant":"mutexInductive","timeout":"5m"}
		}}
	}`))
	if err != nil {
		t.Fatal(err)
	}
	if got, want := manifest.Fit(fixture, "deep", "", manifest.HostedRunner), (manifest.FitResult{Jobs: 4, WorstMinutes: 152, HeapGiB: 10.5, Fits: true}); got != want {
		t.Fatalf("fit fixture schedule = %+v, want %+v", got, want)
	}
	return []manifest.Model{agentsession, fixture}
}

// fitRun runs m's deep depth at --jobs jobs on the fake clock, every checker taking its full bound
// and missing every search, and gives the run's end, its peak slots and its peak heaps.
func fitRun(t *testing.T, m manifest.Model, jobs int) (time.Duration, *fitMeter) {
	t.Helper()
	root := t.TempDir()
	fitTree(t, root, m)
	s := &session{Runner: Runner{Root: root, Stdout: io.Discard, Stderr: io.Discard}, work: t.TempDir(),
		options: Options{Depth: "deep", Jobs: jobs}, env: checker.Environment(), java: true, apalache: "0.62.4"}
	s.env["QUINT_HOME"] = "/quint-home"
	servers := withFakeServers(t, s)
	meter := &fitMeter{}
	s.StartServer = func(ctx context.Context, c checker.Command, port int) (Server, error) {
		srv, err := servers.start(ctx, c, port)
		if err != nil {
			return nil, err
		}
		gib := xmxGiB(t, strings.Fields(c.Env["JVM_ARGS"]))
		meter.add(0, gib)
		return &meteredServer{Server: srv, meter: meter, gib: gib}, nil
	}
	s.Packages = func(_ context.Context, test manifest.GoTest) (map[string][]string, error) {
		return map[string][]string{filepath.Join(test.Module, test.Package): nil}, nil
	}
	s.Capture = fitClockCapture(t, meter, jobs, func(c checker.Command) checker.Output {
		if isVerify(c) {
			return checker.Output{Text: indOK}
		}
		return reply(c)
	})
	var props []manifest.Property
	for _, p := range m.Properties {
		if p.ChecksAt("deep") {
			props = append(props, p)
		}
	}
	m.Properties = props
	return timedFitRun(t, s, selection.Model{Model: m, Stages: manifest.QuintStages}), meter
}

func fitClockCapture(t *testing.T, meter *fitMeter, jobs int, respond func(checker.Command) checker.Output) func(context.Context, checker.Command) checker.Output {
	t.Helper()
	return func(ctx context.Context, c checker.Command) checker.Output {
		if c.Args[0] == "git" {
			return checker.Capture(ctx, c)
		}
		bound := c.Timeout
		if bound == 0 {
			bound = checker.Timeout
		}
		if !c.Deadline.IsZero() {
			bound = time.Until(c.Deadline)
		}
		slots, gib := 1, 0.0
		if isTLC(c) {
			workers, err := strconv.Atoi(c.Args[slices.Index(c.Args, "-workers")+1])
			if err != nil {
				t.Fatal(err)
			}
			slots, gib = min(workers, jobs), xmxGiB(t, c.Args)+manifest.TLCOverheadGiB
		}
		meter.add(slots, gib)
		defer meter.add(-slots, -gib)
		select {
		case <-ctx.Done():
			return checker.Output{Code: -1, Problem: ctx.Err().Error()}
		case <-time.After(bound):
		}
		out := respond(c)
		out.Elapsed = new(bound)
		return out
	}
}

func timedFitRun(t *testing.T, s *session, model selection.Model) time.Duration {
	t.Helper()
	var end time.Duration
	synctest.Test(t, func(t *testing.T) {
		start := time.Now()
		s.model(t.Context(), model, nil)
		end = time.Since(start)
	})
	return end
}

func TestHeavyTLCStopsTranspilerBeforeChecking(t *testing.T) {
	m := fitModels(t)[1]
	heavy := *m.Depths["deep"].Exhaustive
	heavy.Heap = "12G"
	d := m.Depths["deep"]
	d.Exhaustive = &heavy
	m.Depths["deep"] = d
	fit := manifest.FitAt(m, "deep", "", manifest.HostedRunner, 2)
	_, meter := fitRun(t, m, 2)
	if fit.HeapGiB != 12.25 || meter.peakHeap != 12.25 || meter.heapGiB != 0 {
		t.Fatalf("isolated TLC: fit peak %.2f GiB, runner peak %.2f GiB, remaining %.2f GiB", fit.HeapGiB, meter.peakHeap, meter.heapGiB)
	}
}

func TestWaitingJavaDoesNotBlockNonJavaChecks(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx := t.Context()
		slots := newSlots(2)
		if err := slots.acquire(ctx, 1, true); err != nil {
			t.Fatal(err)
		}
		java, cpu := make(chan error, 1), make(chan error, 1)
		go func() { java <- slots.acquire(ctx, 1, true) }()
		synctest.Wait()
		go func() { cpu <- slots.acquire(ctx, 1, false) }()
		synctest.Wait()
		select {
		case err := <-cpu:
			if err != nil {
				t.Fatal(err)
			}
		default:
			t.Error("a waiting Java check blocked the available CPU slot")
		}
		select {
		case <-java:
			t.Fatal("two Java checks acquired slots at once")
		default:
		}
		slots.release(1, true)
		if err := <-java; err != nil {
			t.Fatal(err)
		}
	})
}

// The fit rule's schedule (manifest.Fit) is a model of this runner. Run on a fake clock with every
// checker taking its full bound and every search missing, the runner holds the slots and the heaps
// at once that the model says. Checkers that ask for slots at the same instant are served in
// goroutine order, which no model fixes; such ties move the runner's end, mostly earlier, so the
// test holds the end to the model's W(J) plus a one-minute allowance, with no lower bound.
func TestFitMatchesRunnerOnAFakeClock(t *testing.T) {
	models := fitModels(t)
	for _, tc := range []struct {
		model manifest.Model
		jobs  int
	}{{models[0], 4}, {models[0], 3}, {models[0], 1}, {models[1], 4}} {
		t.Run(fmt.Sprintf("%s/jobs=%d", tc.model.ID, tc.jobs), func(t *testing.T) {
			fit := manifest.FitAt(tc.model, "deep", "", manifest.HostedRunner, tc.jobs)
			end, meter := fitRun(t, tc.model, tc.jobs)
			t.Logf("the runner ended at %.2f minutes and held %v GiB of heaps; the model's W is %v and H %v", end.Minutes(), meter.peakHeap, fit.WorstMinutes, fit.HeapGiB)
			if end.Minutes() > fit.WorstMinutes+1 {
				t.Errorf("the runner ended at %.2f minutes, more than a minute after the model's %v", end.Minutes(), fit.WorstMinutes)
			}
			if want := manifest.PeakSlots(tc.model, "deep", "", tc.jobs); meter.peakSlots != want {
				t.Errorf("peak slots %d, the model's %d", meter.peakSlots, want)
			}
			if meter.peakHeap != fit.HeapGiB {
				t.Errorf("peak heaps %v GiB, the model's %v", meter.peakHeap, fit.HeapGiB)
			}
		})
	}
}

// This Lean fixture covers a cold build, axioms, a Go comparison, fuzzing, and two
// faults that both touch the Lean source. One fault reaches the axioms checker;
// the other must rebuild the executable before the Go comparison can catch it.
func TestLeanFitMatchesRunnerOnAFakeClock(t *testing.T) {
	for _, jobs := range []int{1, 2} {
		t.Run(fmt.Sprintf("jobs=%d", jobs), func(t *testing.T) {
			r, model, _ := leanFixture(t)
			model.Properties = []manifest.Property{
				{Name: "T1", Theorem: "Airlock.T1"},
				{Name: "goAgrees", GoTest: "comparison"},
			}
			model.GoTests = []manifest.GoTest{
				{Name: "comparison", Module: "mod", Package: "./checks", Run: "^TestComp$", Fuzz: "FuzzComp"},
			}
			model.Depths = map[string]manifest.Depth{"deep": {Fuzz: "30m"}}
			model.Stages = []string{"build", "axioms", "go-tests", "fuzz"}
			model.Faults = []manifest.Fault{
				{Name: "break-proof", Patch: "break.patch", Violates: "T1"},
				{Name: "break-replay", Patch: "break.patch", Violates: "goAgrees"},
			}
			file(t, r.Root, "mod/go.mod", "module example.com\n\ngo 1.27.3\n")
			file(t, r.Root, "lean/Input.lean", "def broken := false\n")
			file(t, r.Root, "break.patch", "--- a/lean/Input.lean\n+++ b/lean/Input.lean\n@@ -1 +1 @@\n-def broken := false\n+def broken := true\n")
			cache := t.TempDir()
			s := &session{Runner: r, work: t.TempDir(), options: Options{Depth: "deep", Jobs: jobs}, env: checker.Environment()}
			meter := &fitMeter{}
			s.Capture = fitClockCapture(t, meter, jobs, func(c checker.Command) checker.Output {
				return leanFitReply(t, c, cache)
			})
			end := timedFitRun(t, s, model)
			wantRows := map[string]bool{
				"build/": true, "axioms/": true, "go-tests/": true, "fuzz/": true,
				"axioms/break-proof": true, "go-tests/break-replay": true,
			}
			for _, row := range s.results.Rows {
				key := row.Stage + "/" + row.Fault
				if !wantRows[key] || row.Verdict.Status != verdict.Pass {
					t.Errorf("unexpected row %s: %+v", key, row.Verdict)
				}
				delete(wantRows, key)
			}
			if len(wantRows) != 0 {
				t.Errorf("missing completed rows: %v", wantRows)
			}
			fit := manifest.FitAt(model.Model, "deep", "", manifest.HostedRunner, jobs)
			if end.Minutes() != fit.WorstMinutes {
				t.Errorf("Lean runner took %s, fit predicts %g minutes", end, fit.WorstMinutes)
			}
			if want := manifest.PeakSlots(model.Model, "deep", "", jobs); meter.peakSlots != want {
				t.Errorf("Lean runner used %d slots, fit predicts %d", meter.peakSlots, want)
			}
		})
	}
}

func leanFitReply(t *testing.T, c checker.Command, cache string) checker.Output {
	t.Helper()
	switch c.Args[0] {
	case "lake":
		if slices.Equal(c.Args, []string{"lake", "build"}) {
			file(t, c.Dir, ".lake/build/bin/airlock-model", contents(t, filepath.Join(c.Dir, "Input.lean")))
			return checker.Output{Text: "Build completed successfully.\n"}
		}
	case "bash":
		if c.SplitStderr && manifest.RegularFile(c.Args[1]) {
			if contents(t, filepath.Join(c.Dir, "Input.lean")) == "def broken := true\n" {
				return checker.Output{Code: 1, Text: "'Airlock.T1' depends on axioms: [sorryAx]\n"}
			}
			return checker.Output{Text: "'Airlock.T1' does not depend on any axioms\n"}
		}
	case "go":
		switch c.Args[1] {
		case "list":
			return checker.Output{Text: goPackage + "\n"}
		case "env":
			return checker.Output{Text: cache + "\n"}
		case "test":
			if !slices.Contains(c.Args, "-json") {
				break
			}
			broken := contents(t, c.Env["MODEL_EXE"]) == "def broken := true\n"
			if slices.Contains(c.Args, "-fuzz") {
				return checker.Output{Text: goEvents("FuzzComp", "pass")}
			}
			if broken {
				return checker.Output{Code: 1, Text: goEvents("TestComp", "fail")}
			}
			return checker.Output{Text: goEvents("TestComp", "pass")}
		}
	}
	t.Errorf("unexpected Lean fit command: %v", c.Args)
	return checker.Output{Code: -1, Problem: "unexpected command"}
}
