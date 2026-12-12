package manifest

import (
	"fmt"
	"reflect"
	"testing"
)

// legsFixture is the fixture with a Go test, whose ci depth runs in two legs: the Quint stages,
// and the Go tests.
func legsFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	f.addGo(f.model, "replay")
	addComparison(f.model, "agrees", "replay")
	f.depth("ci")["legs"] = []fields{
		{"name": "quint", "stages": []string{"typecheck", "simulate", "exhaustive"}},
		{"name": "go", "stages": []string{"go-tests"}},
	}
	return f
}

func TestDepthLegsSplitTheDepthsStages(t *testing.T) {
	f := legsFixture(t)
	got := f.load().Models()[0].Depths
	want := []Leg{{Name: "quint", Stages: []string{"typecheck", "simulate", "exhaustive"}}, {Name: "go", Stages: []string{"go-tests"}}}
	if !reflect.DeepEqual(got["ci"].Legs, want) || got["deep"].Legs != nil {
		t.Fatalf("legs ci %v deep %v, want ci %v and deep none", got["ci"].Legs, got["deep"].Legs, want)
	}
	if leg, ok := got["ci"].Leg("go"); !ok || !reflect.DeepEqual(leg, want[1]) {
		t.Fatalf("Leg(go) = %v, %t", leg, ok)
	}
	// typecheck may run in more than one leg.
	f.depth("ci")["legs"].([]fields)[1]["stages"] = []string{"typecheck", "go-tests"}
	f.valid(1)
}

func TestDepthLegsRefusals(t *testing.T) {
	legs := func(stages ...[]string) []fields {
		var out []fields
		for i, s := range stages {
			out = append(out, fields{"name": []string{"first", "second", "third"}[i], "stages": s})
		}
		return out
	}
	quint := []string{"typecheck", "simulate", "exhaustive"}
	for _, tc := range []struct {
		name, field, reason string
		legs                any
	}{
		{"not an array", "depths.ci.legs", "expected an array", fields{}},
		{"one leg", "depths.ci.legs", "expected two or more legs; a depth without legs runs in one",
			legs([]string{"typecheck", "simulate", "exhaustive", "go-tests"})},
		{"unnamed", "depths.ci.legs[0].name", "required", []fields{{"stages": quint}, {"name": "go", "stages": []string{"go-tests"}}}},
		{"name", "depths.ci.legs[1].name", "expected [a-z]", []fields{{"name": "quint", "stages": quint}, {"name": "Go", "stages": []string{"go-tests"}}}},
		{"same name", "depths.ci.legs[1].name", "duplicate name", []fields{{"name": "a", "stages": quint}, {"name": "a", "stages": []string{"go-tests"}}}},
		{"other field", "depths.ci.legs[1].limit", "unknown field", []fields{{"name": "a", "stages": quint}, {"name": "b", "stages": []string{"go-tests"}, "limit": "1m"}}},
		{"no stages", "depths.ci.legs[1].stages", "expected a non-empty array", legs(quint, []string{})},
		{"not a stage", "depths.ci.legs[1].stages[0]", "expected a Quint stage: typecheck, test, simulate, exhaustive, go-tests", legs(quint, []string{"faults"})},
		{"twice in a leg", "depths.ci.legs[0].stages[3]", "the leg names simulate twice", legs([]string{"typecheck", "simulate", "exhaustive", "simulate"}, []string{"go-tests"})},
		{"a stage the depth does not run", "depths.ci.legs[1].stages[1]", "depths.ci runs no test for this model", legs(quint, []string{"go-tests", "test"})},
		{"a stage in two legs", "depths.ci.legs[1].stages[0]", "exhaustive also runs in depths.ci.legs[0]; each stage but typecheck runs in one leg",
			legs(quint, []string{"exhaustive", "go-tests"})},
		{"no typecheck", "depths.ci.legs", "no leg runs typecheck, which checks the model", legs([]string{"simulate", "exhaustive"}, []string{"go-tests"})},
		// A check no leg decides would drop out of the fast check between the legs.
		{"a check no leg decides", "depths.ci.legs", "no leg runs go-tests, which depths.ci runs, so no leg decides properties[2] (agrees)",
			legs([]string{"typecheck", "simulate"}, []string{"exhaustive"})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := legsFixture(t)
			f.depth("ci")["legs"] = tc.legs
			f.refused(tc.field, tc.reason)
		})
	}
	t.Run("a Lean model", func(t *testing.T) {
		f := newFixture(t)
		lean := f.addLean()
		depth(lean, "ci")["legs"] = legs([]string{"build"}, []string{"axioms"})
		f.refused("depths.ci.legs", "only a Quint model's depth runs in legs; every Lean stage needs the model's one build", "models[1] (lean)")
	})
	t.Run("sim", func(t *testing.T) {
		f := legsFixture(t)
		f.model["depths"].(fields)["sim"] = fields{"limit": "1m", "legs": legs(quint, []string{"go-tests"})}
		f.refused("depths.sim.legs", "unknown field")
	})
}

