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
		{"not a stage", "depths.ci.legs[1].stages[0]", "expected a Quint stage: typecheck, test, inductive, simulate, exhaustive, go-tests", legs(quint, []string{"faults"})},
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

// The fit rule judges each leg of a deep depth on its own, the one that runs exhaustive with every
// TLC check of the depth.
func TestFitJudgesEachDeepLeg(t *testing.T) {
	f := legsFixture(t)
	f.model["faults"] = []fields{}
	delete(f.depth("ci"), "legs")
	f.depth("deep")["legs"] = []fields{
		{"name": "quint", "stages": []string{"typecheck", "simulate", "exhaustive"}},
		{"name": "go", "stages": []string{"go-tests"}},
	}
	f.depth("deep")["exhaustive"].(fields)["timeouts"] = fields{"hold": "100m", "witness": "100m", "transpile": "1m"}
	f.valid(1)
	model := f.load().Models()[0]
	if quint, goTests := Fit(model, "deep", "quint", HostedRunner), Fit(model, "deep", "go", HostedRunner); quint.WorstMinutes <= 100 || goTests.WorstMinutes >= 100 {
		t.Fatalf("legs: quint %+v, go %+v; want the TLC checks in the quint leg alone", quint, goTests)
	}
	f.depth("deep")["exhaustive"].(fields)["timeouts"].(fields)["hold"] = "400m"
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
