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
	unit := mergebot.Staging{Repo: stagingRepo, ID: uuid.New(), SHA: "staged",
		Members: []mergebot.Member{{Number: 3, Head: "h3"}, {Number: 4, Head: "h4", Lower: 3}}}
	push := mergebot.StagingPush{N: 1, Run: 82}
	unknown := mergebot.Cause{Unknown: "the run has no failed-target file"}
	t.Run("own_failure_leaves", func(t *testing.T) {
		proven := mergebot.Cause{Complete: true, Targets: []mergebot.CauseTarget{{Label: "//c:test", Members: []int{3}}}}
		o := mergebot.DecideGroupOutcome(unit, mergebot.GroupResult{Push: push, Cause: proven})
		if o.Verdict != mergebot.StagingLeaves || !slices.Equal(unitLeftNumbers(o.Left), []int{3, 4}) {
			t.Fatalf("outcome %+v; want the unit to leave", o)
		}
	})
	t.Run("unknown_cause_runs_on_main_alone", func(t *testing.T) {
		for _, tc := range []struct {
			name  string
			files func(*testing.T) [][]byte
		}{
			{"no_failed_target_file", func(*testing.T) [][]byte { return nil }},
			{"incomplete_file", func(t *testing.T) [][]byte { return [][]byte{failedTargets(t, false, zTest)} }},
		} {
			t.Run(tc.name, func(t *testing.T) {
				r := newStagingRig(t)
				r.group.Members = stack(1, 3)
				r.recordGroup(t)
				r.g.jobs[100] = redStagingJobs()
				r.g.failures[100] = mergebot.RunFailures{Jobs: failureEntries(tc.files(t)...)}
				r.step(t)
				requireUnknownStaging(t, r, 1)
				r.group.BaseSHA = "new-main"
				r.group.Members = append([]mergebot.Member{{Number: 2, Head: "head-2"}}, stack(1, 3)...)
				r.recordGroup(t)
				r.step(t)
				all := r.all(t)
				if len(all) != 2 || !slices.Equal(unitMembers(all[1].Members), []int{1, 3}) || all[1].BaseSHA != r.group.BaseSHA ||
					len(r.builder.sent) != 2 || r.builder.sent[1].Base != r.group.BaseSHA {
					t.Fatalf("stagings = %+v, pushes %+v; want the unit alone on the moved main, at once; %s", all, r.builder.sent, r.logs.String())
				}
			})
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
		first := r.first(t)
		finish(first, noGraph)
		finishSecondRun(t, r, finish, first, noGraph)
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

func TestMergeBotRedGroupProvenCauses(t *testing.T) {
	t.Parallel()
	group := mergebot.Staging{Repo: stagingRepo, ID: uuid.New(), SHA: "staged", Members: []mergebot.Member{{Number: 1, Head: "h1"}, {Number: 2, Head: "h2"},
		{Number: 3, Head: "h3"}, {Number: 4, Head: "h4", Lower: 3}, {Number: 5, Head: "h5"}}}
	push := mergebot.StagingPush{N: 1, Run: 81}
	proven := mergebot.Cause{Complete: true, Targets: []mergebot.CauseTarget{
		{Label: "//a:test", Members: []int{1}}, {Label: "//c:test", Members: []int{3}},
	}}
	t.Run("every_proven_member_leaves", func(t *testing.T) {
		o := mergebot.DecideGroupOutcome(group, mergebot.GroupResult{Push: push, Cause: proven})
		if o.Verdict != mergebot.StagingLeaves || !slices.Equal(unitLeftNumbers(o.Left), []int{1, 3, 4}) {
			t.Fatalf("outcome %+v; want #1 and #3 to leave, #4 with the layer below it", o)
		}
		for _, l := range o.Left {
			want := map[int]string{1: mergebot.LeftOwnFailure, 3: mergebot.LeftOwnFailure, 4: mergebot.LeftLayerBelow}[l.Number]
			if l.Reason != want || l.Run != 81 {
				t.Fatalf("departure %+v; want reason %s at run 81", l, want)
			}
		}
		if o.Left[0].Test != "//a:test" || o.Left[1].Test != "//c:test" {
			t.Fatalf("departures %+v do not name the failed test that proves each cause", o.Left)
		}
	})
	t.Run("others_run_again_together", func(t *testing.T) {
		o := mergebot.DecideGroupOutcome(group, mergebot.GroupResult{Push: push, Cause: proven})
		if len(o.Halves) != 0 || slices.ContainsFunc(o.Left, func(l mergebot.StagingLeft) bool { return l.Number == 2 || l.Number == 5 }) {
			t.Fatalf("outcome %+v; want #2 and #5 to stay together, with no split", o)
		}
	})
	t.Run("no_proven_cause_splits_in_board_order", func(t *testing.T) {
		for name, cause := range map[string]mergebot.Cause{
			"several_can_cause": {Complete: true, Targets: []mergebot.CauseTarget{{Label: "//a:test", Members: []int{1, 2}}}},
			"file_incomplete":   {Targets: []mergebot.CauseTarget{{Label: "//a:test"}}},
			"file_missing":      {Unknown: "the run has no failed-target file"},
		} {
			o := mergebot.DecideGroupOutcome(group, mergebot.GroupResult{Push: push, Cause: cause})
			if o.Verdict != mergebot.StagingSplits || len(o.Left) != 0 || !slices.EqualFunc(o.Halves, [][]int{{1, 2}, {3, 4, 5}}, slices.Equal[[]int]) {
				t.Fatalf("%s: outcome %+v; want halves [1 2] and [3 4 5] in board order, the stack kept whole", name, o)
			}
		}
	})
	t.Run("no_member_can_cause_lands", func(t *testing.T) {
		o := mergebot.DecideGroupOutcome(group, mergebot.GroupResult{Push: push, Cause: mergebot.Cause{Complete: true, Targets: []mergebot.CauseTarget{{Label: "//infra:test"}}}})
		if o.Verdict != mergebot.StagingLands || len(o.Left) != 0 || o.Record.Verdict != string(mergebot.CauseLands) {
			t.Fatalf("outcome %+v; want the group to merge on a failure no member can cause", o)
		}
	})
	t.Run("cause_reenters_only_at_new_head", func(t *testing.T) {
		r := redGroupRig(t, []mergebot.Member{{Number: 1, Head: "head-1"}, {Number: 2, Head: "head-2"}, {Number: 3, Head: "head-3"}}, true, xTest)
		r.step(t)
		requireLeft(t, r, mergebot.StagingLeaves, mergebot.LeftOwnFailure, "//pkg:x_test", 2)
		r.step(t)
		if all := r.all(t); len(all) != 2 || !slices.Equal(unitMembers(all[1].Members), []int{1, 3}) {
			t.Fatalf("stagings = %+v; want #2 left out at the head whose run proved it; %s", all, r.logs.String())
		}
		r.group.Members[1].Head = "head-2-fixed"
		r.recordGroup(t)
		r.step(t)
		all := r.all(t)
		if len(all) != 3 || !slices.Equal(unitMembers(all[2].Members), []int{1, 2, 3}) || all[2].Members[1].Head != "head-2-fixed" {
			t.Fatalf("stagings = %+v; want #2 back at its new head; %s", all, r.logs.String())
		}
	})
}