// A run at deep reads a ci input too (InputAt), so a model whose Quint tests are ci inputs alone
// runs test at deep, and a leg of its deep depth runs it.
func TestDeepLegsRunTheQuintTestsOfCIInputs(t *testing.T) {
	f := legsFixture(t)
	delete(f.depth("ci"), "legs")
	f.write(fixtureDir+"/extra_test.qnt", "module extra_test {}\n")
	f.model["inputs"] = []any{fields{"path": fixtureDir + "/extra_test.qnt", "depth": "ci", "use": "quint-test"}}
	f.depth("deep")["legs"] = []fields{
		{"name": "quint", "stages": []string{"typecheck", "test", "simulate", "exhaustive"}},
		{"name": "go", "stages": []string{"go-tests"}},
	}
	f.valid(1)
	f.depth("deep")["legs"] = []fields{
		{"name": "quint", "stages": []string{"typecheck", "simulate", "exhaustive"}},
		{"name": "go", "stages": []string{"go-tests"}},
	}
	f.refused("depths.deep.legs", "no leg runs test, which depths.deep runs, so no leg decides the model's Quint tests")
}

// The stages that decide a property run in one leg, whether or not a fault plants a violation of
// it: an unstaged property is decided by simulate and exhaustive together. A property staged to one
// of them is decided there alone, so the same split keeps every check.
func TestDepthLegsKeepTheStagesThatDecideAPropertyInOneLeg(t *testing.T) {
	split := []fields{
		{"name": "sim", "stages": []string{"typecheck", "simulate", "go-tests"}},
		{"name": "tlc", "stages": []string{"exhaustive"}},
	}
	for _, faults := range []bool{true, false} {
		t.Run(fmt.Sprintf("faults=%t", faults), func(t *testing.T) {
			f := legsFixture(t)
			if !faults {
				f.model["faults"] = []fields{}
			}
			f.depth("ci")["legs"] = split
			f.refused("depths.ci.legs", "depths.ci.legs[0] runs simulate and depths.ci.legs[1] runs exhaustive, which together decide properties[0] (mutex); put the stages that decide a property in one leg")
		})
	}
	t.Run("staged", func(t *testing.T) {
		f := legsFixture(t)
		f.prop(0)["stage"], f.prop(1)["stage"] = "exhaustive", "simulate"
		f.depth("ci")["legs"] = split
		f.valid(1)
	})
}

// A deep depth in legs counts its bounds as it does without them: the leg that runs exhaustive runs
// every TLC check of the depth.
func TestDeepBudgetCountsALeggedDepthAsOne(t *testing.T) {
	f := legsFixture(t)
	f.model["faults"] = []fields{}
	delete(f.depth("ci"), "legs")
	f.depth("deep")["legs"] = []fields{
		{"name": "quint", "stages": []string{"typecheck", "simulate", "exhaustive"}},
		{"name": "go", "stages": []string{"go-tests"}},
	}
	f.depth("deep")["exhaustive"].(fields)["timeouts"] = fields{"hold": "100m", "witness": "300m", "transpile": "1m"}
	f.valid(1) // The hold run and one transpile, 101 minutes: simulation decides the witness.
	f.depth("deep")["exhaustive"].(fields)["timeouts"].(fields)["hold"] = "400m"
	f.refused("depths.deep", "check bounds total 24060s, exceeding the 350-minute job limit (21000s)")
}

