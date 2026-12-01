package manifest

import (
	"testing"
	"time"
)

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

// ExhaustiveBudget reads the manifest again for the job deadline, so it needs its own guard.
func TestExhaustiveBudgetCountsPerRunTimeouts(t *testing.T) {
	f := newFixture(t)
	f.declareTemporal()
	f.depth("deep")["exhaustive"].(fields)["timeouts"] = fields{"hold": "1m", "witness": "2m", "temporal": "4m", "fault": "3m"}
	f.prop(1)["timeout"], f.prop(2)["timeout"], f.fault()["timeout"] = "10s", "30s", "20s"
	if got := f.load().ExhaustiveBudget("fixture", "deep"); got.Int64() != int64(120*time.Second) {
		t.Fatalf("budget = %s, want 120s: hold 60s, witness 10s, temporal 30s, fault 20s", got)
	}
}
