package manifest

import (
	"encoding/json"
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func fitCatalogModel(t *testing.T, id string) Model {
	t.Helper()
	catalog, err := read(filepath.Join("..", "..", "..", ".."))
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range catalog.models {
		if entry, ok := item.(object); ok && entry.text("id") == id {
			return Manifest{models: []any{entry}, root: catalog.root}.Models()[0]
		}
	}
	t.Fatalf("the manifest has no %s entry", id)
	return Model{}
}

func fixtureModel(t *testing.T, f *fixture) Model {
	t.Helper()
	data, err := json.Marshal(f.model)
	if err != nil {
		t.Fatal(err)
	}
	m, err := ModelOf(data)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

// The hosted deep run of agentsession is one job for each leg of its depths.deep.legs: select
// --depth deep --lists routes each leg by Fit on that leg alone. The holds leg runs all 34 faults,
// so its serial cap includes 47 patch applications. Four slots keep the leg within the hosted time
// limit, even when the commands take their full caps.
func TestFitReplacesSerialCap(t *testing.T) {
	m := fitCatalogModel(t, "agentsession")
	if serial := FitAt(m, "deep", "holds", HostedRunner, 1); serial.WorstMinutes != (679*time.Minute + 55*time.Second).Minutes() {
		t.Fatalf("W(1), the serial sum = %v minutes, want 679m55s", serial.WorstMinutes)
	}
	if got, want := Fit(m, "deep", "holds", HostedRunner), (FitResult{Jobs: 4, WorstMinutes: (257*time.Minute + 10*time.Second).Minutes(), HeapGiB: 10.5, Fits: true}); got != want {
		t.Fatalf("Fit = %+v, want %+v", got, want)
	}
	f := newFixture(t)
	delete(f.depth("deep"), "simulate")
	f.depth("deep")["exhaustive"].(fields)["timeouts"] = fields{"hold": "120m", "witness": "120m", "fault": "120m", "transpile": "1s"}
	f.valid(1)
	if got := Fit(fixtureModel(t, f), "deep", "", HostedRunner); !got.Fits || got.Jobs != 4 || got.WorstMinutes >= 360 {
		t.Fatalf("Fit = %+v, want a fit at --jobs 4 well inside the 360 serial minutes", got)
	}
}

// commandShape is one command of a fit schedule: its bound, its slots, its heap and its kind.
type commandShape struct {
	bound                     time.Duration
	used                      int
	heap                      float64
	java, resident, inductive bool
}

// scheduledCommands counts the commands that Fit schedules for these deep stages and properties.
func scheduledCommands(m Model, stages []string, props []Property, jobs int) map[commandShape]int {
	s := plannedSchedule(m, "deep", stages, props, jobs, TranspileHeapGiB, isolatesJava(m, "deep", stages))
	commands := map[commandShape]int{}
	for _, n := range s.plan.nodes {
		if n.kind == orderCommand {
			commands[commandShape{n.forTime, n.used, n.heap, n.java, n.resident, n.inductive}]++
		}
	}
	return commands
}

// deepLegsGap names each command whose count differs between the whole deep depth and its legs
// together. Each leg after the first that lists typecheck runs typecheck again. The gap is empty
// when the legs run every command of the depth, at the same bound, slots and heap.
func deepLegsGap(m Model, jobs int) []string {
	_, all, _ := selected(m, "deep", "")
	want, got := scheduledCommands(m, nil, all, jobs), map[commandShape]int{}
	repeats := -1
	for _, leg := range m.Depths["deep"].Legs {
		stages, props, _ := selected(m, "deep", leg.Name)
		if slices.Contains(stages, "typecheck") {
			repeats++
		}
		for c, n := range scheduledCommands(m, stages, props, jobs) {
			got[c] += n
		}
	}
	for c, n := range scheduledCommands(m, []string{"typecheck"}, all, jobs) {
		want[c] += max(0, repeats) * n
	}
	var gap []string
	for c, n := range want {
		if got[c] != n {
			gap = append(gap, fmt.Sprintf("%+v: the depth runs %d, the legs %d", c, n, got[c]))
		}
	}
	for c, n := range got {
		if _, ok := want[c]; !ok {
			gap = append(gap, fmt.Sprintf("%+v: the depth runs 0, the legs %d", c, n))
		}
	}
	slices.Sort(gap)
	return gap
}

// Each leg of agentsession's deep depth runs as its own hosted job, so each must fit HostedRunner
// at --jobs 4, at the figures its bounds in the catalog give. Together the legs must run every
// command that the whole depth runs, and Leg.Select must give them every fault, each to one leg:
// splitting the depth into jobs drops no property, fault or bound.
func TestFitAgentsessionDeepLegsFitAndCoverTheDepth(t *testing.T) {
	m := fitCatalogModel(t, "agentsession")
	legs := m.Depths["deep"].Legs
	hosted := map[string]FitResult{
		"holds":     {Jobs: 4, WorstMinutes: (257*time.Minute + 10*time.Second).Minutes(), HeapGiB: 10.5, Fits: true},
		"witnesses": {Jobs: 4, WorstMinutes: 52, HeapGiB: 10.5, Fits: true},
	}
	if len(legs) != len(hosted) {
		t.Fatalf("agentsession has %d deep legs, want the %d legs that the hosted runner runs", len(legs), len(hosted))
	}
	for _, leg := range legs {
		want, ok := hosted[leg.Name]
		if !ok {
			t.Fatalf("agentsession has deep leg %s, want only %v", leg.Name, slices.Sorted(maps.Keys(hosted)))
		}
		if got := Fit(m, "deep", leg.Name, HostedRunner); got != want {
			t.Errorf("deep leg %s: Fit = %+v, want %+v", leg.Name, got, want)
		}
	}
	if serial := FitAt(m, "deep", "witnesses", HostedRunner, 1); serial.WorstMinutes != 82 {
		t.Errorf("witnesses W(1), the serial sum = %v minutes, want 82", serial.WorstMinutes)
	}
	if len(m.Faults) != 34 {
		t.Fatalf("agentsession has %d faults, want its 34", len(m.Faults))
	}
	deep := m
	deep.Properties = slices.DeleteFunc(slices.Clone(m.Properties), func(p Property) bool { return !p.ChecksAt("deep") })
	runs := make(map[string][]string, len(m.Faults))
	for _, leg := range legs {
		var got, want []string
		for _, f := range leg.Select(deep).Faults {
			got = append(got, f.Name)
			runs[f.Name] = append(runs[f.Name], leg.Name)
		}
		for _, f := range m.Faults {
			if slices.Contains(leg.Properties, f.Violates) {
				want = append(want, f.Name)
			}
		}
		if !slices.Equal(got, want) {
			t.Errorf("deep leg %s: Leg.Select gives faults %q, want %q, the faults of the properties it lists", leg.Name, got, want)
		}
	}
	for _, f := range m.Faults {
		if len(runs[f.Name]) != 1 {
			t.Errorf("fault %s runs in deep legs %q, want exactly one", f.Name, runs[f.Name])
		}
	}
	if gap := deepLegsGap(m, HostedRunner.CPUs); len(gap) != 0 {
		t.Errorf("the deep legs do not run the whole depth's commands:\n%s", strings.Join(gap, "\n"))
	}
	d := m.Depths["deep"]
	d.Legs = slices.Clone(d.Legs)
	i := slices.IndexFunc(d.Legs, func(l Leg) bool { return slices.Contains(l.Stages, "test") })
	if i < 0 {
		t.Fatal("no deep leg runs the test stage")
	}
	d.Legs[i].Stages = slices.DeleteFunc(slices.Clone(d.Legs[i].Stages), func(s string) bool { return s == "test" })
	dropped := m
	dropped.Depths = maps.Clone(m.Depths)
	dropped.Depths["deep"] = d
	if gap := deepLegsGap(dropped, HostedRunner.CPUs); len(gap) == 0 {
		t.Errorf("leg %s without its test stage shows no gap", d.Legs[i].Name)
	}
}

func TestFitAllowsBaselineToQueueBeforeFaults(t *testing.T) {
	m := fitCatalogModel(t, "role-epoch")
	if got := FitAt(m, "deep", "", HostedRunner, 4); got.WorstMinutes < 240 {
		t.Fatalf("FitAt(4) = %+v, does not cover the legal 240-minute queue order", got)
	}
}

func TestFitCoversInterleavedWorkerRequests(t *testing.T) {
	m := fitCatalogModel(t, "role-epoch")
	want := (422*time.Minute + 15*time.Second).Minutes()
	if got := FitAt(m, "deep", "", HostedRunner, 2); got.WorstMinutes < want {
		t.Fatalf("FitAt(2) = %+v, below %g minutes with the two Go requests interleaved", got, want)
	}
}

func TestFitOrderSearchCoversHeadOfLineBlocking(t *testing.T) {
	var p orderPlan
	p.command(2, 1, false, 0, 2*time.Minute, func() {})
	p.command(2, 1, false, 0, 2*time.Minute, func() {})
	p.command(2, 2, false, 0, time.Minute, func() {})
	if got, _, complete := p.longest(2, orderStateLimit, false); !complete || got.high != 5*time.Minute {
		t.Fatalf("worst time = %s (complete %t), want 5m", got.high, complete)
	}
}

func TestFitOrderSearchReleasesJavaAfterARequest(t *testing.T) {
	var p orderPlan
	for _, c := range []struct {
		slots int
		java  bool
		bound time.Duration
	}{
		{1, false, 3 * time.Minute}, {2, false, time.Minute}, {1, false, 5 * time.Minute},
		{1, true, 3 * time.Minute}, {2, true, 2 * time.Minute}, {2, true, 3 * time.Minute},
	} {
		heap := 0.0
		if c.java {
			heap = 1
		}
		p.command(3, c.slots, c.java, heap, c.bound, func() {})
	}
	if got, _, complete := p.longest(3, orderStateLimit, true); !complete || got.high != 13*time.Minute {
		t.Fatalf("worst time = %s (complete %t), want 13m", got.high, complete)
	}
}

// Increasing just the simulate cap to 30m makes agentsession's holds leg exceed the hosted time limit.
func TestFitRefusesOversizedLeg(t *testing.T) {
	m := fitCatalogModel(t, "agentsession")
	m.Depths["deep"].Simulate.SimulateTimeout = 30 * time.Minute
	if at := FitAt(m, "deep", "holds", HostedRunner, 4); at.WorstMinutes != (308*time.Minute+50*time.Second).Minutes() || at.Fits {
		t.Fatalf("FitAt(4) = %+v, want W 308m50s and no fit", at)
	}
	got := Fit(m, "deep", "holds", HostedRunner)
	if got.Fits || got.Jobs != 0 || !strings.Contains(got.Reason, "at --jobs 4, the time term: 323.83 of 288 minutes") {
		t.Fatalf("Fit = %+v, want no fit, naming the time term and 323.83 of 288 minutes", got)
	}
	for _, jobs := range []int{3, 2, 1} {
		if at := FitAt(m, "deep", "holds", HostedRunner, jobs); at.Fits || !strings.Contains(at.Reason, "the time term") {
			t.Fatalf("FitAt(%d) = %+v, want the time term to break", jobs, at)
		}
	}
	f := newFixture(t)
	f.depth("deep")["exhaustive"].(fields)["timeouts"] = fields{"hold": "280m", "transpile": "1s"}
	reason := Fit(fixtureModel(t, f), "deep", "", HostedRunner).Reason
	if !strings.Contains(reason, "the time term") {
		t.Fatalf("reason = %q, want the time term", reason)
	}
	f.refused("depths.deep", reason)
}

// H(J) comes from the same schedule as W(J): the heaps of the JVMs that run at once.
func TestFitMemoryFromTheSchedule(t *testing.T) {
	m := fitCatalogModel(t, "agentsession")
	for jobs, want := range map[int]float64{4: 10.5, 3: 9.25, 2: 6.25, 1: 6.25} {
		if got := FitAt(m, "deep", "holds", HostedRunner, jobs).HeapGiB; got != want {
			t.Errorf("H(%d) = %v GiB, want %v", jobs, got, want)
		}
		if got := legSpan(m, "deep", "holds", jobs, 4).peakHeap; got != want+2 {
			t.Errorf("H(%d) with the transpile server at 4G = %v GiB, want %v", jobs, got, want+2)
		}
	}
	m.Depths["deep"].Exhaustive.Heap = "6G"
	if at := FitAt(m, "deep", "holds", HostedRunner, 4); at.HeapGiB != 14.5 || at.Fits {
		t.Fatalf("FitAt(4) with a 6G TLC heap = %+v, want 14.5 GiB and no fit", at)
	}
	got := Fit(m, "deep", "holds", HostedRunner)
	if got.Fits || !strings.Contains(got.Reason, "at --jobs 4, the memory term: 15.5 of 14 GiB") || !strings.Contains(got.Reason, "at --jobs 3, the time term") {
		t.Fatalf("Fit with a 6G TLC heap = %+v, want memory named at --jobs 4 and time at --jobs 3", got)
	}
}

func TestFitAirlock(t *testing.T) {
	want := FitResult{Jobs: 4, WorstMinutes: 52, HeapGiB: 0, Fits: true}
	if got := Fit(fitCatalogModel(t, "airlock"), "deep", "", HostedRunner); got != want {
		t.Fatalf("airlock: Fit = %+v, want %+v", got, want)
	}
}

func TestFitReservesAnomalyAllowanceAtHardLimit(t *testing.T) {
	m := fitCatalogModel(t, "airlock")
	r := HostedRunner
	r.LimitMinutes = 84
	got := FitAt(m, "deep", "", r, 4)
	if got.Fits || !strings.Contains(got.Reason, "the hard time limit:") || strings.Contains(got.Reason, "the time term:") {
		t.Fatalf("FitAt = %+v, want only a hard-limit refusal for the anomaly allowance", got)
	}
}

func TestFitAllowanceCoversZeroGitOrderingAndReplay(t *testing.T) {
	data, err := os.ReadFile("testdata/order-replay-fixture.json")
	if err != nil {
		t.Fatal(err)
	}
	m, err := ModelOf(data)
	if err != nil {
		t.Fatal(err)
	}
	stages, props, err := selected(m, "deep", "ordering-and-replay")
	if err != nil {
		t.Fatal(err)
	}
	const jobs = 4
	full := legSpan(m, "deep", "ordering-and-replay", jobs, TranspileHeapGiB).high
	s := newSchedule(jobs, TranspileHeapGiB)
	s.run(m, "deep", stages, props)
	patches := 0
	for i, command := range s.plan.nodes {
		if command.kind == orderCommand && command.forTime == FaultPatchBound {
			s.plan.nodes[i].forTime = 0
			patches++
		}
	}
	if patches != 4 {
		t.Fatalf("found %d patch commands, want 4", patches)
	}
	short, _, complete := s.plan.longest(jobs, orderStateLimit, false)
	if !complete || short.high != 252*time.Minute {
		t.Fatalf("zero-time Git search = %s (complete %t), want 252m", short.high, complete)
	}
	if overshoot := short.high - full; overshoot <= 0 || overshoot > ScheduleAnomalyAllowance {
		t.Fatalf("zero-time Git overshoot %s, want a positive overshoot within %s", overshoot, ScheduleAnomalyAllowance)
	}
}

func TestFitExplainsFamilySerialBound(t *testing.T) {
	m := fitCatalogModel(t, "role-epoch")
	m.Inputs = append(m.Inputs, Input{Depth: "deep", Family: "sharded", Timeout: "1m"})
	got := FitAt(m, "deep", "", HostedRunner, 4)
	if got.Fits || !strings.Contains(got.Reason, "the leg includes a family deadline shared by several commands") ||
		!strings.Contains(got.Reason, "the estimate is the sum of the command bounds") {
		t.Fatalf("FitAt = %+v, want refusal explaining the serial family bound", got)
	}
}

func TestFitChargesResidentTranspilerOnlyWhereItCanStay(t *testing.T) {
	f := newFixture(t)
	f.depth("deep")["exhaustive"].(fields)["heap"] = "12G"
	f.depth("deep")["exhaustive"].(fields)["workers"] = 2
	m := fixtureModel(t, f)
	fit := FitAt(m, "deep", "", HostedRunner, 2)
	if !fit.Fits || fit.HeapGiB != 12.25 {
		t.Fatalf("isolated: %+v, want fit with 12.25 GiB peak", fit)
	}
	resident := spanWithTranspiler(m, "deep", nil, m.Properties, 2, TranspileHeapGiB, false)
	if resident.peakHeap != 14.25 || resident.peakHeap <= checkerHeapLimit(HostedRunner) {
		t.Fatalf("resident control: %.2f GiB, want 14.25 GiB and no fit", resident.peakHeap)
	}
}

// Each leg is checked against the hosted runner's limits on its own.
func TestFitJudgesEachDeepLeg(t *testing.T) {
	f := newFixture(t)
	f.addGo(f.model, "replay")
	addComparison(f.model, "agrees", "replay")
	f.model["faults"] = []fields{}
	deep := f.depth("deep")
	deep["legs"] = []fields{
		{"name": "quint", "stages": []string{"typecheck", "simulate", "exhaustive"}},
		{"name": "go", "stages": []string{"go-tests"}},
	}
	timeouts := fields{"hold": "100m", "witness": "100m", "transpile": "1m"}
	deep["exhaustive"].(fields)["timeouts"] = timeouts
	model := f.load().Models()[0]
	quint, goTests := Fit(model, "deep", "quint", HostedRunner), Fit(model, "deep", "go", HostedRunner)
	if !quint.Fits || !goTests.Fits || quint.WorstMinutes <= 100 || goTests.WorstMinutes >= 100 {
		t.Fatalf("legs: quint %+v, go %+v; want both to fit, with TLC checks in the Quint leg alone", quint, goTests)
	}
	timeouts["hold"] = "400m"
	f.refused("depths.deep.legs[0]", "at --jobs 4, the time term")
}

func TestDeepLegsPartitionPropertiesOfSharedSearchStages(t *testing.T) {
	f := newFixture(t)
	legs := []fields{
		{"name": "safety", "stages": []string{"typecheck", "simulate", "exhaustive"}, "properties": []string{"mutex"}},
		{"name": "witness", "stages": []string{"simulate", "exhaustive"}, "properties": []string{"bothEntered"}},
	}
	f.depth("deep")["legs"] = legs
	f.valid(1)
	legs[1]["properties"] = []string{"mutex"}
	f.refused("depths.deep.legs[1].properties", "already assigned")
	legs[1]["properties"] = []string{"bothEntered"}
	legs[1]["stages"] = []string{"exhaustive"}
	f.refused("depths.deep.legs[1].stages", "simulate decides bothEntered")
	legs[1]["stages"] = []string{"simulate", "exhaustive"}
	legs[1]["properties"] = []string{"absent"}
	f.refused("depths.deep.legs[1].properties", "not checked at deep")
}

// A Lean model fuzzes only the targets of the Go tests whose properties deep checks.
func TestFitCountsFuzzOnlyForTargetsDeepChecks(t *testing.T) {
	f := newFixture(t)
	m := f.addLean()
	a := f.addGo(m, "fuzzed")
	a["fuzz"] = "FuzzReplay"
	f.addGo(m, "plain")
	addComparison(m, "hidden", "fuzzed")
	m["properties"].([]fields)[1]["depths"] = []string{"ci"}
	addComparison(m, "visible", "plain")
	depth(m, "ci")["fuzz"] = "1s"
	depth(m, "deep")["fuzz"] = "351m"
	f.valid(2)
	delete(m["properties"].([]fields)[1], "depths")
	f.refused("depths.deep", "at --jobs 4, the time term", "models[1] (lean)")
}

// A check's own timeout replaces its kind's bound in the schedule.
func TestFitTakesAPerRunTimeoutInPlaceOfItsKindBound(t *testing.T) {
	f := newFixture(t)
	deep := f.depth("deep")
	delete(deep, "simulate")
	deep["exhaustive"].(fields)["timeouts"] = fields{"hold": "100m", "witness": "300m", "fault": "100m", "transpile": "1s"}
	f.refused("depths.deep", "at --jobs 4, the time term")
	f.prop(1)["timeout"] = "10m"
	f.valid(1)
	f.fault()["timeout"] = "300m"
	f.refused("depths.deep", "at --jobs 4, the time term")
}

func TestWorstCaseCountsOnlyDeclaringScriptedFaultFiles(t *testing.T) {
	for _, tc := range []struct {
		name, second, missing string
		tests                 []any
		withoutRoot           bool
		want                  time.Duration
	}{
		{name: "one declaring file", second: "otherTest", tests: []any{"refusedTest"}, want: 50*time.Minute + 5*time.Second},
		{name: "two runs in one file", second: "otherTest", tests: []any{"refusedTest", "sameFileTest"}, want: 50*time.Minute + 5*time.Second},
		{name: "runs span two files", second: "otherTest", tests: []any{"refusedTest", "otherTest"}, want: 60*time.Minute + 5*time.Second},
		{name: "one run declared in two files", second: "refusedTest", tests: []any{"refusedTest"}, want: 60*time.Minute + 5*time.Second},
		{name: "source root unavailable", second: "otherTest", tests: []any{"refusedTest"}, withoutRoot: true, want: 70*time.Minute + 5*time.Second},
		{name: "second source unavailable", second: "otherTest", tests: []any{"refusedTest"}, missing: "another.qnt", want: 60*time.Minute + 5*time.Second},
		{name: "unrelated source unavailable", second: "otherTest", tests: []any{"refusedTest"}, missing: "unrelated.qnt", want: 60*time.Minute + 5*time.Second},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			testFault(f, tc.tests...)
			f.model["quint"].(fields)["tests"] = []any{"fixture.qnt", "another.qnt", "unrelated.qnt"}
			f.write(fixtureMain, "module fixture {\n  invariant mutex = true\n  val bothEntered = false\n  run refusedTest = true\n  run sameFileTest = true\n}\n")
			f.write(fixtureDir+"/another.qnt", "module another {\n  run "+tc.second+" = true\n}\n")
			f.write(fixtureDir+"/unrelated.qnt", "module unrelated {\n  run unrelatedTest = true\n}\n")
			f.write(fixtureDir+"/input.qnt", "module input {\n  run refusedTest = true\n  run otherTest = true\n}\n")
			f.model["inputs"] = []fields{{"path": fixtureDir + "/input.qnt", "depth": "ci", "use": "quint-test"}}
			m := f.load().Models()[0]
			if tc.withoutRoot {
				m.root = ""
			}
			if tc.missing != "" {
				if err := os.Remove(filepath.Join(f.root, fixtureDir, tc.missing)); err != nil {
					t.Fatal(err)
				}
			}
			if got := WorstCase(m, "deep", []string{"test"}, 1); got != tc.want {
				t.Fatalf("scripted tests and fault reruns = %s, want %s", got, tc.want)
			}
		})
	}
}