// twoJobFixture is legsFixture with its ci depth in the shape ci-fold's runs as two jobs: holds
// routes the unstaged hold mutex to simulate there, the model leg runs every check of the depth,
// and the faults leg runs every planted fault: no-guard of mutex, which names exhaustive, and drift
// of the Go property agrees.
func twoJobFixture(t *testing.T) *fixture {
	t.Helper()
	f := legsFixture(t)
	f.fault()["stage"] = "exhaustive"
	f.model["faults"] = append(f.model["faults"].([]fields), fields{"name": "drift", "patch": fixturePatch, "violates": "agrees"})
	f.depth("ci")["holds"] = "simulate"
	f.depth("ci")["legs"] = []fields{
		{"name": "model", "stages": []string{"typecheck", "simulate", "exhaustive", "go-tests"}},
		{"name": "faults", "stages": []string{"go-tests"}, "faults": true},
	}
	return f
}

func TestAFaultsLegRunsTheDepthsPlantedFaults(t *testing.T) {
	f := twoJobFixture(t)
	got := f.load().Models()[0].Depths
	want := []Leg{{Name: "model", Stages: []string{"typecheck", "simulate", "exhaustive", "go-tests"}}, {Name: "faults", Stages: []string{"go-tests"}, Faults: true}}
	if ci := got["ci"]; ci.Holds != "simulate" || !reflect.DeepEqual(ci.Legs, want) || !ci.HasFaultsLeg() || got["deep"].Holds != "" || got["deep"].HasFaultsLeg() {
		t.Fatalf("ci holds %q legs %+v, deep holds %q legs %+v; want ci holds simulate and legs %+v, deep neither", got["ci"].Holds, got["ci"].Legs, got["deep"].Holds, got["deep"].Legs, want)
	}
	// The faults leg may typecheck the model too.
	f.depth("ci")["legs"].([]fields)[1]["stages"] = []string{"typecheck", "go-tests"}
	f.valid(1)
}

