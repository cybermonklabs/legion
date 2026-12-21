package manifest

import "testing"

func TestFitOmitsFamiliesWithoutExhaustiveHolds(t *testing.T) {
	f := newFixture(t)
	in := familyInput()
	in["timeout"] = "351m"
	f.model["inputs"] = []fields{in}
	f.prop(0)["stage"] = "simulate"
	f.valid(1)
	f.prop(0)["stage"] = "exhaustive"
	f.refused("depths.deep", "at --jobs 4, the time term")
}
