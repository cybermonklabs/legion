package storeaudit_test

import (
	"fmt"
	"maps"
	"slices"
	"testing"
)

// productionInterval is how long the run without the added settings holds after its serving
// point. Under the rig's timing setting each periodic loop of the process runs at least every
// periodCap, those whose production period is 5 minutes among them (Dispatch's CI reconcile,
// cireconcile.Interval; the listeners' session consumer sweep and role claim reap), so periodCap
// brings a pass of each and passMargin lets the last one answer. The added settings bring some of
// that work sooner still; a run without them keeps the timing setting.
const productionInterval = periodCap + passMargin

// addedSettingsHideNoStore: the process with the variable, run with its added settings and run
// without them but the rig's connection settings, requests in the second run no store the first
// does not, and writes no store in either, in the untagged pass.
func addedSettingsHideNoStore(t *testing.T, name string) {
	with, without := addedPair(t, name, untagged)
	if without == nil {
		return
	}
	requested := func(res *result) map[string]bool {
		stores := map[string]bool{}
		for request := range res.requested {
			stores[request.store] = true
		}
		return stores
	}
	first := requested(with)
	for _, store := range slices.Sorted(maps.Keys(requested(without))) {
		if !first[store] {
			t.Errorf("%s without its added settings requested %s, which the run with them did not: an added setting hides that store", name, store)
		}
	}
}

// addedSettingsRecord runs the pair's storeaudit passes, which record each request's site and
// judge the writes and the records alone.
func addedSettingsRecord(t *testing.T, name string) {
	addedPair(t, name, storeaudit)
}

// addedPair runs the process twice in build b, at once, as two subtests each on a cluster of its
// own, each started once on an account the applied hub's makers fill: one with its added settings,
// the other under its production settings with only the rig's connection settings added, held one
// production interval after its serving point, each under the release's grant alone. A process
// whose every added setting is of the rig's connection has no second run: its run without them is
// its first, as that run's report line says, and without is nil. It fails t on what fails every run
// and on a write from either, and answers the results once both have ended.
func addedPair(t *testing.T, name string, b build) (with, without *result) {
	t.Helper()
	list := register(t)
	p := processNamed(t, list, name)
	var dropped []string
	for _, a := range p.Added {
		if !connectionSetting(a.Setting) {
			dropped = append(dropped, a.Setting)
		}
	}
	pair := []bool{false, true}
	if len(dropped) == 0 {
		pair = pair[:1]
	}
	results := make([]*result, len(pair))
	t.Run("pair", func(t *testing.T) {
		for i, withoutAdded := range pair {
			label := "with its added settings"
			if withoutAdded {
				label = "without its added settings"
			}
			t.Run(label, func(t *testing.T) {
				t.Parallel()
				c := startCluster(t, 1)
				acc := c.account(t)
				fill := c.fillApplied(t, list, acc)
				r := productionRun(p, appliedHub+" "+label, b, true)
				r.starts = 1
				r.grant = grantRelease + ", alone: a run with or without its added settings takes no reduced-grant run"
				r.notes = []string{"one start, with no restart: a run with or without its added settings is started once"}
				if len(dropped) == 0 {
					r.notes = append(r.notes, "its run without its added settings is this run: each setting it adds is of the rig's connection")
				}
				if withoutAdded {
					r.withoutAdded = true
					r.hold = productionInterval
					r.notes = append(r.notes, fmt.Sprintf("held %s after its serving point, one production interval; it leaves out %v", productionInterval, dropped))
				}
				res := c.execute(t, list, acc, r, fill)
				judgeRun(t, res)
				judgeNoWrites(t, res)
				results[i] = res
			})
		}
	})
	if slices.Contains(results, nil) {
		t.FailNow()
	}
	if len(results) == 1 {
		return results[0], nil
	}
	return results[0], results[1]
}