func TestFaultsLegRefusals(t *testing.T) {
	model := fields{"name": "model", "stages": []string{"typecheck", "simulate", "exhaustive", "go-tests"}}
	faults := fields{"name": "faults", "stages": []string{"go-tests"}, "faults": true}
	for _, tc := range []struct {
		name, field, reason string
		legs                []fields
	}{
		{"two faults legs", "depths.ci.legs[2].faults", "depths.ci.legs[1] is the faults leg already; one leg runs every planted fault of the depth",
			[]fields{model, faults, {"name": "more", "stages": []string{"typecheck"}, "faults": true}}},
		{"not true", "depths.ci.legs[1].faults", `expected true, "quint" or "go"`, []fields{model, {"name": "faults", "stages": []string{"go-tests"}, "faults": false}}},
		{"another kind", "depths.ci.legs[1].faults", `expected true, "quint" or "go"`, []fields{model, {"name": "faults", "stages": []string{"go-tests"}, "faults": "lean"}}},
		{"a search stage", "depths.ci.legs[1].stages[1]", "a faults leg names only typecheck and go-tests: it searches each Quint fault with TLC itself and runs only the Go tests its Go faults need",
			[]fields{model, {"name": "faults", "stages": []string{"go-tests", "exhaustive"}, "faults": true}}},
		{"alone", "depths.ci.legs", "expected two or more legs; a depth without legs runs in one", []fields{faults}},
		// Its go-tests runs only the Go tests its Go faults need, so another leg runs every Go test.
		{"go-tests in the faults leg alone", "depths.ci.legs", "no leg runs go-tests, which depths.ci runs, so no leg decides properties[2] (agrees)",
			[]fields{{"name": "model", "stages": []string{"typecheck", "simulate", "exhaustive"}}, faults}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := twoJobFixture(t)
			f.depth("ci")["legs"] = tc.legs
			f.refused(tc.field, tc.reason)
		})
	}
	withoutExhaustive := []fields{{"name": "model", "stages": []string{"typecheck", "simulate", "go-tests"}}, faults}
	t.Run("a fault module", func(t *testing.T) {
		f := twoJobFixture(t)
		delete(f.fault(), "stage")
		f.addFaultModule(faultModuleSource)
		f.depth("ci")["legs"] = withoutExhaustive
		f.refused("depths.ci.faults", "a depth with a faults leg (depths.ci.legs[1].faults) runs each fault as a patch, so it takes no fault module")
	})
	t.Run("no exhaustive bounds", func(t *testing.T) {
		f := twoJobFixture(t)
		delete(f.fault(), "stage")
		delete(f.depth("ci"), "exhaustive")
		f.depth("ci")["legs"] = withoutExhaustive
		f.refused("depths.ci.exhaustive", "required by: depths.ci.legs[1].faults, which searches each Quint fault with TLC")
	})
	for _, stage := range []any{nil, "simulate"} {
		t.Run(fmt.Sprintf("a Quint fault with stage %v", stage), func(t *testing.T) {
			f := twoJobFixture(t)
			f.fault()["stage"] = stage
			if stage == nil {
				delete(f.fault(), "stage")
			}
			f.refused("faults[0].stage", "depths.ci.legs[1].faults searches each Quint fault of depths.ci with TLC, so the fault must name exhaustive")
		})
	}
}

// threeJobFixture is twoJobFixture with its faults leg split by kind, in the shape ci-fold's ci
// depth runs as three jobs: the model leg, a leg of the Quint faults, which typechecks the model and
// searches no-guard with four TLC workers, and a leg of the Go faults, which runs drift after
// agrees' plain Go test.
func threeJobFixture(t *testing.T) *fixture {
	t.Helper()
	f := twoJobFixture(t)
	f.depth("ci")["legs"] = []fields{
		{"name": "model", "stages": []string{"typecheck", "simulate", "exhaustive", "go-tests"}},
		{"name": "quint-faults", "stages": []string{"typecheck"}, "faults": "quint", "workers": 4},
		{"name": "go-faults", "stages": []string{"go-tests"}, "faults": "go"},
	}
	return f
}

func TestFaultsLegsOfEachKindSplitTheDepthsPlantedFaults(t *testing.T) {
	f := threeJobFixture(t)
	ci := f.load().Models()[0].Depths["ci"]
	want := []Leg{
		{Name: "model", Stages: []string{"typecheck", "simulate", "exhaustive", "go-tests"}},
		{Name: "quint-faults", Stages: []string{"typecheck"}, Faults: true, FaultKind: "quint", Workers: "4"},
		{Name: "go-faults", Stages: []string{"go-tests"}, Faults: true, FaultKind: "go"},
	}
	if !reflect.DeepEqual(ci.Legs, want) || !ci.HasFaultsLeg() {
		t.Fatalf("ci legs %+v, want %+v", ci.Legs, want)
	}
	// The leg of Go faults may typecheck the model too.
	f.depth("ci")["legs"].([]fields)[2]["stages"] = []string{"typecheck", "go-tests"}
	f.valid(1)
	// A leg of every planted fault searches the Quint faults too, so it may set their workers.
	f = twoJobFixture(t)
	f.depth("ci")["legs"].([]fields)[1]["workers"] = 4
	if leg := f.load().Models()[0].Depths["ci"].Legs[1]; leg.Workers != "4" || leg.FaultKind != "" || !leg.Faults {
		t.Fatalf("faults leg %+v, want every planted fault with 4 workers", leg)
	}
}

