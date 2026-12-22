package manifest

import "testing"

func TestDeepBudgetOmitsFamiliesWithoutExhaustiveHolds(t *testing.T) {
	f := newFixture(t)
	in := familyInput()
	in["timeout"] = "351m"
	f.model["inputs"] = []fields{in}
	f.prop(0)["stage"] = "simulate"
	f.valid(1)
	f.prop(0)["stage"] = "exhaustive"
	f.refused("depths.deep", "exceeding the nightly timeout of an enormous test")
}
