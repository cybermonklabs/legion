package manifest

import "testing"

func TestDeepFuzzBudgetCountsSelectedFuzzGroupsNotProperties(t *testing.T) {
	f := newFixture(t)
	m := f.addLean()
	a := f.addGo(m, "fuzzed")
	a["fuzz"] = "FuzzReplay"
	f.addGo(m, "plain")
	addComparison(m, "hidden", "fuzzed")
	m["properties"].([]fields)[1]["depths"] = []string{"ci"}
	addComparison(m, "visible", "plain")
	depth(m, "ci")["fuzz"] = "1s"
	depth(m, "deep")["fuzz"] = "351m"
	f.valid(2)
	delete(m["properties"].([]fields)[1], "depths")
	f.refused("depths.deep", "exceeding", "models[1] (lean)")
}

func TestDeepBudgetCountsAPerRunTimeoutInPlaceOfItsKindBound(t *testing.T) {
	f := newFixture(t)
	deep := f.depth("deep")
	delete(deep, "simulate") // Without simulation, TLC runs the witness and the fault as well as the hold.
	deep["exhaustive"].(fields)["timeouts"] = fields{"hold": "100m", "witness": "200m", "fault": "100m"}
	f.refused("depths.deep", "24000s, exceeding the 350-minute job limit (21000s)")
	f.prop(1)["timeout"] = "10m"
	f.valid(1)
	f.fault()["timeout"] = "300m"
	f.refused("depths.deep", "24600s, exceeding the 350-minute job limit (21000s)")
}
