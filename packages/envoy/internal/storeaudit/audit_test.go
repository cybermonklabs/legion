package storeaudit_test

import (
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/storesites"
)

func TestMain(m *testing.M) {
	os.Exit(cmdtest.Run(func() int { return storetest.Run(m.Run) }))
}

// register is the register the audit holds the processes to.
func register(t *testing.T) storesites.List {
	t.Helper()
	list, err := storesites.Load()
	if err != nil {
		t.Fatal(err)
	}
	return list
}

// builds are the two passes of each run: the untagged build the audit judges, then the storeaudit
// build, which records each request's site (Decision 11).
var builds = []build{untagged, storeaudit}

// countRuns makes t fail when its subtests made no run: a filter that selects none passes nothing.
func countRuns(t *testing.T) *int {
	t.Helper()
	runs := new(int)
	t.Cleanup(func() {
		if *runs == 0 {
			t.Error("no subtest of this test made a run: a filter that selects none tests nothing")
		}
	})
	return runs
}

// judgeRun fails t on what fails every run: a connection the account read refuses, and in the
// storeaudit pass a store request a server showed that no record holds.
func judgeRun(t *testing.T, res *result) {
	t.Helper()
	for _, problem := range res.AccountProblems {
		t.Errorf("%s %s on %s: %s", res.Process, res.Build, res.Account, problem)
	}
	for _, request := range res.Unrecorded {
		t.Errorf("%s %s on %s: the servers saw %s, and no recorded site holds a call on that store that can send that verb", res.Process, res.Build, res.Account, request)
	}
}

// judgeNoWrites fails t on each write from each of the three sources.
func judgeNoWrites(t *testing.T, res *result) {
	t.Helper()
	for _, source := range slices.Sorted(func(yield func(string) bool) {
		for source := range res.Writes {
			if !yield(source) {
				return
			}
		}
	}) {
		for _, write := range res.Writes[source] {
			t.Errorf("%s %s on the %s hub %s wrote a store, seen by the %s: %s", res.Process, res.Build, res.Hub, res.Account, source, write)
		}
	}
}

// opensOf are p's sites of use open of a store it needs under run.
func opensOf(list storesites.List, p string, run storesites.Settings) []storesites.SiteKey {
	needed := neededStores(list, p, run)
	var keys []storesites.SiteKey
	for _, site := range list.Sites {
		if !slices.Contains(needed, site.Store) {
			continue
		}
		if slices.ContainsFunc(site.Reached, func(r storesites.Reach) bool {
			return r.Process == p && r.Use == storesites.UseOpen && r.Settings.Satisfied(run)
		}) {
			keys = append(keys, site.SiteKey)
		}
	}
	return keys
}

// TestNoSwitchedProcessWritesOnTheFirstHub: on a hub whose stores the owning code made with the
// variable unset, with the settings an owning process writes back changed by the hub's admin,
// each process of R1 with the variable writes no store, from any of the three sources, and
// reaches each open site of a store it needs under production's settings.
func TestNoSwitchedProcessWritesOnTheFirstHub(t *testing.T) {
	list := register(t)
	c := startCluster(t, len(r1)*len(builds))
	runs := countRuns(t)
	for _, name := range r1 {
		t.Run(name, func(t *testing.T) {
			p := processNamed(t, list, name)
			for _, b := range builds {
				acc := c.account(t)
				fill := c.fillFirst(t, list, acc)
				r := productionRun(p, firstHub, b, true)
				res := c.execute(t, list, acc, r, fill)
				*runs++
				judgeRun(t, res)
				judgeNoWrites(t, res)
				if b == storeaudit {
					for _, site := range opensOf(list, name, r.settings) {
						if !res.reached[site] {
							t.Errorf("%s on the first hub reached no open site %s", name, site)
						}
					}
				}
				c.clearAccount(t, acc)
			}
		})
	}
}

