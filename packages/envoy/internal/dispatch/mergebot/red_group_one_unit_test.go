package mergebot_test

import (
	"slices"
	"testing"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

func unitLeftNumbers(left []mergebot.StagingLeft) []int {
	numbers := make([]int, len(left))
	for i, l := range left {
		numbers[i] = l.Number
	}
	return numbers
}

func unitMembers(members []mergebot.Member) []int {
	numbers := make([]int, len(members))
	for i, m := range members {
		numbers[i] = m.Number
	}
	return numbers
}

func TestMergeBotRedGroupOneUnit(t *testing.T) {
	t.Parallel()
	unit := mergebot.Staging{Repo: "acme/widgets", ID: uuid.New(), SHA: "staged", BaseSHA: "base",
		Members: []mergebot.Member{{Number: 3, Head: "h3"}, {Number: 4, Head: "h4", Lower: 3}}}
	push := mergebot.StagingPush{N: 1, Run: 82}
	unknown := mergebot.Cause{Unknown: "the run has no failed-target file"}
	t.Run("own_failure_leaves", func(t *testing.T) {
		for name, cause := range map[string]mergebot.Cause{
			"proven":     {Complete: true, Targets: []mergebot.CauseTarget{{Label: "//c:test", Members: []int{3}}}},
			"incomplete": {Targets: []mergebot.CauseTarget{{Label: "//c:test"}}},
		} {
			o := mergebot.DecideGroupOutcome(unit, mergebot.GroupResult{Push: push, Cause: cause})
			if o.Verdict != mergebot.StagingLeaves || !slices.Equal(unitLeftNumbers(o.Left), []int{3, 4}) {
				t.Fatalf("%s: outcome %+v; want the unit to leave", name, o)
			}
		}
	})
	t.Run("unknown_cause_runs_on_main_alone", func(t *testing.T) {
		o := mergebot.DecideGroupOutcome(unit, mergebot.GroupResult{Push: push, Cause: unknown})
		if o.Verdict != mergebot.StagingUnknown || o.Unknown != unknown.Unknown || len(o.Left) != 0 {
			t.Fatalf("outcome %+v; want one more run of the unit alone", o)
		}
		other := mergebot.Member{Number: 1, Head: "h1"}
		g := mergebot.Group{BaseSHA: "base", Members: []mergebot.Member{other, unit.Members[0], unit.Members[1]}}
		holds := []mergebot.StagingMemberHold{{Members: unit.Members, History: mergebot.StagingHold{Count: 1, BaseSHA: "base"}}}
		got := mergebot.SelectStagingCandidates(g.Members, g, nil, holds)
		if !slices.Equal(unitMembers(got.Members), []int{3, 4}) {
			t.Fatalf("selection %v; want the unit alone on the current main, at once", unitMembers(got.Members))
		}
	})
	t.Run("leaves_when_that_run_fails", func(t *testing.T) {
		o := mergebot.DecideGroupOutcome(unit, mergebot.GroupResult{Push: push, Cause: unknown, PriorUnknown: 1})
		if o.Verdict != mergebot.StagingLeaves || !slices.Equal(unitLeftNumbers(o.Left), []int{3, 4}) || o.Left[0].Reason != mergebot.LeftFailedAlone {
			t.Fatalf("outcome %+v; want the unit to leave after its run alone failed", o)
		}
	})
	t.Run("merges_when_that_run_passes", func(t *testing.T) {
		r, g, _, finish := testerBuildStaging(t)
		r.group.Members = r.group.Members[:1]
		g.members = 1
		r.recordGroup(t)
		r.step(t)
		noGraph := testerBuildFailure(testerReachedTarget, "pkg/x.go")
		noGraph.GlobalNames = nil
		finish(r.first(t), noGraph)
		r.step(t)
		requireUnknownStaging(t, r, 1)
		r.step(t)
		r.step(t)
		all := r.all(t)
		if len(all) != 2 || !slices.Equal(unitMembers(all[1].Members), []int{1}) || len(all[1].Pushes) != 1 || all[1].Pushes[0].SentAt.IsZero() {
			t.Fatalf("stagings = %+v; want #1 staged once more alone after its unknown failure", all)
		}
		finish(all[1], nil)
		r.step(t)
		r.landSteps(t, g, 1)
		second := r.all(t)[1]
		if merges := g.merges(); !slices.Equal(merges, []string{"merge #1 head-1"}) || second.Verdict != mergebot.StagingPassed || second.EndedAt.IsZero() {
			t.Fatalf("merges = %v, second staging %+v; want #1 merged after its run alone passed; %s", merges, second, r.logs.String())
		}
	})
}
