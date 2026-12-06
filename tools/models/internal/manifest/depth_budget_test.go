package manifest

import (
	"maps"
	"testing"
	"time"
)

// rowBounds is the bound of each of the fixture model's deep rows, by name.
func rowBounds(f *fixture) map[string]time.Duration {
	f.t.Helper()
	bounds := map[string]time.Duration{}
	for _, r := range f.load().Models()[0].Rows("deep") {
		bounds[r.Name] = time.Duration(r.Bound.Int64())
	}
	return bounds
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

// Each run counts in its row's bound at its own timeout in place of its kind's.
func TestDeepRowBoundsCountAPerRunTimeoutInPlaceOfItsKindBound(t *testing.T) {
	f := newFixture(t)
	deep := f.depth("deep")
	delete(deep, "simulate")
	// A 1s transpile keeps the totals about the checks: one for the entry, one for the fault's tree.
	deep["exhaustive"].(fields)["timeouts"] = fields{"hold": "100m", "witness": "200m", "fault": "100m", "transpile": "1s"}
	want := map[string]time.Duration{"holds:fixture.qnt:fixture": 200*time.Minute + 2*time.Second, "bothEntered": 200*time.Minute + time.Second}
	check := func() {
		t.Helper()
		if got := rowBounds(f); !maps.Equal(got, want) {
			t.Fatalf("row bounds %v, want %v", got, want)
		}
	}
	check()
	f.prop(1)["timeout"] = "10m"
	want["bothEntered"] = 10*time.Minute + time.Second
	check()
	f.fault()["timeout"] = "300m"
	want["holds:fixture.qnt:fixture"] = 400*time.Minute + 2*time.Second
	check()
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

// budgetSource keeps the fixture's first lines, which its fault patches, and adds the actions and
// properties that a second selector group and an Apalache check read.
const budgetSource = "module fixture {\n  invariant mutex = true\n  val bothEntered = false\n  var x: int\n" +
	"  action init = all { x' = 0 }\n  action step = all { x' = x + 1 }\n  action altInit = all { x' = 1 }\n" +
	"  invariant guard = true\n  val bounded = true\n}\n"

// The deep budget and the Job deadline count the runs the runner makes: one combined hold run for
// each selector group of TLC holds and one transpile for each entry, initializer and step that TLC
// reads and for each TLC fault's tree, and each Apalache property and its fault at their own
// timeout, with no transpile. An Apalache row past a Job's limit is refused, not cut.
func TestDeepBudgetCountsEachSelectorGroupAndApalacheRun(t *testing.T) {
	f := newFixture(t)
	f.write(fixtureMain, budgetSource)
	deep := f.depth("deep")
	delete(deep, "simulate")
	deep["exhaustive"].(fields)["timeouts"] = fields{"hold": "1m", "witness": "1m", "fault": "1m", "transpile": "10s"}
	budget := func(want time.Duration, what string) {
		t.Helper()
		if got := f.load().ExhaustiveBudget("fixture", "deep"); got.Int64() != int64(want) {
			t.Fatalf("budget = %s, want %s: %s", time.Duration(got.Int64()), want, what)
		}
	}
	budget(3*time.Minute+20*time.Second, "a hold, a witness and a fault, the entry's transpile and the fault tree's")
	addProperty(f.model, fields{"name": "guard", "kind": "hold", "stage": "exhaustive", "quint": fields{"init": "altInit"}})
	budget(4*time.Minute+30*time.Second, "a second selector group's own hold run and transpile")
	addProperty(f.model, fields{"name": "bounded", "kind": "hold", "stage": "exhaustive", "timeout": "7m", "quint": fields{"backend": "apalache", "steps": 2}})
	budget(11*time.Minute+30*time.Second, "an Apalache hold at its own timeout, with no transpile")
	f.model["faults"] = append(f.model["faults"].([]fields), fields{"name": "loose", "patch": fixturePatch, "violates": "bounded"})
	budget(18*time.Minute+30*time.Second, "its fault at the property's timeout, with no transpile")
	f.model["faults"].([]fields)[1]["timeout"] = "1m"
	budget(12*time.Minute+30*time.Second, "its fault at its own timeout")
	delete(f.model["faults"].([]fields)[1], "timeout")
	// The Apalache row, its property and its fault at the property's timeout, passes one Job, and
	// continues while each of its two checks fits one Job alone with the setup.
	f.prop(3)["timeout"] = "23h30m"
	f.valid(1)
	f.prop(3)["timeout"] = "23h30m1s"
	f.refused("depths.deep", "row bounded needs 169202s, with the 1800s Job setup 171002s, past the 86400s a build Job may run, and it cannot continue in another Job: its Apalache check of bounded has a 84601s bound, which with the 1800s setup passes the 86400s a Job may run")
}

// A fault's additional exhaustive observations are runs of the fault: each counts at the fault's
// bound, or its own timeout, and each observed selector pair its patched tree has not transpiled
// yet adds a transpile. An observation in simulate adds no exhaustive run.
func TestDeepBudgetCountsEachFaultObservation(t *testing.T) {
	f := newFixture(t)
	f.write(fixtureMain, budgetSource)
	delete(f.depth("deep"), "simulate")
	f.depth("deep")["exhaustive"].(fields)["timeouts"] = fields{"hold": "1m", "witness": "1m", "fault": "1m", "transpile": "10s"}
	addProperty(f.model, fields{"name": "guard", "kind": "hold"})
	addProperty(f.model, fields{"name": "bounded", "kind": "hold", "stage": "exhaustive", "quint": fields{"init": "altInit"}})
	budget := func(want time.Duration, what string) {
		t.Helper()
		if got := f.load().ExhaustiveBudget("fixture", "deep"); got.Int64() != int64(want) {
			t.Fatalf("budget = %s, want %s: %s", time.Duration(got.Int64()), want, what)
		}
	}
	// Two hold groups, a witness, the fault, two entry transpiles and the fault tree's.
	budget(4*time.Minute+30*time.Second, "the fault without observations")
	f.fault()["checks"] = []fields{{"property": "guard", "stage": "exhaustive"}}
	budget(5*time.Minute+30*time.Second, "an observation from the primary's own selectors in the fault's tree")
	f.fault()["checks"] = []fields{{"property": "guard", "stage": "exhaustive"}, {"property": "bounded", "stage": "exhaustive", "co_violation": "altInit starts past the guard"}}
	budget(6*time.Minute+40*time.Second, "an observation from other selectors, with its own patched transpile")
	f.fault()["timeout"] = "2m"
	budget(9*time.Minute+40*time.Second, "the fault's own timeout bounds its observations too")
}
