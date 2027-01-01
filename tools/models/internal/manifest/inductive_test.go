package manifest

import (
	"bytes"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

const inductiveSource = "module fixture {\n  invariant mutex = true\n  val bothEntered = false\n  val proved = true\n  val strong = true\n  run refusedTest = true\n}\n"

func inductiveFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	f.write(fixtureMain, inductiveSource)
	addProperty(f.model, fields{"name": "proved", "kind": "hold", "stage": "inductive"})
	f.model["faults"] = append(f.model["faults"].([]fields), fields{"name": "proved-fault", "patch": fixturePatch, "violates": "proved"})
	f.depth("ci")["inductive"] = fields{"invariant": "strong"}
	f.depth("deep")["inductive"] = fields{"invariant": "strong"}
	return f
}

func TestInductiveFieldsValidate(t *testing.T) {
	f := inductiveFixture(t)
	m := f.load()
	depths := m.Models()[0].Depths
	if want := (&Inductive{Invariant: "strong", Timeout: DefaultInductiveTimeout, Heap: DefaultInductiveHeap, Faults: true}); !reflect.DeepEqual(depths["ci"].Inductive, want) {
		t.Fatalf("ci inductive = %+v, want the defaults %+v", depths["ci"].Inductive, want)
	}
	var listed bytes.Buffer
	if err := m.List(&listed, false); err != nil {
		t.Fatal(err)
	}
	if want := `"inductive": {"invariant": "strong", "timeout": "1800s", "heap": "3G", "faults": true}`; !strings.Contains(listed.String(), want) {
		t.Fatalf("list lacks %s:\n%s", want, &listed)
	}
	f.depth("ci")["inductive"] = fields{"invariant": "strong", "main": "fixture.qnt", "module": "fixture", "timeout": "1m", "heap": "512M", "faults": false}
	if got, want := f.load().Models()[0].Depths["ci"].Inductive, (&Inductive{Main: "fixture.qnt", Module: "fixture", Invariant: "strong", Timeout: "1m", Heap: "512M"}); !reflect.DeepEqual(got, want) {
		t.Fatalf("ci inductive = %+v, want %+v", got, want)
	}
	for _, tc := range []struct {
		name, field, reason string
		bounds              fields
	}{
		{"missing invariant", "depths.ci.inductive.invariant", "required", fields{}},
		{"unknown field", "depths.ci.inductive.workers", "unknown field", fields{"invariant": "strong", "workers": 1}},
		{"zero timeout", "depths.ci.inductive.timeout", "expected a positive Go duration", fields{"invariant": "strong", "timeout": "0s"}},
		{"heap without a unit", "depths.ci.inductive.heap", "expected a JVM heap size such as 3G", fields{"invariant": "strong", "heap": "4"}},
		{"faults not a boolean", "depths.ci.inductive.faults", "expected a boolean", fields{"invariant": "strong", "faults": "false"}},
		{"invariant not a name", "depths.ci.inductive.invariant", "expected a Quint definition name", fields{"invariant": "strong and mutex"}},
		{"missing main", "depths.ci.inductive.main", "file does not exist: other.qnt", fields{"invariant": "strong", "main": "other.qnt"}},
		{"module not a name", "depths.ci.inductive.module", "expected a Quint module name", fields{"invariant": "strong", "module": "bad-module"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := inductiveFixture(t)
			f.depth("ci")["inductive"] = tc.bounds
			f.refused(tc.field, tc.reason)
		})
	}
	t.Run("lean", func(t *testing.T) {
		f := newFixture(t)
		depth(f.addLean(), "ci")["inductive"] = fields{"invariant": "strong"}
		f.refused("depths.ci.inductive", "unknown field", "models[1] (lean)")
	})
}

func TestInductiveModuleDeclares(t *testing.T) {
	t.Run("a hold", func(t *testing.T) {
		f := inductiveFixture(t)
		f.write(fixtureMain, inductiveSource+"module ind {\n  val strong = true\n}\n")
		f.depth("ci")["inductive"].(fields)["module"] = "ind"
		f.refused("depths.ci.inductive.module", "missing definitions: proved")
	})
	t.Run("the invariant", func(t *testing.T) {
		f := inductiveFixture(t)
		f.depth("ci")["inductive"].(fields)["invariant"] = "absent"
		f.refused("depths.ci.inductive.module", "missing definitions: absent")
	})
	t.Run("a temporal invariant", func(t *testing.T) {
		f := inductiveFixture(t)
		f.write(fixtureMain, inductiveSource+"module ind {\n  val proved = true\n  temporal strong = always(true)\n}\n")
		f.depth("ci")["inductive"].(fields)["module"] = "ind"
		f.refused("depths.ci.inductive.invariant", "strong is temporal, but an inductive invariant is a state predicate")
	})
	t.Run("the trace module", func(t *testing.T) {
		f := inductiveFixture(t)
		f.write(fixtureMain, inductiveSource+"module traces {\n  val bothEntered = false\n}\n")
		f.depth("ci")["simulate"].(fields)["trace_module"] = "traces"
		f.refused("depths.ci.simulate.trace_module", "missing definitions: proved")
	})
	t.Run("the exhaustive module", func(t *testing.T) {
		f := inductiveFixture(t)
		f.write(fixtureMain, inductiveSource+"module tlc {\n  invariant mutex = true\n  val bothEntered = false\n}\n")
		f.depth("ci")["exhaustive"].(fields)["module"] = "tlc"
		f.refused("depths.ci.exhaustive.module", "missing definitions: proved")
		f.model["faults"].([]fields)[1]["stage"] = "simulate"
		f.valid(1)
	})
}

