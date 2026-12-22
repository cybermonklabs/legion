package manifest

import (
	"os"
	"strconv"
	"strings"
	"testing"
)

// TestDeepTimeoutMatchesTheNightlyConfig: the validator holds a deep depth's bounds to the timeout
// the nightly run gives an enormous test, and both name one number. The test runs in the checkout's
// directory of this package (testcheckout), and its data holds //:.bazelrc.
func TestDeepTimeoutMatchesTheNightlyConfig(t *testing.T) {
	data, err := os.ReadFile("../../../../.bazelrc")
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, line := range strings.Split(string(data), "\n") {
		if value, ok := strings.CutPrefix(strings.TrimSpace(line), "test:nightly --test_timeout="); ok {
			found = append(found, value)
		}
	}
	if len(found) != 1 {
		t.Fatalf(".bazelrc has %d test:nightly --test_timeout lines, want 1: %q", len(found), found)
	}
	timeouts := strings.Split(found[0], ",")
	enormous, err := strconv.Atoi(timeouts[len(timeouts)-1])
	if err != nil || len(timeouts) != 4 {
		t.Fatalf("test:nightly --test_timeout=%s: want four seconds values, short to enormous", found[0])
	}
	if enormous != DeepTimeoutSeconds {
		t.Fatalf("test:nightly gives an enormous test %d s, but the deep budget is %d s", enormous, DeepTimeoutSeconds)
	}
}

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
