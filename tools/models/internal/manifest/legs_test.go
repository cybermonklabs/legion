package manifest

import "testing"

func leanLegged(t *testing.T) (*fixture, fields) {
	t.Helper()
	f := newFixture(t)
	lean := f.addLean()
	comparison := f.addGo(lean, "comparison")
	comparison["run"], comparison["fuzz"], comparison["tags"] = "^FuzzAnswer$", "FuzzAnswer", []any{"leanlink"}
	seeds := f.addGo(lean, "seeds")
	seeds["run"], seeds["tags"] = "^TestFixedSeeds$", []any{"leanlink"}
	addComparison(lean, "agrees", "comparison")
	addComparison(lean, "seedsAgree", "seeds")
	f.write("go.work", "go 1.23\n\nuse ./"+fixtureDir+"\n")
	f.write(fixtureDir+"/go.mod", "module example.com/fixture\ngo 1.23\n")
	f.write(fixtureDir+"/answer_test.go", "package fixture\n")
	depth(lean, "ci")["fuzz"], depth(lean, "ci")["seeds"] = "1s", []any{"7"}
	depth(lean, "deep")["fuzz"], depth(lean, "deep")["seeds"] = "1s", []any{"7", "11"}
	depth(lean, "ci")["legs"] = []fields{
		{"name": "proofs", "stages": []any{"build", "axioms"}},
		{"name": "compare", "stages": []any{"go-tests", "fuzz"}, "go_tests": []any{"comparison"}},
		{"name": "seeds", "stages": []any{"go-tests"}, "go_tests": []any{"seeds"}},
	}
	return f, lean
}

func leg(m fields, i int) fields { return depth(m, "ci")["legs"].([]fields)[i] }

func TestLeanLegsDivideTheGoTestsByName(t *testing.T) {
	f, _ := leanLegged(t)
	f.valid(2)
	legs := f.load().Models()[1].Depths["ci"].Legs
	if len(legs) != 3 || legs[1].Name != "compare" || len(legs[1].GoTests) != 1 || legs[1].GoTests[0] != "comparison" {
		t.Fatalf("legs %+v", legs)
	}
}

func TestLeanLegRefusals(t *testing.T) {
	const model = "models[1] (lean)"
	for _, tc := range []struct {
		name, field, reason string
		edit                func(lean fields)
	}{
		{"unknown stage", "depths.ci.legs[0].stages[0]", "expected a Lean stage: build, axioms, go-tests, fuzz",
			func(lean fields) { leg(lean, 0)["stages"] = []any{"simulate", "axioms"} }},
		{"unknown go_test", "depths.ci.legs[2].go_tests[0]", "expected one of this model's go_tests that a property checks at ci",
			func(lean fields) { leg(lean, 2)["go_tests"] = []any{"nope"} }},
		{"go_test in two legs", "depths.ci.legs[2].go_tests[1]", "comparison also runs in depths.ci.legs[1]; each Go test runs in one leg",
			func(lean fields) { leg(lean, 2)["go_tests"] = []any{"seeds", "comparison"} }},
		{"build without axioms", "depths.ci.legs[0].stages", "build and axioms run in one leg",
			func(lean fields) { leg(lean, 0)["stages"] = []any{"build"} }},
		{"go-tests without names", "depths.ci.legs[2].go_tests", "a leg that runs go-tests or fuzz names the go_tests it runs",
			func(lean fields) { delete(leg(lean, 2), "go_tests") }},
		{"fuzz target outside a fuzz leg", "depths.ci.legs[1].go_tests[0]", "comparison has the fuzz target FuzzAnswer, which depths.ci runs, so its leg runs fuzz",
			func(lean fields) { leg(lean, 1)["stages"] = []any{"go-tests"} }},
		{"go_test in no leg", "depths.ci.legs", "no leg names the Go test seeds, which a property checks at ci",
			func(lean fields) {
				legs := depth(lean, "ci")["legs"].([]fields)
				depth(lean, "ci")["legs"] = legs[:2]
			}},
		{"a depth that runs a Go test without the seeds another depth gives", "depths.deep.seeds",
			"another depth gives seeds, so a Go test here reads LEGION_MODEL_SEEDS and skips without them; give this depth seeds too",
			func(lean fields) { delete(depth(lean, "deep"), "seeds") }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, lean := leanLegged(t)
			tc.edit(lean)
			f.refused(tc.field, tc.reason, model)
		})
	}
}