func TestFitPublishOrder(t *testing.T) {
	want := FitResult{Jobs: 4, WorstMinutes: (217*time.Minute + 5*time.Second).Minutes(), HeapGiB: 6.25, Fits: true}
	if got := Fit(fitCatalogModel(t, "publish-order"), "deep", "", HostedRunner); got != want {
		t.Fatalf("publish-order Fit = %+v, want %+v", got, want)
	}
}

// A fault gets its own transpile and runs a bounded git apply before searching that copy.
func TestWorstCaseCountsEachTranspileAndThePatch(t *testing.T) {
	f := newFixture(t)
	f.declareTemporal()
	f.write(fixtureDir+"/bounds.qnt", "module safety { invariant mutex = true val bothEntered = false }\nmodule live { temporal live = always(true) }\n")
	ex := f.depth("deep")["exhaustive"].(fields)
	ex["main"], ex["module"], ex["temporal_module"] = "bounds.qnt", "safety", "live"
	f.fault()["violates"] = "live"
	deep := f.depth("deep")
	delete(deep, "simulate")
	deep["exhaustive"].(fields)["timeouts"] = fields{"hold": "1m", "witness": "1m", "temporal": "1m", "fault": "1m", "transpile": "10s"}
	if got := WorstCase(f.load().Models()[0], "deep", []string{"exhaustive"}, 1); got != 4*time.Minute+35*time.Second {
		t.Fatalf("worst case = %s, want 4m35s", got)
	}
}

