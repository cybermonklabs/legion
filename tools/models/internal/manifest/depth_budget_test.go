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
	// A 1s transpile keeps the totals about the checks: one for the entry, one for the fault's tree.
	deep["exhaustive"].(fields)["timeouts"] = fields{"hold": "100m", "witness": "200m", "fault": "100m", "transpile": "1s"}
	f.refused("depths.deep", "24002s, exceeding the 350-minute job limit (21000s)")
	f.prop(1)["timeout"] = "10m"
	f.valid(1)
	f.fault()["timeout"] = "300m"
	f.refused("depths.deep", "24602s, exceeding the 350-minute job limit (21000s)")
}

// The transpile of an entry is one command however many checks read it, and a fault patches a
// tree of its own, so the budget counts one transpile for each entry and one for each fault.
func TestDeepBudgetCountsOneTranspilePerEntryAndFault(t *testing.T) {
	f := newFixture(t)
	ex := temporalEntries(f) // A second entry: the temporal module.
	for k, v := range ex {
		f.depth("deep")["exhaustive"].(fields)[k] = v
	}
	f.fault()["violates"] = "live"
	deep := f.depth("deep")
	delete(deep, "simulate")
	deep["exhaustive"].(fields)["timeouts"] = fields{"hold": "1m", "witness": "1m", "temporal": "1m", "fault": "1m", "transpile": "10s"}
	// Four checks of a minute each; three transpiles: the safety entry, the live entry and the
	// fault's patched tree.
	if got := f.load().ExhaustiveBudget("fixture", "deep"); got.Int64() != int64(4*time.Minute+30*time.Second) {
		t.Fatalf("budget = %s, want 4m30s", got)
	}
}

// ExhaustiveBudget reads the manifest again for the job deadline, so it needs its own guard.
func TestExhaustiveBudgetCountsPerRunTimeouts(t *testing.T) {
	f := newFixture(t)
	f.declareTemporal()
	f.depth("deep")["exhaustive"].(fields)["timeouts"] = fields{"hold": "1m", "witness": "2m", "temporal": "4m", "fault": "3m", "transpile": "1s"}
	f.prop(1)["timeout"], f.prop(2)["timeout"], f.fault()["timeout"] = "10s", "30s", "20s"
	if got := f.load().ExhaustiveBudget("fixture", "deep"); got.Int64() != int64(122*time.Second) {
		t.Fatalf("budget = %s, want 122s: hold 60s, witness 10s, temporal 30s, fault 20s, two transpiles of 1s", got)
	}
}
