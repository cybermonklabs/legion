package manifest

import (
	"encoding/json"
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

// Keep the exact scheduling regressions on the pre-extension fixture. The live catalog
// below checks the separate deep legs without tying those regressions to new properties.
func fitAgentSessionBaseline(t *testing.T) Model {
	t.Helper()
	m := fitCatalogModel(t, "agentsession")
	m.Properties = slices.DeleteFunc(m.Properties, func(p Property) bool {
		switch p.Name {
		case "NoStartWithoutAllow", "DeniedNeverStarts", "OneHookFact", "NoMCPResend",
			"NoSendWithoutStarted", "ExecutorMayHaveRunOnlyAfterStart", "executorMayHaveRunWithRecord",
			"executorMCPCancelInDoubt", "executorMCPRestartInDoubt":
			return true
		}
		return false
	})
	m.Faults = slices.DeleteFunc(m.Faults, func(f Fault) bool {
		return !slices.ContainsFunc(m.Properties, func(p Property) bool { return p.Name == f.Violates })
	})
	// Slice F checks this fault in the test stage; before it, the fault was a search.
	for i := range m.Faults {
		if m.Faults[i].Name == "reconcile-starting-as-missing" {
			m.Faults[i].Tests = nil
		}
	}
	m.Depths["deep"].Simulate.SimulateTimeout = 20 * time.Minute
	return m
}

func TestFitAgentSessionDeepLegs(t *testing.T) {
	m := fitCatalogModel(t, "agentsession")
	legs := m.Depths["deep"].Legs
	if len(legs) != 2 {
		t.Fatalf("agentsession deep legs = %v, want safety-and-controls and witnesses", legs)
	}
	for _, leg := range legs {
		if got := Fit(m, "deep", leg.Name, HostedRunner); !got.Fits {
			t.Errorf("%s: Fit = %+v, want a fit", leg.Name, got)
		}
	}
}

// The serial cap includes 27 patch applications. Four slots keep the leg well within the hosted
// time limit, even when the commands take their full caps.
func TestFitReplacesSerialCap(t *testing.T) {
	m := fitAgentSessionBaseline(t)
	if serial := FitAt(m, "deep", "", HostedRunner, 1); serial.WorstMinutes != 536.25 {
		t.Fatalf("W(1), the serial sum = %v minutes, want 536.25", serial.WorstMinutes)
	}
	if got, want := Fit(m, "deep", "", HostedRunner), (FitResult{Jobs: 4, WorstMinutes: (234*time.Minute + 10*time.Second).Minutes(), HeapGiB: 10.5, Fits: true}); got != want {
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

// Increasing just the simulate cap to 30m makes the leg exceed the hosted time limit.
func TestFitRefusesOversizedLeg(t *testing.T) {
	m := fitAgentSessionBaseline(t)
	m.Depths["deep"].Simulate.SimulateTimeout = 30 * time.Minute
	if at := FitAt(m, "deep", "", HostedRunner, 4); at.WorstMinutes != 292.5 || at.Fits {
		t.Fatalf("FitAt(4) = %+v, want W 292.5 and no fit", at)
	}
	got := Fit(m, "deep", "", HostedRunner)
	if got.Fits || got.Jobs != 0 || !strings.Contains(got.Reason, "at --jobs 4, the time term: 307.5 of 288 minutes") {
		t.Fatalf("Fit = %+v, want no fit, naming the time term and 307.5 of 288 minutes", got)
	}
	for _, jobs := range []int{3, 2, 1} {
		if at := FitAt(m, "deep", "", HostedRunner, jobs); at.Fits || !strings.Contains(at.Reason, "the time term") {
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
	m := fitAgentSessionBaseline(t)
	for jobs, want := range map[int]float64{4: 10.5, 3: 9.25, 2: 6.25, 1: 6.25} {
		if got := FitAt(m, "deep", "", HostedRunner, jobs).HeapGiB; got != want {
			t.Errorf("H(%d) = %v GiB, want %v", jobs, got, want)
		}
		if got := legSpan(m, "deep", "", jobs, 4).peakHeap; got != want+2 {
			t.Errorf("H(%d) with the transpile server at 4G = %v GiB, want %v", jobs, got, want+2)
		}
	}
	m.Depths["deep"].Exhaustive.Heap = "6G"
	if at := FitAt(m, "deep", "", HostedRunner, 4); at.HeapGiB != 14.5 || at.Fits {
		t.Fatalf("FitAt(4) with a 6G TLC heap = %+v, want 14.5 GiB and no fit", at)
	}
	got := Fit(m, "deep", "", HostedRunner)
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
