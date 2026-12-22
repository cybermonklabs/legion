package storeaudit_test

import (
	"fmt"
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/storesites"
)

// productionInterval is how long the run without the added settings holds after its serving
// point: the longest period of the periodic work the serving processes run under production's
// settings, Dispatch's CI reconcile (cireconcile.Interval) and the listeners' session consumer
// sweep and role claim reap, each 5 minutes, and a margin for the pass to answer. The added
// settings bring that work sooner; without them only this wait brings a pass.
const productionInterval = 5*time.Minute + 10*time.Second

// The reach-back Job adds only settings of the rig's connection, so its run without its added
// settings is its run with them: addedPair makes that one run, whose report line says so, in each
// build in one test.
func TestAddedSettingsHideNoStoreInTheReachBackJob(t *testing.T) {
	t.Run(string(untagged), func(t *testing.T) { addedSettingsHideNoStore(t, storesites.ReachBack) })
	t.Run(string(storeaudit), func(t *testing.T) { addedSettingsRecord(t, storesites.ReachBack) })
}

func TestAddedSettingsHideNoStoreInTheWebhookListener(t *testing.T) {
	addedSettingsHideNoStore(t, storesites.WebhookListener)
}

func TestAddedSettingsHideNoStoreInTheListenerBesideDispatch(t *testing.T) {
	addedSettingsHideNoStore(t, storesites.DispatchListener)
}

func TestAddedSettingsHideNoStoreInDispatch(t *testing.T) {
	addedSettingsHideNoStore(t, storesites.Dispatch)
}

func TestAddedSettingsRecordInTheWebhookListener(t *testing.T) {
	addedSettingsRecord(t, storesites.WebhookListener)
}

func TestAddedSettingsRecordInTheListenerBesideDispatch(t *testing.T) {
	addedSettingsRecord(t, storesites.DispatchListener)
}

func TestAddedSettingsRecordInDispatch(t *testing.T) {
	addedSettingsRecord(t, storesites.Dispatch)
}

// addedSettingsHideNoStore: the process with the variable, run with its added settings and then
// without them but the rig's connection settings, requests in the second run no store the first
// does not, and writes no store in either.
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

// addedPair runs the process twice in build b, one run after the other on the test's one cluster,
// each started once on a fresh account the applied hub's makers fill: first with its added
// settings, then under its production settings with only the rig's connection settings added,
// held one production interval after its serving point, each under the release's grant alone. A
// process whose every added setting is of the rig's connection has no second run: its run without
// them is its first, as that run's report line says, and without is nil. It fails t on what fails
// every run and on a write from either, and answers the results.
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
	c := startCluster(t, len(pair))
	var results []*result
	for _, withoutAdded := range pair {
		acc := c.account(t)
		fill := c.fillApplied(t, list, acc)
		r := productionRun(p, appliedHub+" with its added settings", b, true)
		r.starts = 1
		r.grant = grantRelease + ", alone: a run with or without its added settings takes no reduced-grant run"
		r.notes = []string{"one start, with no restart: a run with or without its added settings is started once"}
		if len(dropped) == 0 {
			r.notes = append(r.notes, "its run without its added settings is this run: each setting it adds is of the rig's connection")
		}
		if withoutAdded {
			r.hub = appliedHub + " without its added settings"
			r.withoutAdded = true
			r.hold = productionInterval
			r.notes = append(r.notes, fmt.Sprintf("held %s after its serving point, one production interval; it leaves out %v", productionInterval, dropped))
		}
		res := c.execute(t, list, acc, r, fill)
		judgeRun(t, res)
		judgeNoWrites(t, res)
		c.clearAccount(t, acc)
		results = append(results, res)
	}
	if len(results) == 1 {
		return results[0], nil
	}
	return results[0], results[1]
}
