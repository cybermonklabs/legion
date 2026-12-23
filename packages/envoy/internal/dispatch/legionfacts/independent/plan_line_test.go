package independent

import (
	"slices"
	"testing"
)

func TestAJoinedStepWordIsEachOfItsStepsOnThePlansLine(t *testing.T) {
	for _, row := range []struct {
		name  string
		steps []string
		want  []string
	}{
		{"stored steps in the default phase order, the tester and reviewer joined", []string{"planner", "implementer", "tester+reviewer", "acceptance:owner"}, nil},
		{"the reviewer joined to the tester", []string{"implementer", "reviewer+tester"},
			[]string{phaseDesign, phaseImplementing, phaseReviewing, phaseTesting, phaseRetro, phaseMerging}},
		{"a join of keyed steps", []string{"implementer", "tester:t+reviewer:r", "acceptance:owner"},
			[]string{phaseDesign, phaseImplementing, phaseTesting, phaseReviewing, phaseAccepting, phaseRetro, phaseMerging}},
		{"a join of a role of the issue's plan", []string{"implementer", "tester+prober"},
			[]string{phaseDesign, phaseImplementing, phaseTesting, phaseStep, phaseRetro, phaseMerging}},
		{"a join that holds the merger", []string{"implementer", "tester+merger"}, nil},
	} {
		if got := planLine(row.steps); !slices.Equal(got, row.want) {
			t.Errorf("%s: planLine(%q) = %q, want %q", row.name, row.steps, got, row.want)
		}
	}
}