func TestSimulateTraceMainRoutesOnlyTraceChecks(t *testing.T) {
	f := inductiveFixture(t)
	f.write(fixtureDir+"/traces.qnt", "module traces {\n  val bothEntered = false\n  val proved = true\n}\n")
	sim := f.depth("ci")["simulate"].(fields)
	sim["trace_main"] = "traces.qnt"
	f.refused("depths.ci.simulate.trace_main", "requires trace_module")
	sim["trace_module"] = "traces"
	sim["trace_main"] = "absent.qnt"
	f.refused("depths.ci.simulate.trace_main", "file does not exist: absent.qnt")
	sim["trace_main"] = "traces.qnt"
	m := f.load().Models()[0]
	for _, tc := range []struct {
		property Property
		entry    QuintEntry
	}{
		{Property{Kind: "hold"}, QuintEntry{Main: "fixture.qnt", Module: "fixture", ModuleField: "module"}},
		{Property{Kind: "hold", Stage: "inductive"}, QuintEntry{Main: "traces.qnt", Module: "traces", ModuleField: "trace_module"}},
		{Property{Kind: "witness"}, QuintEntry{Main: "traces.qnt", Module: "traces", ModuleField: "trace_module"}},
	} {
		if got := m.Depths["ci"].Simulate.Entry(m.Quint, "simulate", tc.property); got != tc.entry {
			t.Errorf("simulation entry for %+v = %+v, want %+v", tc.property, got, tc.entry)
		}
	}
}

func TestWitnessPartsRequireHoldsInTheTraceModule(t *testing.T) {
	f, _ := ciPartFixture(t)
	traceMain := fixtureDir + "/traces.qnt"
	f.write(traceMain, "module traces {\n  val bothEntered = false\n  val proved = true\n}\n")
	sim := f.depth("ci")["simulate"].(fields)
	sim["trace_main"] = "traces.qnt"
	sim["trace_module"] = "traces"
	f.refused("depths.ci.simulate.trace_module", "missing definitions: mutex")
	f.write(traceMain, "module traces {\n  val bothEntered = false\n  val proved = true\n  val mutex = true\n}\n")
	f.valid(1)
}

func TestInductiveStage(t *testing.T) {
	for _, tc := range []struct {
		name, field, reason string
		edit                func(*fixture)
	}{
		{"a witness", "properties[1].stage", "inductive decides only a non-temporal hold of a Quint definition", func(f *fixture) { f.prop(1)["stage"] = "inductive" }},
		{"a temporal hold", "properties[3].stage", "inductive decides only a non-temporal hold of a Quint definition", func(f *fixture) {
			f.write(fixtureMain, inductiveSource[:len(inductiveSource)-2]+"\n  temporal live = always(mutex)\n}\n")
			addProperty(f.model, fields{"name": "live", "kind": "hold", "temporal": true, "stage": "inductive"})
		}},
		{"a Go property", "properties[3].stage", "inductive decides only a non-temporal hold of a Quint definition", func(f *fixture) {
			f.addGo(f.model, "replay")
			addProperty(f.model, fields{"name": "agrees", "kind": "hold", "go_test": "replay", "stage": "inductive"})
		}},
		{"no inductive bounds at a checked depth", "properties[2].stage", "depths.deep has no inductive bounds, so this check would not run at that depth", func(f *fixture) {
			delete(f.depth("deep"), "inductive")
		}},
		{"a timeout", "properties[2].timeout", "an inductive hold has no TLC run; depths.<depth>.inductive.timeout bounds its check", func(f *fixture) {
			f.prop(2)["timeout"] = "1m"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := inductiveFixture(t)
			tc.edit(f)
			f.refused(tc.field, tc.reason)
		})
	}
	t.Run("a depth that does not check it needs no bounds", func(t *testing.T) {
		f := inductiveFixture(t)
		f.prop(2)["depths"] = []string{"ci"}
		delete(f.depth("deep"), "inductive")
		f.valid(1)
	})
	t.Run("its fault can name a search stage and a timeout", func(t *testing.T) {
		f := inductiveFixture(t)
		proved := f.model["faults"].([]fields)[1]
		proved["stage"], proved["timeout"] = "exhaustive", "2m"
		if got := f.load().Models()[0].Faults[1]; got.Stage != "exhaustive" || got.Timeout != "2m" {
			t.Fatalf("fault = %+v", got)
		}
	})

	p := Property{Name: "proved", Kind: "hold", Stage: "inductive"}
	if !slices.Equal(p.DecidingStages(), []string{"inductive"}) {
		t.Errorf("DecidingStages() = %v, want [inductive]", p.DecidingStages())
	}
	for _, stage := range []string{"inductive", "simulate", "exhaustive", "test"} {
		if got := p.ChecksStage(stage); got != (stage == "inductive") {
			t.Errorf("ChecksStage(%s) = %t on an inductive hold", stage, got)
		}
		if (Property{Name: "mutex", Kind: "hold"}).ChecksStage("inductive") {
			t.Errorf("an unstaged hold checks inductive")
		}
	}
	searched, scripted := Fault{Name: "f", Violates: "proved"}, Fault{Name: "g", Violates: "proved", Tests: []string{"refusedTest"}}
	for _, stage := range []string{"simulate", "exhaustive"} {
		if !SearchesFault(p, searched, stage) {
			t.Errorf("SearchesFault(%s) = false for a searched fault of an inductive hold", stage)
		}
		if SearchesFault(p, scripted, stage) {
			t.Errorf("SearchesFault(%s) = true for a fault with tests", stage)
		}
	}
	if SearchesFault(p, searched, "inductive") || !SimulatesFault(p, searched) {
		t.Errorf("SearchesFault(inductive) = %t, SimulatesFault = %t", SearchesFault(p, searched, "inductive"), SimulatesFault(p, searched))
	}
}

