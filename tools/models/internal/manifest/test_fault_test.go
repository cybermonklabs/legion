package manifest

import (
	"slices"
	"testing"
)

// A fault with tests names runs of quint.tests, which the test stage reruns on the patched model;
// it has no search, so it takes no stage or timeout and adds no TLC run.
func TestFaultWithTestsNamesRunsOfQuintTests(t *testing.T) {
	withTests := func(f *fixture, tests ...any) fields {
		f.model["quint"].(fields)["tests"] = []any{"fixture.qnt"}
		f.write(fixtureMain, "module fixture {\n  invariant mutex = true\n  val bothEntered = false\n  run refusedTest = true\n}\n")
		f.write(fixturePatch, "--- a/"+fixtureMain+"\n+++ b/"+fixtureMain+"\n@@ -1,3 +1,3 @@\n module fixture {\n-  invariant mutex = true\n+  invariant mutex = false\n   val bothEntered = false\n")
		f.fault()["tests"] = tests
		return f.fault()
	}
	t.Run("accepted", func(t *testing.T) {
		f := newFixture(t)
		withTests(f, "refusedTest")
		m := f.load()
		faults := m.Models()[0].Faults
		if len(faults) != 1 || !faults[0].InTest() || !slices.Equal(faults[0].Tests, []string{"refusedTest"}) {
			t.Fatalf("faults = %+v", faults)
		}
		without := newFixture(t)
		if got, want := m.ExhaustiveBudget("fixture", "ci"), without.load().ExhaustiveBudget("fixture", "ci"); got.Cmp(want) >= 0 {
			t.Fatalf("TLC budget with the fault in the test stage = %s, want less than %s with it as a patch", got, want)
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
			tc.edit(withTests(f, "refusedTest"))
			f.refused(tc.field, tc.reason)
		})
	}
}