func TestFaultsLegsOfEachKindRefusals(t *testing.T) {
	model := fields{"name": "model", "stages": []string{"typecheck", "simulate", "exhaustive", "go-tests"}}
	every := fields{"name": "faults", "stages": []string{"go-tests"}, "faults": true}
	quint := fields{"name": "quint-faults", "stages": []string{"typecheck"}, "faults": "quint"}
	goFaults := fields{"name": "go-faults", "stages": []string{"go-tests"}, "faults": "go"}
	const either = "a depth's faults legs are one leg of every planted fault, or one leg of each kind of fault"
	for _, tc := range []struct {
		name, field, reason string
		legs                []fields
	}{
		{"a second leg of one kind", "depths.ci.legs[3].faults", "depths.ci.legs[1] runs the depth's Quint faults already; one leg runs each kind of planted fault",
			[]fields{model, quint, goFaults, {"name": "more", "stages": []string{"typecheck"}, "faults": "quint"}}},
		{"a kind beside true", "depths.ci.legs[2].faults", "depths.ci.legs[1] runs every planted fault of the depth; " + either, []fields{model, every, quint}},
		{"true beside a kind", "depths.ci.legs[2].faults", "depths.ci.legs[1] runs the depth's Go faults; " + either,
			[]fields{model, goFaults, {"name": "faults", "stages": []string{"typecheck"}, "faults": true}}},
		// Each planted fault the depth checks runs in a leg, so none drops out of the depth.
		{"the Go faults unrun", "depths.ci.legs", "no leg runs the depth's Go faults, so no leg checks faults[1] (drift)", []fields{model, quint}},
		{"the Quint faults unrun", "depths.ci.legs", "no leg runs the depth's Quint faults, so no leg checks faults[0] (no-guard)", []fields{model, goFaults}},
		{"go-tests in the leg of Quint faults", "depths.ci.legs[1].stages[1]", "a faults leg of Quint faults names only typecheck: it searches each Quint fault with TLC itself and runs no Go test",
			[]fields{model, {"name": "quint-faults", "stages": []string{"typecheck", "go-tests"}, "faults": "quint"}, goFaults}},
		{"a search stage in the leg of Go faults", "depths.ci.legs[2].stages[1]", "a faults leg of Go faults names only typecheck and go-tests: it runs each Go fault after its plain Go test and searches no Quint fault",
			[]fields{model, quint, {"name": "go-faults", "stages": []string{"go-tests", "exhaustive"}, "faults": "go"}}},
		{"no go-tests in the leg of Go faults", "depths.ci.legs[2].stages", "a faults leg of Go faults names go-tests, where it runs each Go fault after its plain Go test",
			[]fields{model, quint, {"name": "go-faults", "stages": []string{"typecheck"}, "faults": "go"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := threeJobFixture(t)
			f.depth("ci")["legs"] = tc.legs
			f.refused(tc.field, tc.reason)
		})
	}
	t.Run("a stage-less Quint fault beside a leg of Go faults", func(t *testing.T) {
		f := threeJobFixture(t)
		delete(f.fault(), "stage")
		f.refused("faults[0].stage", "depths.ci.legs[1].faults searches each Quint fault of depths.ci with TLC, so the fault must name exhaustive")
	})
	const quintOnly = "only a faults leg that runs Quint faults takes workers, the TLC workers of its searches of them"
	for _, tc := range []struct {
		name, field, reason string
		leg                 int
		workers             any
	}{
		{"workers on a leg without faults", "depths.ci.legs[0].workers", quintOnly, 0, 4},
		{"workers on the leg of Go faults", "depths.ci.legs[2].workers", quintOnly, 2, 4},
		{"zero workers", "depths.ci.legs[1].workers", "expected a positive integer", 1, 0},
		{"negative workers", "depths.ci.legs[1].workers", "expected a positive integer", 1, -2},
		{"fractional workers", "depths.ci.legs[1].workers", "expected a positive integer", 1, 1.5},
		{"workers as text", "depths.ci.legs[1].workers", "expected a positive integer", 1, "4"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := threeJobFixture(t)
			f.depth("ci")["legs"].([]fields)[tc.leg]["workers"] = tc.workers
			f.refused(tc.field, tc.reason)
		})
	}
}

