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

func TestMergeBotGroupOutcomeDecidesEveryRunEnd(t *testing.T) {
	t.Parallel()
	group := outcomeStaging(Member{Number: 1, Head: "h1"}, Member{Number: 2, Head: "h2", Lower: 1}, Member{Number: 3, Head: "h3"})
	push := StagingPush{N: 1, Run: 83}
	if o := DecideGroupOutcome(group, GroupResult{Push: push, NoResult: true, RunAgain: []string{BuildServiceWork}}); o.Verdict != "" ||
		!slices.Equal(o.RunAgain, []string{BuildServiceWork}) || len(o.Left) != 0 || len(o.Halves) != 0 {
		t.Fatalf("run with no result: outcome %+v; want the same commit to run again", o)
	}
	if o := DecideGroupOutcome(group, GroupResult{Push: push, NoResult: true, RunAgain: []string{BuildServiceWork}}); o.OutsideCancel {
		t.Fatalf("run with no result: outcome %+v; want it not counted as cancelled outside the bot", o)
	}
	if o := DecideGroupOutcome(group, GroupResult{Push: push, NoResult: true, OutsideCancel: true, RunAgain: []string{"start"}, RunAgainNamed: []int{}}); o.Verdict != "" ||
		!o.OutsideCancel || !slices.Equal(o.RunAgain, []string{"start"}) || o.RunAgainNamed == nil || len(o.Left) != 0 {
		t.Fatalf("run cancelled outside the bot: outcome %+v; want the same commit to run again as an outside cancel that names no pull request", o)
	}
	if o := DecideGroupOutcome(group, GroupResult{Push: push, Passed: true}); o.Verdict != StagingPassed || len(o.Left) != 0 {
		t.Fatalf("passed run: outcome %+v; want the group to merge", o)
	}
	notReady := []StagingLeft{{Repo: group.Repo, Staging: group.ID, Number: 1, Head: "h1", Reason: LeftNotReady, Run: 83, Test: "head changed"}}
	if o := DecideGroupOutcome(group, GroupResult{Push: push, NotReady: notReady}); o.Verdict != StagingNotReady || !slices.Equal(leftNumbers(o.Left), []int{1, 2}) {
		t.Fatalf("member not ready at the run's end: outcome %+v; want #1 to leave with the layer above it", o)
	}
}
