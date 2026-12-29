package mergewindow_test

import (
	"fmt"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
)

func building(numbers []int, built ...int) mergewindow.Snapshot {
	entries := inQueue(numbers...)
	var groups []string
	for k, n := range numbers {
		entries[k].Group, entries[k].State, entries[k].Position = fmt.Sprintf("g%d", n), "QUEUED", k+1
		if slices.Contains(built, n) {
			entries[k].State = "AWAITING_CHECKS"
		}
		groups = append(groups, entries[k].Group)
	}
	s := capped(3, entries, queuedPulls(numbers...)...)
	s.MergeGroups = groups
	return s
}

func placesOf(places []mergewindow.QueuePlace) []string {
	var named []string
	for _, p := range places {
		named = append(named, fmt.Sprintf("%d:#%d", p.Place, p.Number))
	}
	return named
}

func requirePlan(t *testing.T, plan mergewindow.TailPlan, remove, building []string, refused string) {
	t.Helper()
	if !slices.Equal(placesOf(plan.Remove), remove) || !slices.Equal(placesOf(plan.Building), building) || plan.Refused != refused {
		t.Fatalf("plan removes %v, building %v, refused %q; want %v, %v, %q", placesOf(plan.Remove), placesOf(plan.Building), plan.Refused, remove, building, refused)
	}
}

func TestTailRemovalsListsEveryEntryBehindTheHindmostMergeGroupBeingBuilt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name             string
		built            []int
		remove, building []string
	}{
		{"two groups built at the front", []int{1, 2}, []string{"5:#5", "4:#4", "3:#3"}, []string{"1:#1", "2:#2"}},
		{"a group built behind one that is not", []int{1, 3}, []string{"5:#5", "4:#4"}, []string{"1:#1", "3:#3"}},
		{"the tail's group built", []int{5}, nil, []string{"5:#5"}},
		{"no group built, though each entry has a head commit", nil, []string{"5:#5", "4:#4", "3:#3", "2:#2", "1:#1"}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			requirePlan(t, mergewindow.TailRemovals(building([]int{1, 2, 3, 4, 5}, row.built...)), row.remove, row.building, "")
		})
	}
}

func TestTailRemovalsProtectsEveryStateButQueued(t *testing.T) {
	t.Parallel()
	for _, state := range []string{"AWAITING_CHECKS", "MERGEABLE", "LOCKED", "UNMERGEABLE", "A_STATE_GITHUB_ADDS_LATER"} {
		t.Run(state, func(t *testing.T) {
			s := building([]int{1, 2, 3})
			s.Queue[1].State = state
			plan := mergewindow.TailRemovals(s)
			requirePlan(t, plan, []string{"3:#3"}, []string{"2:#2"}, "")
			if plan.Building[0].State != state || plan.Remove[0].State != "QUEUED" {
				t.Fatalf("the plan's states are %q and %q, want %q and QUEUED", plan.Building[0].State, plan.Remove[0].State, state)
			}
		})
	}
}

func TestTailRemovalsListsAnEntryWithNoPullRequestByItsPlace(t *testing.T) {
	t.Parallel()
	s := building([]int{1, 2}, 1)
	s.Queue = append(s.Queue, mergewindow.QueueEntry{Head: "h99", State: "QUEUED", Position: 3})
	requirePlan(t, mergewindow.TailRemovals(s), []string{"3:#0", "2:#2"}, []string{"1:#1"}, "")
}

func TestTailRemovalsRefusesWithNoCapOrWithGitHubUnread(t *testing.T) {
	t.Parallel()
	noCap := building([]int{1, 2, 3}, 1)
	noCap.QueueCap = 0
	requirePlan(t, mergewindow.TailRemovals(noCap), nil, nil, "acme/widgets has no queue cap")

	unread := building([]int{1, 2, 3}, 1)
	unread.Unread = "GitHub not read since 2026-12-05T12:00:00Z"
	requirePlan(t, mergewindow.TailRemovals(unread), nil, nil, "GitHub not read since 2026-12-05T12:00:00Z")

	never := capped(3, nil)
	never.QueueUnread = "the merge queue of acme/widgets"
	requirePlan(t, mergewindow.TailRemovals(never), nil, nil, "the merge queue of acme/widgets not read")

	stateless := building([]int{1, 2, 3}, 1)
	stateless.Queue[2].State = ""
	requirePlan(t, mergewindow.TailRemovals(stateless), nil, nil, "the state of the merge queue entry at place 3 was not recorded")

	for _, position := range []int{0, 4} {
		torn := building([]int{1, 2, 3}, 1)
		torn.Queue[2].Position = position
		requirePlan(t, mergewindow.TailRemovals(torn), nil, nil, fmt.Sprintf("the recorded order and GitHub's positions disagree: the entry at place 3 is at position %d", position))
	}
}