func TestHoldsRefusals(t *testing.T) {
	for _, value := range []any{"exhaustive", "", true} {
		t.Run(fmt.Sprintf("value %v", value), func(t *testing.T) {
			f := newFixture(t)
			f.depth("ci")["holds"] = value
			f.refused("depths.ci.holds", "expected simulate")
		})
	}
	t.Run("deep", func(t *testing.T) {
		f := newFixture(t)
		f.depth("deep")["holds"] = "simulate"
		f.refused("depths.deep.holds", "only ci routes holds to simulate; deep checks each hold in each stage that checks it")
	})
	t.Run("no simulate bounds", func(t *testing.T) {
		f := newFixture(t)
		delete(f.depth("ci"), "simulate")
		f.depth("ci")["holds"] = "simulate"
		f.refused("depths.ci.holds", "depths.ci has no simulate bounds, so the holds it routes to simulate would not run")
	})
	t.Run("a Lean model", func(t *testing.T) {
		f := newFixture(t)
		depth(f.addLean(), "ci")["holds"] = "simulate"
		f.refused("depths.ci.holds", "only a Quint model's holds run in simulate", "models[1] (lean)")
	})
	// The fault would be checked against an exhaustive result of mutex that ci no longer gives.
	const routed = `routes properties[0] (mutex) to simulate, so the depth gives no exhaustive result of it to check faults[0] (no-guard) against, which names exhaustive; only a leg with faults: true or "quint" searches a fault without its property's result`
	t.Run("an exhaustive fault of a routed hold", func(t *testing.T) {
		f := newFixture(t)
		f.fault()["stage"] = "exhaustive"
		f.depth("ci")["holds"] = "simulate"
		f.refused("depths.ci.holds", routed)
	})
	t.Run("an exhaustive fault of a routed hold, in legs without a faults leg", func(t *testing.T) {
		f := twoJobFixture(t)
		f.depth("ci")["legs"] = []fields{
			{"name": "model", "stages": []string{"typecheck", "simulate", "exhaustive"}},
			{"name": "go", "stages": []string{"go-tests"}},
		}
		f.refused("depths.ci.holds", routed)
	})
}

// holds: simulate decides an unstaged hold by simulate alone at ci, as if it named that stage there:
// the legs may part simulate from exhaustive, and the exhaustive module need not declare the hold.
// deep checks the hold as before.
func TestHoldsSimulateDecidesTheHoldsBySimulationAtCI(t *testing.T) {
	t.Run("legs", func(t *testing.T) {
		split := []fields{
			{"name": "sim", "stages": []string{"typecheck", "simulate", "go-tests"}},
			{"name": "tlc", "stages": []string{"exhaustive"}},
		}
		f := legsFixture(t)
		f.prop(1)["stage"] = "exhaustive"
		f.depth("ci")["legs"] = split
		f.refused("depths.ci.legs", "depths.ci.legs[0] runs simulate and depths.ci.legs[1] runs exhaustive, which together decide properties[0] (mutex)")
		f.depth("ci")["holds"] = "simulate"
		f.valid(1)
		f.depth("deep")["legs"] = split
		f.refused("depths.deep.legs", "depths.deep.legs[0] runs simulate and depths.deep.legs[1] runs exhaustive, which together decide properties[0] (mutex)")
	})
	t.Run("exhaustive module", func(t *testing.T) {
		f := newFixture(t)
		f.write(fixtureDir+"/finite.qnt", "module finite {\n  val bothEntered = false\n}\n")
		f.depth("ci")["exhaustive"].(fields)["main"], f.depth("ci")["exhaustive"].(fields)["module"] = "finite.qnt", "finite"
		f.refused("depths.ci.exhaustive.module", "missing definitions: mutex")
		f.depth("ci")["holds"] = "simulate"
		f.valid(1)
	})
}