// A Job's deadline reads WorstCase of the stage it runs, with each run at its own bound.
func TestWorstCaseTakesPerRunTimeouts(t *testing.T) {
	f := newFixture(t)
	f.declareTemporal()
	f.depth("deep")["exhaustive"].(fields)["timeouts"] = fields{"hold": "1m", "witness": "2m", "temporal": "4m", "fault": "3m", "transpile": "1s"}
	f.prop(1)["timeout"], f.prop(2)["timeout"], f.fault()["timeout"] = "10s", "30s", "20s"
	if got := WorstCase(f.load().Models()[0], "deep", []string{"exhaustive"}, 1); got != 127*time.Second {
		t.Fatalf("worst case = %s, want 127s: hold 60s, witness 10s, temporal 30s, fault 20s, two 1s transpiles and one 5s patch", got)
	}
}

func TestRebuildsLeanReadsTheModelDirectoryTheDepthsLeanSourcesAndTheirLinkTargets(t *testing.T) {
	root := t.TempDir()
	for _, p := range []string{"models/m/Spec.lean", "shared/Real.lean", "lean/Deep.lean", "go/x.go"} {
		if err := os.MkdirAll(filepath.Join(root, filepath.Dir(p)), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(root, p), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(filepath.Join("..", "shared", "Real.lean"), filepath.Join(root, "lean", "Input.lean")); err != nil {
		t.Fatal(err)
	}
	m := Model{Dir: "models/m", root: root, Inputs: []Input{
		{Path: "lean/Input.lean", Depth: "ci", Use: "lean-source"},
		{Path: "lean/Deep.lean", Depth: "deep", Use: "lean-source"},
		{Path: "go/x.go", Depth: "ci", Use: "go-source"},
	}}
	for _, c := range []struct {
		depth string
		paths []string
		want  bool
	}{
		{"ci", []string{"models/m/Spec.lean"}, true},
		{"ci", []string{"lean/Input.lean"}, true},
		{"ci", []string{"shared/Real.lean"}, true},
		{"ci", []string{"lean/Deep.lean"}, false},
		{"deep", []string{"lean/Deep.lean"}, true},
		{"ci", []string{"go/x.go"}, false},
		{"ci", []string{"models/mother/Spec.lean"}, false},
		{"ci", nil, false},
	} {
		paths := map[string]bool{}
		for _, p := range c.paths {
			paths[p] = true
		}
		if got := m.RebuildsLean(c.depth, paths); got != c.want {
			t.Errorf("RebuildsLean(%q, %v) = %v, want %v", c.depth, c.paths, got, c.want)
		}
	}
}
