package store

import (
	"maps"
	"slices"
	"strings"
	"testing"
)

// A delivery takes the runs that its keys reach before the change log. A way to a run that the lock does not know leaves that
// run for later, where a write of the run holds it and waits for the change log.
func TestTheRunLocksKnowEveryWayFromAPullRequestToARun(t *testing.T) {
	t.Parallel()
	installed := slices.DeleteFunc(slices.Sorted(maps.Keys(RowSecurityClasses)), func(name string) bool { return !RowSecurityClasses[name].installed() })
	below := map[string][]string{}
	for open := []string{"pull_request_items"}; len(open) != 0; open = open[1:] {
		if _, walked := below[open[0]]; walked {
			continue
		}
		below[open[0]] = nil
		for _, step := range RowSecurityClasses.propagationSteps(open[0], installed) {
			below[open[0]] = append(below[open[0]], step.table)
			open = append(open, step.table)
		}
	}
	leads := map[string]bool{"delivery_runs": true}
	for grown := true; grown; {
		grown = false
		for table, reached := range below {
			if !leads[table] && slices.ContainsFunc(reached, func(name string) bool { return leads[name] }) {
				leads[table], grown = true, true
			}
		}
	}
	if !leads["pull_request_items"] || !leads["merge_window_merge_groups"] {
		t.Fatalf("the tables on the way from a pull request to a run are %v, which leaves out its merge groups", slices.Sorted(maps.Keys(leads)))
	}
	delete(leads, "pull_request_items")
	locks := RunLocksSQL("select $1::text as repo, $2::integer as number")
	for _, table := range slices.Sorted(maps.Keys(leads)) {
		if !strings.Contains(locks, "public."+table+" ") {
			t.Errorf("the keys of a pull request reach its runs by %s, and the lock on the runs does not follow them there", table)
		}
	}
}
