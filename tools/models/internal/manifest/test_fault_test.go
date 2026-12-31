package manifest

import (
	"slices"
	"testing"
)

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

func TestAFaultWithTestsRunsInTheLegThatRunsTheTests(t *testing.T) {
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
	f.valid(1)
}

func TestLegsWithTheTestsApartFromTheSearchesDivideTheFaults(t *testing.T) {
	searches := Leg{Name: "searches", Stages: []string{"typecheck", "simulate", "exhaustive"}}
	tests := Leg{Name: "tests", Stages: []string{"typecheck", "test"}}
	m := Model{
		Properties: []Property{{Name: "both", Kind: "hold"}, {Name: "scripted", Kind: "hold"}, {Name: "seen", Kind: "witness"}},
		Faults: []Fault{
			{Name: "found", Violates: "both"}, {Name: "staged", Violates: "both", Tests: []string{"aTest"}},
			{Name: "alone", Violates: "scripted", Tests: []string{"bTest"}},
		},
	}
	for _, row := range []struct {
		leg                     Leg
		faults, decided, others []string
	}{
		{searches, []string{"found"}, []string{"both", "scripted", "seen"}, nil},
		{tests, []string{"staged", "alone"}, nil, []string{"both", "scripted"}},
		{Leg{Name: "whole", Stages: []string{"typecheck", "test", "simulate", "exhaustive"}}, []string{"found", "staged", "alone"}, []string{"both", "scripted", "seen"}, nil},
	} {
		t.Run(row.leg.Name, func(t *testing.T) {
			got := row.leg.Select(m)
			var faults, decided, others []string
			for _, f := range got.Faults {
				faults = append(faults, f.Name)
			}
			for _, p := range got.Properties {
				if row.leg.Decides(p) {
					decided = append(decided, p.Name)
				} else {
					others = append(others, p.Name)
				}
			}
			if !slices.Equal(faults, row.faults) || !slices.Equal(decided, row.decided) || !slices.Equal(others, row.others) {
				t.Fatalf("the leg runs the faults %v, decides %v and selects %v beside them, want %v, %v and %v", faults, decided, others, row.faults, row.decided, row.others)
			}
		})
	}
	if left := len(tests.Select(m).TestStageFaults("ci")); left != 2 {
		t.Fatalf("the tests' leg runs %d faults in its test stage, want 2", left)
	}
}

func TestAFaultWithTestsOfAnInductiveHoldStaysInTheLegOfItsProof(t *testing.T) {
	f := inductiveFixture(t)
	testFault(f, "refusedTest")["violates"] = "proved"
	f.write(fixtureMain, inductiveSource)
	f.depth("ci")["legs"] = []fields{{"name": "proof", "stages": []string{"typecheck", "inductive", "simulate", "exhaustive"}}, {"name": "tests", "stages": []string{"test"}}}
	f.refused("depths.ci.legs", "faults[0] (no-guard) runs in test, which depths.ci.legs[1] runs, but depths.ci.legs[0] runs inductive, which decides its property proved")
}
