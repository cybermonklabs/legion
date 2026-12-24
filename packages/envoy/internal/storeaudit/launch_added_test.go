package storeaudit_test

import (
	"fmt"
	"maps"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/storesites"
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

// addedSettingsRecord runs one of the pair's storeaudit passes, without its added settings or with
// them, on a cluster of the test's own: each records each request's site and is judged on its
// writes and its records alone, so the two need no test in common.
func addedSettingsRecord(t *testing.T, name string, withoutAdded bool) {
	list := register(t)
	addedRun(t, list, processNamed(t, list, name), storeaudit, withoutAdded)
}

// droppedSettings are the added settings of p that a run without its added settings leaves out:
// each that is no setting of the rig's connection.
func droppedSettings(p storesites.Process) []string {
	var dropped []string
	for _, a := range p.Added {
		if !connectionSetting(a.Setting) {
			dropped = append(dropped, a.Setting)
		}
	}
	return dropped
}

// addedPair runs the process twice in build b, at once, as two subtests each on a cluster of its
// own (addedRun): one with its added settings, the other without them. A process that drops no
// setting (droppedSettings) has no second run: its run without them is its first, as that run's
// report line says, and without is nil. It answers the results once both have ended.
func addedPair(t *testing.T, name string, b build) (with, without *result) {
	t.Helper()
	list := register(t)
	p := processNamed(t, list, name)
	pair := []bool{false, true}
	if len(droppedSettings(p)) == 0 {
		pair = pair[:1]
	}
	results := make([]*result, len(pair))
	t.Run("pair", func(t *testing.T) {
		for i, withoutAdded := range pair {
			t.Run(addedLabel(withoutAdded), func(t *testing.T) {
				t.Parallel()
				results[i] = addedRun(t, list, p, b, withoutAdded)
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

func addedLabel(withoutAdded bool) string {
	if withoutAdded {
		return "without its added settings"
	}
	return "with its added settings"
}

// addedRun runs p once in build b on a cluster of its own, on an account the applied hub's makers
// fill, under the release's grant alone: with its added settings, or under its production settings
// with only the rig's connection settings added, held one production interval after its serving
// point. It fails t on what fails every run and on a write, and answers the result.
func addedRun(t *testing.T, list storesites.List, p storesites.Process, b build, withoutAdded bool) *result {
	t.Helper()
	dropped := droppedSettings(p)
	c := startCluster(t, 1)
	acc := c.account(t)
	fill := c.fillApplied(t, list, acc)
	r := productionRun(p, appliedHub+" "+addedLabel(withoutAdded), b, true)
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
	return res
}
