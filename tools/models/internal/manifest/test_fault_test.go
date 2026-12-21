package manifest

import (
	"slices"
	"testing"
)

// testFault gives the fixture's fault the tests named, which the fixture's main file declares.
func testFault(f *fixture, tests ...any) fields {
	f.model["quint"].(fields)["tests"] = []any{"fixture.qnt"}
	f.write(fixtureMain, "module fixture {\n  invariant mutex = true\n  val bothEntered = false\n  run refusedTest = true\n}\n")
	f.fault()["tests"] = tests
	return f.fault()
}

// A fault with tests names runs of quint.tests, which the test stage reruns on the patched model;
// it has no search, so it takes no stage or timeout and adds no TLC run.
func TestFaultWithTestsNamesRunsOfQuintTests(t *testing.T) {
	t.Run("accepted", func(t *testing.T) {
		f := newFixture(t)
		testFault(f, "refusedTest")
		m := f.load()
		faults := m.Models()[0].Faults
		if len(faults) != 1 || !faults[0].InTest() || !slices.Equal(faults[0].Tests, []string{"refusedTest"}) {
			t.Fatalf("faults = %+v", faults)
		}
		without := newFixture(t).load().Models()[0]
		exhaustive := []string{"exhaustive"}
		if got, want := WorstCase(m.Models()[0], "ci", exhaustive, 1), WorstCase(without, "ci", exhaustive, 1); got >= want {
			t.Fatalf("worst case of exhaustive with the fault in the test stage = %s, want less than %s with it as a patch", got, want)
		}
	})
	for _, tc := range []struct {
		name, field, reason string
		edit                func(fields)
	}{
		{"undeclared run", "faults[0].tests[0]", "otherTest is not a run declared in quint.tests", func(f fields) { f["tests"] = []any{"otherTest"} }},
		{"empty", "faults[0].tests", "expected a non-empty array", func(f fields) { f["tests"] = []any{} }},
		{"with a stage", "faults[0].stage", "a fault with tests runs in the test stage", func(f fields) { f["stage"] = "simulate" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			tc.edit(testFault(f, "refusedTest"))
			f.refused(tc.field, tc.reason)
		})
	}
}

// Only the leg that decides a property selects it, so a fault with tests needs test in that leg.
func TestFaultWithTestsGoesInTheLegThatDecidesItsProperty(t *testing.T) {
	f := newFixture(t)
	testFault(f, "refusedTest")
	f.addGo(f.model, "replay")
	addComparison(f.model, "agrees", "replay")
	split := func(first, second []string) {
		f.depth("ci")["legs"] = []fields{{"name": "first", "stages": first}, {"name": "second", "stages": second}}
	}
	split([]string{"typecheck", "test", "simulate", "exhaustive"}, []string{"go-tests"})
	f.valid(1)
	split([]string{"typecheck", "simulate", "exhaustive"}, []string{"typecheck", "test", "go-tests"})
	f.refused("depths.ci.legs", "faults[0] (no-guard) runs in test, which depths.ci.legs[1] runs, but depths.ci.legs[0] runs simulate, which decides its property mutex")
}
