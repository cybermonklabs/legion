package mergebot

import (
	"slices"
	"testing"

	"github.com/google/uuid"
)

func outcomeStaging(members ...Member) Staging {
	return Staging{Repo: "acme/widgets", ID: uuid.New(), SHA: "staged", BaseSHA: "base", Members: members}
}

func leftNumbers(left []StagingLeft) []int {
	numbers := make([]int, len(left))
	for i, l := range left {
		numbers[i] = l.Number
	}
	return numbers
}

func TestMergeBotRedGroupProvenCauses(t *testing.T) {
	t.Parallel()
	group := outcomeStaging(Member{Number: 1, Head: "h1"}, Member{Number: 2, Head: "h2"}, Member{Number: 3, Head: "h3"},
		Member{Number: 4, Head: "h4", Lower: 3}, Member{Number: 5, Head: "h5"})
	push := StagingPush{N: 1, Run: 81}
	proven := Cause{Complete: true, Targets: []CauseTarget{
		{Label: "//a:test", Members: []int{1}}, {Label: "//c:test", Members: []int{3}},
	}}
	t.Run("every_proven_member_leaves", func(t *testing.T) {
		o := DecideGroupOutcome(group, GroupResult{Push: push, Cause: proven})
		if o.Verdict != StagingLeaves || !slices.Equal(leftNumbers(o.Left), []int{1, 3, 4}) {
			t.Fatalf("outcome %+v; want #1 and #3 to leave, #4 with the layer below it", o)
		}
		for _, l := range o.Left {
			want := map[int]string{1: LeftOwnFailure, 3: LeftOwnFailure, 4: LeftLayerBelow}[l.Number]
			if l.Reason != want || l.Run != 81 {
				t.Fatalf("departure %+v; want reason %s at run 81", l, want)
			}
		}
		if o.Left[0].Test != "//a:test" || o.Left[1].Test != "//c:test" {
			t.Fatalf("departures %+v do not name the failed test that proves each cause", o.Left)
		}
	})
	t.Run("others_run_again_together", func(t *testing.T) {
		o := DecideGroupOutcome(group, GroupResult{Push: push, Cause: proven})
		if len(o.Halves) != 0 || slices.ContainsFunc(o.Left, func(l StagingLeft) bool { return l.Number == 2 || l.Number == 5 }) {
			t.Fatalf("outcome %+v; want #2 and #5 to stay together, with no split", o)
		}
	})
	t.Run("no_proven_cause_splits_in_board_order", func(t *testing.T) {
		for name, cause := range map[string]Cause{
			"several_can_cause": {Complete: true, Targets: []CauseTarget{{Label: "//a:test", Members: []int{1, 2}}}},
			"file_incomplete":   {Targets: []CauseTarget{{Label: "//a:test"}}},
			"file_missing":      {Unknown: "the run has no failed-target file"},
		} {
			o := DecideGroupOutcome(group, GroupResult{Push: push, Cause: cause})
			if o.Verdict != StagingSplits || len(o.Left) != 0 || !slices.EqualFunc(o.Halves, [][]int{{1, 2}, {3, 4, 5}}, slices.Equal[[]int]) {
				t.Fatalf("%s: outcome %+v; want halves [1 2] and [3 4 5] in board order, the stack kept whole", name, o)
			}
		}
	})
	t.Run("no_member_can_cause_lands", func(t *testing.T) {
		o := DecideGroupOutcome(group, GroupResult{Push: push, Cause: Cause{Complete: true, Targets: []CauseTarget{{Label: "//infra:test"}}}})
		if o.Verdict != StagingLands || len(o.Left) != 0 || o.Record.Verdict != string(CauseLands) {
			t.Fatalf("outcome %+v; want the group to merge on a failure no member can cause", o)
		}
	})
	t.Run("cause_reenters_only_at_new_head", func(t *testing.T) {
		g := Group{BaseSHA: "base", Members: []Member{{Number: 1, Head: "h1"}, {Number: 2, Head: "h2"}}}
		excluded := map[int][]string{1: {"h1"}}
		if got := SelectStagingCandidates(g.Members, g, excluded, nil); len(got.Members) != 1 || got.Members[0].Number != 2 {
			t.Fatalf("selection %+v; want #1 left out at the head that caused the failure", got.Members)
		}
		g.Members[0].Head = "h1-merged-main"
		if got := SelectStagingCandidates(g.Members, g, excluded, nil); len(got.Members) != 2 {
			t.Fatalf("selection %+v; want #1 back at its new head", got.Members)
		}
	})
}

func TestMergeBotRedGroupOneUnit(t *testing.T) {
	t.Parallel()
	unit := outcomeStaging(Member{Number: 3, Head: "h3"}, Member{Number: 4, Head: "h4", Lower: 3})
	push := StagingPush{N: 1, Run: 82}
	unknown := Cause{Unknown: "the run has no failed-target file"}
	t.Run("own_failure_leaves", func(t *testing.T) {
		for name, cause := range map[string]Cause{
			"proven":     {Complete: true, Targets: []CauseTarget{{Label: "//c:test", Members: []int{3}}}},
			"incomplete": {Targets: []CauseTarget{{Label: "//c:test"}}},
		} {
			o := DecideGroupOutcome(unit, GroupResult{Push: push, Cause: cause})
			if o.Verdict != StagingLeaves || !slices.Equal(leftNumbers(o.Left), []int{3, 4}) {
				t.Fatalf("%s: outcome %+v; want the unit to leave", name, o)
			}
		}
	})
	t.Run("unknown_cause_runs_on_main_alone", func(t *testing.T) {
		o := DecideGroupOutcome(unit, GroupResult{Push: push, Cause: unknown})
		if o.Verdict != StagingUnknown || o.Unknown != unknown.Unknown || len(o.Left) != 0 {
			t.Fatalf("outcome %+v; want one more run of the unit alone", o)
		}
		other := Member{Number: 1, Head: "h1"}
		g := Group{BaseSHA: "base", Members: []Member{other, unit.Members[0], unit.Members[1]}}
		holds := []StagingMemberHold{{Members: unit.Members, History: StagingHold{Count: 1, BaseSHA: "base"}}}
		got := SelectStagingCandidates(g.Members, g, nil, holds)
		if !slices.Equal(numbersOf(got.Members), []int{3, 4}) {
			t.Fatalf("selection %v; want the unit alone on the current main, at once", numbersOf(got.Members))
		}
	})
	t.Run("leaves_when_that_run_fails", func(t *testing.T) {
		o := DecideGroupOutcome(unit, GroupResult{Push: push, Cause: unknown, PriorUnknown: 1})
		if o.Verdict != StagingLeaves || !slices.Equal(leftNumbers(o.Left), []int{3, 4}) || o.Left[0].Reason != LeftFailedAlone {
			t.Fatalf("outcome %+v; want the unit to leave after its run alone failed", o)
		}
	})
	t.Run("merges_when_that_run_passes", func(t *testing.T) {
		o := DecideGroupOutcome(unit, GroupResult{Push: push, Passed: true, PriorUnknown: 1})
		if o.Verdict != StagingPassed || len(o.Left) != 0 {
			t.Fatalf("outcome %+v; want the unit to merge after its run alone passed", o)
		}
	})
}

func numbersOf(members []Member) []int {
	numbers := make([]int, len(members))
	for i, m := range members {
		numbers[i] = m.Number
	}
	return numbers
}
