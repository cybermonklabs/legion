package independent

import (
	"slices"
	"testing"
)

// A step word that joins steps that run together with `+` is each of its steps on the line a plan
// orders the issue's phases by, each naming its own phase in the word's order: the default steps
// that join the tester and the reviewer put the phases in the default steps' own order, which
// reads as no line of the plan's own (nil), and a join in the other order puts reviewing before
// testing. A join that holds a step of no phase, the merger's, reads the default steps. The fault
// it catches is the word read whole, `tester+reviewer` as a role of the deployment, which would put
// the phase step where the tester and the reviewer stand (its control: planLine with the word
// uncut, under which the second row reads design, implementing, step, retro and merging).
func TestAJoinedStepWordIsEachOfItsStepsOnThePlansLine(t *testing.T) {
	for _, row := range []struct {
		name  string
		steps []string
		want  []string
	}{
		{"the default steps, the tester and the reviewer joined", []string{"planner", "implementer", "tester+reviewer", "acceptance:owner"}, nil},
		{"the reviewer joined to the tester", []string{"implementer", "reviewer+tester"},
			[]string{phaseDesign, phaseImplementing, phaseReviewing, phaseTesting, phaseRetro, phaseMerging}},
		{"a join of keyed steps", []string{"implementer", "tester:t+reviewer:r", "acceptance:owner"},
			[]string{phaseDesign, phaseImplementing, phaseTesting, phaseReviewing, phaseAccepting, phaseRetro, phaseMerging}},
		{"a join of a role of the deployment", []string{"implementer", "tester+prober"},
			[]string{phaseDesign, phaseImplementing, phaseTesting, phaseStep, phaseRetro, phaseMerging}},
		{"a join that holds the merger", []string{"implementer", "tester+merger"}, nil},
	} {
		if got := planLine(row.steps); !slices.Equal(got, row.want) {
			t.Errorf("%s: planLine(%q) = %q, want %q", row.name, row.steps, got, row.want)
		}
	}
}
