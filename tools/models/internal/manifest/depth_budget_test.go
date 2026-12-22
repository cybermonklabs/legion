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
	// A 1s transpile keeps the totals about the checks: one for the entry, one for the fault's tree.
	deep["exhaustive"].(fields)["timeouts"] = fields{"hold": "100m", "witness": "200m", "fault": "100m", "transpile": "1s"}
	f.refused("depths.deep", "24002s, exceeding the nightly timeout of an enormous test (21000s)")
	f.prop(1)["timeout"] = "10m"
	f.valid(1)
	f.fault()["timeout"] = "300m"
	f.refused("depths.deep", "24602s, exceeding the nightly timeout of an enormous test (21000s)")
}

// The transpile of an entry is one command however many checks read it, and a fault patches a
// tree of its own, so the budget counts one transpile for each entry and one for each fault.
func TestDeepBudgetCountsOneTranspilePerEntryAndFault(t *testing.T) {
	f := newFixture(t)
	ex := temporalEntries(f)
	for k, v := range ex {
		f.depth("deep")["exhaustive"].(fields)[k] = v
	}
	f.fault()["violates"] = "live"
	deep := f.depth("deep")
	delete(deep, "simulate")
	// Four checks of 87 minutes, plus three 40-second transpiles, exactly fit the 21000 s timeout.
	deep["exhaustive"].(fields)["timeouts"] = fields{"hold": "87m", "witness": "87m", "temporal": "87m", "fault": "87m", "transpile": "40s"}
	f.valid(1)
	deep["exhaustive"].(fields)["timeouts"].(fields)["transpile"] = "41s"
	f.refused("depths.deep", "21003s, exceeding the nightly timeout of an enormous test")
}