// A run of --stage exhaustive, a Job's, runs the inductive baseline that the TLC searches of an
// inductive hold's faults read, and each searched fault's TLC run on a tree of its own; a fault
// with tests runs in the test stage, which the run leaves out.
func TestWorstCaseCountsInductiveFaults(t *testing.T) {
	f := inductiveFixture(t)
	f.model["quint"].(fields)["tests"] = []any{"fixture.qnt"}
	f.prop(1)["depths"] = []string{"ci"}
	scripted := fields{"name": "proved-scripted", "patch": fixturePatch, "violates": "proved", "tests": []any{"refusedTest"}}
	f.model["faults"] = []fields{
		{"name": "proved-first", "patch": fixturePatch, "violates": "proved"},
		{"name": "proved-second", "patch": fixturePatch, "violates": "proved"},
		{"name": "proved-third", "patch": fixturePatch, "violates": "proved"},
		scripted,
	}
	f.depth("deep")["exhaustive"].(fields)["timeouts"] = fields{"hold": "1m", "fault": "10m", "transpile": "100s"}
	f.depth("deep")["inductive"] = fields{"invariant": "strong", "timeout": "1000s"}
	worst := func() time.Duration {
		t.Helper()
		return WorstCase(f.load().Models()[0], "deep", []string{"exhaustive"}, 1)
	}
	if got, want := worst(), time.Minute+3*(10*time.Minute+5*time.Second)+4*100*time.Second+1000*time.Second; got != want {
		t.Fatalf("WorstCase = %v, want %v", got, want)
	}
	delete(scripted, "tests")
	if got, want := worst(), time.Minute+4*(10*time.Minute+5*time.Second)+5*100*time.Second+1000*time.Second; got != want {
		t.Fatalf("WorstCase with the scripted fault searched = %v, want %v, one more patch, fault run and transpile", got, want)
	}
}

// The searches of an inductive hold's fault read the inductive row, so they run in its leg.
func TestInductiveFaultSearchesGoInTheInductiveLeg(t *testing.T) {
	f := inductiveFixture(t)
	f.addGo(f.model, "replay")
	addComparison(f.model, "agrees", "replay")
	split := func(first, second []string) {
		f.depth("ci")["legs"] = []fields{{"name": "first", "stages": first}, {"name": "second", "stages": second}}
	}
	split([]string{"typecheck", "inductive", "simulate", "exhaustive"}, []string{"go-tests"})
	f.valid(1)
	split([]string{"typecheck", "simulate", "exhaustive"}, []string{"typecheck", "inductive", "go-tests"})
	f.refused("depths.ci.legs", "faults[1] (proved-fault) is searched in simulate, which depths.ci.legs[0] runs, but depths.ci.legs[1] runs inductive, which decides its property proved")
}

// A fault module decides a fault by a witness in one call that does not wait for the inductive
// row, so an inductive hold's fault keeps its patch at a depth with one.
func TestFaultModuleLeavesAnInductiveHoldsFaultItsPatch(t *testing.T) {
	f := inductiveFixture(t)
	f.addFaultModule(faultModuleSource)
	f.valid(1)
	if p, flt := (Property{Name: "proved", Kind: "hold", Stage: "inductive"}), (Fault{Name: "f", Violates: "proved"}); FaultModuleDecides(p, flt) {
		t.Fatal("a fault module decides an inductive hold's fault")
	}
}
