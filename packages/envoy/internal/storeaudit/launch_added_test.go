package storeaudit_test

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/storesites"
)

// addedSettingsHideNoStore runs p, a process that drops an added setting (droppedSettings), on the
// first hub under the release's grant in the untagged pass twice at once, as two subtests: with its
// added settings on a first hub of withOn, as noSwitchedProcessWritesOnTheFirstHub judges it, and
// without them, but those a run without them keeps, on a first hub of withoutOn, judged as every run
// and on its writes. Two runs never share a cluster: each calloutd queue-subscribes in one group, so
// one run's calloutd could place the other's process. Once both have ended it holds the run without
// them to the run with them: it requests no store the run with them does not, so no added setting
// hides one, and it drives each periodic task and event the run with them drove.
func addedSettingsHideNoStore(t *testing.T, list storesites.List, p storesites.Process, withOn, withoutOn *cluster) {
	t.Helper()
	var with, without *result
	var runs sync.WaitGroup
	runs.Go(func() {
		t.Run("with its added settings", func(t *testing.T) { with = withOn.firstHubRun(late{t}, list, p, grantRelease, untagged) })
	})
	runs.Go(func() {
		t.Run("without its added settings", func(t *testing.T) { without = withoutOn.withoutAddedRun(late{t}, list, p, untagged) })
	})
	runs.Wait()
	if with == nil || without == nil {
		t.FailNow()
	}
	for _, problem := range addedSettingsProblems(p.Name, with, without) {
		t.Error(problem)
	}
}

// addedSettingsProblems are the ways without, p's run without its added settings, fails to be held
// to with, its run with them: a store it requests that with does not, an event with drove or a
// periodic task with showed that it did not, and a store or a task of which with, or a store of
// which without, showed nothing, which would hold the other to nothing.
func addedSettingsProblems(p string, with, without *result) []string {
	requested := func(res *result) map[string]bool {
		stores := map[string]bool{}
		for request := range res.requested {
			stores[request.store] = true
		}
		return stores
	}
	var problems []string
	first, second := requested(with), requested(without)
	if len(first) == 0 {
		problems = append(problems, fmt.Sprintf("%s with its added settings requested no store, so its run without them is held to none", p))
	}
	if len(second) == 0 {
		problems = append(problems, fmt.Sprintf("%s without its added settings requested no store, so it shows no store an added setting hides", p))
	}
	for _, store := range slices.Sorted(maps.Keys(second)) {
		if !first[store] {
			problems = append(problems, fmt.Sprintf("%s without its added settings requested %s, which the run with them did not: an added setting hides that store", p, store))
		}
	}
	events := func(res *result) map[string]bool {
		names := map[string]bool{}
		for _, event := range res.Events {
			name, _, _ := strings.Cut(event, ":")
			names[name] = true
		}
		return names
	}
	drove := events(without)
	for _, event := range slices.Sorted(maps.Keys(events(with))) {
		if !drove[event] {
			problems = append(problems, fmt.Sprintf("%s without its added settings drove no %s event, which the run with them drove", p, event))
		}
	}
	for _, task := range slices.Sorted(maps.Keys(with.tasks)) {
		switch {
		case with.tasks[task] == "":
			problems = append(problems, fmt.Sprintf("%s with its added settings showed no pass of the periodic task %s, so its run without them is held to none", p, task))
		case without.tasks[task] == "":
			problems = append(problems, fmt.Sprintf("%s without its added settings showed no pass of the periodic task %s, of which the run with them %s", p, task, with.tasks[task]))
		}
	}
	return problems
}

// addedSettingsRecordWithoutThem runs the storeaudit pass of the process's run without its added
// settings on the first hub (withoutAddedRun), a test of its own: it records each request's site.
func addedSettingsRecordWithoutThem(t testing.TB, name string) {
	t = late{t}
	list, p, c := soleRun(t, name)
	c.withoutAddedRun(t, list, p, storeaudit)
}

// droppedSettings are the added settings of p that a run without its added settings leaves out:
// each that such a run does not keep (keptSetting).
func droppedSettings(p storesites.Process) []string {
	var dropped []string
	for _, a := range p.Added {
		if !keptSetting(a.Setting) {
			dropped = append(dropped, a.Setting)
		}
	}
	return dropped
}

// withoutAddedRun runs p in build b under its production settings with none of its added settings
// but those a run without them keeps, on a first hub of its own, under the release's grant alone,
// started and restarted, and judges it as every run, on its writes and on its requests of each store
// it needs. It drives the events and runs through the periods of the run with its added settings,
// with no floor: the first hub lacks no store, so the process waits for none.
func (c *cluster) withoutAddedRun(t testing.TB, list storesites.List, p storesites.Process, b build) *result {
	t.Helper()
	acc := c.account(t)
	fill := c.fillFirst(t, list, acc)
	r := productionRun(p, firstHub+" without its added settings", b, true)
	r.withoutAdded = true
	r.drives = func(string) bool { return false }
	r.until = func(string) bool { return true }
	r.grant = grantRelease + ", alone: the run without the added settings takes no reduced-grant run"
	r.notes = []string{fmt.Sprintf("without its added settings %v; it keeps the rig's connection and timing settings", droppedSettings(p))}
	res := c.execute(t, list, acc, r, fill)
	judgeWithoutAdded(t, list, res)
	return res
}

func judgeWithoutAdded(t testing.TB, list storesites.List, res *result) {
	t.Helper()
	judgeRun(t, res)
	judgeNoWrites(t, res)
	judgeRequestsEachNeeded(t, list, res)
}