// TestEachSwitchedProcessNamesAStoreOnTheEmptyHub: on a hub that holds no store, each process of
// R1 with the variable stops or waits, and its output names a store.
func TestEachSwitchedProcessNamesAStoreOnTheEmptyHub(t *testing.T) {
	list := register(t)
	c := startCluster(t, len(r1)*len(builds))
	runs := countRuns(t)
	for _, name := range r1 {
		t.Run(name, func(t *testing.T) {
			p := processNamed(t, list, name)
			for _, b := range builds {
				acc := c.account(t)
				r := productionRun(p, emptyHub, b, true)
				r.serving = 45 * time.Second
				res := c.execute(t, list, acc, r, nil)
				*runs++
				judgeRun(t, res)
				for i, start := range res.Starts {
					if start.ServedAfter != "" {
						t.Errorf("%s %s on the empty hub served its point at start %d, %s after it: it neither stopped nor waited", name, b, i+1, start.ServedAfter)
					}
				}
				if len(res.Waited) == 0 {
					t.Errorf("%s %s on the empty hub named no store in its output", name, b)
				}
				judgeNoWrites(t, res)
				c.clearAccount(t, acc)
			}
		})
	}
}

// TestTheMakersMakeEveryNeededStore: on an account `envoy-infra buckets create`, the table's
// Apply and the session listener filled with the variable unset, each process of R1 with the
// variable opens each store it needs and waits for none, with zero writes.
func TestTheMakersMakeEveryNeededStore(t *testing.T) {
	list := register(t)
	c := startCluster(t, len(r1)*len(builds))
	runs := countRuns(t)
	for _, name := range r1 {
		t.Run(name, func(t *testing.T) {
			p := processNamed(t, list, name)
			for _, b := range builds {
				acc := c.account(t)
				fill := c.fillApplied(t, list, acc)
				r := productionRun(p, appliedHub, b, true)
				res := c.execute(t, list, acc, r, fill)
				*runs++
				judgeRun(t, res)
				judgeNoWrites(t, res)
				for i, start := range res.Starts {
					if p.ServingPoint != "" && start.ServedAfter == "" {
						t.Errorf("%s %s on the applied hub reached no serving point at start %d: it waits for a store", name, b, i+1)
					}
				}
				for _, failure := range res.Readiness {
					t.Errorf("%s %s on the applied hub failed a readiness read: %s", name, b, failure)
				}
				for _, store := range neededStores(list, name, r.settings) {
					if !slices.ContainsFunc(res.Requested, func(request string) bool { return strings.HasSuffix(request, " "+store) }) {
						t.Errorf("%s %s on the applied hub never requested %s, a store it needs", name, b, store)
					}
				}
				c.clearAccount(t, acc)
			}
		})
	}
}

// writesOf is whether a site the register lists, reached by p under run, can create or update a
// store.
func writesOf(list storesites.List, p string, run storesites.Settings) bool {
	for _, site := range list.Sites {
		if !slices.Contains(site.Verbs, storesites.VerbCreate) && !slices.Contains(site.Verbs, storesites.VerbUpdate) {
			continue
		}
		if slices.ContainsFunc(site.Reached, func(r storesites.Reach) bool { return r.Process == p && r.Settings.Satisfied(run) }) {
			return true
		}
	}
	return false
}

// TestTheControlsSeeEachGatedWrite: each process of R1 alone with the variable unset, on an
// account holding each store it needs at which the register names no create site of it, sends at
// least one create or update, which the three sources see; a process whose register names no
// create or update site is skipped by name.
func TestTheControlsSeeEachGatedWrite(t *testing.T) {
	list := register(t)
	c := startCluster(t, len(r1)*len(builds))
	runs := countRuns(t)
	for _, name := range r1 {
		t.Run(name, func(t *testing.T) {
			p := processNamed(t, list, name)
			r := productionRun(p, controlHub, untagged, false)
			if !writesOf(list, name, r.settings) {
				t.Logf("%s: the register names no create or update site of it under its production settings, so it has no control to see", name)
			}
			for _, b := range builds {
				acc := c.account(t)
				fill := c.fillControl(t, list, acc, name, r.settings)
				r.build = b
				res := c.execute(t, list, acc, r, fill)
				*runs++
				judgeRun(t, res)
				if writesOf(list, name, r.settings) && res.writes() == 0 {
					t.Errorf("%s %s with the variable unset sent no create or update the three sources saw", name, b)
				}
				c.clearAccount(t, acc)
			}
		})
	}
}
