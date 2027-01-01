package mergebot

import (
	"fmt"
	"maps"
	"slices"
	"strings"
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

func TestMergeBotGroupOutcomeDecidesEveryRunEnd(t *testing.T) {
	t.Parallel()
	group := outcomeStaging(Member{Number: 1, Head: "h1"}, Member{Number: 2, Head: "h2", Lower: 1}, Member{Number: 3, Head: "h3"})
	push := StagingPush{N: 1, Run: 83}
	if o := DecideGroupOutcome(group, GroupResult{Push: push, NoResult: true, RunAgain: []string{BuildServiceWork}}); o.Verdict != "" ||
		!slices.Equal(o.RunAgain, []string{BuildServiceWork}) || len(o.Left) != 0 || len(o.Halves) != 0 || o.OutsideCancel {
		t.Fatalf("run with no result: outcome %+v; want the same commit to run again, not counted as cancelled outside the bot", o)
	}
	if o := DecideGroupOutcome(group, GroupResult{Push: push, NoResult: true, OutsideCancel: true, RunAgain: []string{"start"}, RunAgainNamed: []int{}}); o.Verdict != "" ||
		!o.OutsideCancel || !slices.Equal(o.RunAgain, []string{"start"}) || o.RunAgainNamed == nil || len(o.Left) != 0 {
		t.Fatalf("run cancelled outside the bot: outcome %+v; want the same commit to run again as an outside cancel that names no pull request", o)
	}
	if o := DecideGroupOutcome(group, GroupResult{Push: push, Passed: true}); o.Verdict != StagingPassed || len(o.Left) != 0 {
		t.Fatalf("passed run: outcome %+v; want the group to merge", o)
	}
	t.Run("member_not_ready_leaves_and_the_others_merge", func(t *testing.T) {
		notReady := []StagingLeft{{Repo: group.Repo, Staging: group.ID, Number: 1, Head: "h1", Reason: LeftNotReady, Run: 83, Test: "draft"}}
		o := DecideGroupOutcome(group, GroupResult{Push: push, Passed: true, NotReady: notReady})
		if o.Verdict != StagingPassed || !slices.Equal(leftNumbers(o.Left), []int{1, 2}) || o.Left[0].Reason != LeftNotReady || o.Left[1].Reason != LeftLayerBelow {
			t.Fatalf("passed run with #1 not ready at its end: outcome %+v; want a pass with #1 gone, the layer above it with it", o)
		}
	})
	t.Run("third_run_with_no_result_ends_the_group", func(t *testing.T) {
		withRuns := func(runs int) Staging {
			s := group
			s.Pushes = []StagingPush{{N: 1, Reason: PushFirst}, {N: 2, Reason: PushRetry}}
			for i := 1; i < runs; i++ {
				reason := PushRunsAgain
				if i%2 == 0 {
					reason = PushOutsideCancel
				}
				s.Pushes = append(s.Pushes, StagingPush{N: len(s.Pushes) + 1, Reason: reason})
			}
			return s
		}
		for _, tc := range []struct {
			name  string
			r     GroupResult
			works []string
		}{
			{"no_result", GroupResult{NoResult: true, RunAgain: []string{BuildServiceWork}, RunAgainNamed: []int{}}, []string{BuildServiceWork}},
			{"cancelled_outside", GroupResult{NoResult: true, OutsideCancel: true, RunAgain: []string{"start"}, RunAgainNamed: []int{}}, []string{"start"}},
			{"cancelled_job", GroupResult{Cause: Cause{Complete: true, Cancelled: true, Targets: []CauseTarget{{Label: "//outside:test"}}}, RunAgain: []string{"stopped sibling"}},
				[]string{"stopped sibling"}},
			{"jobs_with_no_result", GroupResult{Cause: Cause{Complete: true, NoResult: []string{"bazel B", "bazel A"}}, RunAgain: []string{"bazel A", "setup"}},
				[]string{"bazel A", "bazel B", "setup"}},
			{"cancel_only_the_failed_targets_name", GroupResult{Cause: Cause{Complete: true, Cancelled: true, Targets: []CauseTarget{{Label: "//outside:test"}}}},
				[]string{CancelledInFailedTargetsWork}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				for _, runs := range []int{CancelLimit - 1, CancelLimit} {
					s := withRuns(runs)
					if runs < CancelLimit {
						s.Cancels = map[string]int{}
						for _, work := range tc.works {
							s.Cancels[work] = CancelLimit
						}
					}
					r := tc.r
					r.Push = StagingPush{N: s.Pushes[len(s.Pushes)-1].N, Run: 83}
					o := DecideGroupOutcome(s, r)
					if !slices.Equal(o.RunAgain, tc.works) || o.OutsideCancel != r.OutsideCancel || !slices.Equal(o.RunAgainNamed, r.RunAgainNamed) ||
						(o.RunAgainNamed == nil) != (r.RunAgainNamed == nil) {
						t.Fatalf("run %d with no result: outcome %+v; want the works %q of the run, named %v, cancelled outside %t",
							runs, o, tc.works, r.RunAgainNamed, r.OutsideCancel)
					}
					if runs < CancelLimit {
						if o.Verdict != "" || len(o.Left) != 0 {
							t.Fatalf("run %d with no result, cancels %v: outcome %+v; want the same commit to run again", runs, s.Cancels, o)
						}
						continue
					}
					if o.Verdict != StagingCancelledThrice || !slices.Equal(leftNumbers(o.Left), []int{1, 2, 3}) {
						t.Fatalf("run %d with no result: outcome %+v; want the group to end with every member gone", runs, o)
					}
					for _, l := range o.Left {
						if l.Reason != LeftCancelledThrice || l.Run != 83 || l.Test != strings.Join(tc.works, ", ") ||
							!slices.Equal(l.Named, r.RunAgainNamed) || (l.Named == nil) != (r.RunAgainNamed == nil) {
							t.Fatalf("departure %+v; want cancelled_three_times at run 83 for %q, naming %v", l, tc.works, r.RunAgainNamed)
						}
					}
				}
			})
		}
	})
	t.Run("stalled_run_ends_the_group", func(t *testing.T) {
		o := DecideGroupOutcome(group, GroupResult{Push: push, Stalled: "no verdict in time", NotReady: []StagingLeft{{Number: 1}}})
		if o.Verdict != StagingStalled || o.Stalled != "no verdict in time" || len(o.Left) != 0 || len(o.RunAgain) != 0 {
			t.Fatalf("outcome %+v; want the stall to end the group as stalled, with its reason", o)
		}
	})
}

func TestMergeBotAMemberNotReadyAtTheRunsEndLeavesAndTheOthersTakeTheOutcome(t *testing.T) {
	t.Parallel()
	group := outcomeStaging(Member{Number: 1, Head: "h1"}, Member{Number: 2, Head: "h2", Lower: 1}, Member{Number: 3, Head: "h3"},
		Member{Number: 4, Head: "h4"}, Member{Number: 5, Head: "h5"})
	push := StagingPush{N: 1, Run: 84}
	notReady := func(s Staging, numbers ...int) []StagingLeft {
		var left []StagingLeft
		for _, number := range numbers {
			m, _ := memberNumber(s.Members, number)
			left = append(left, stagingLeft(s, m, LeftNotReady, push.Run, "draft", []int{}))
		}
		return left
	}
	reasons := func(left []StagingLeft) map[int]string {
		got := map[int]string{}
		for _, l := range left {
			got[l.Number] = l.Reason
		}
		return got
	}
	gone := map[int]string{1: LeftNotReady, 2: LeftLayerBelow}
	for _, tc := range []struct {
		name    string
		s       Staging
		result  GroupResult
		verdict StagingVerdict
		left    map[int]string
		halves  [][]int
	}{
		{"passed_the_others_merge", group, GroupResult{Push: push, Passed: true, NotReady: notReady(group, 1)}, StagingPassed, gone, nil},
		{"failure_no_member_caused_the_others_merge", group, GroupResult{Push: push, Cause: Cause{Complete: true, Targets: []CauseTarget{{Label: "//infra:test"}}}, NotReady: notReady(group, 1)},
			StagingLands, gone, nil},
		{"proven_member_leaves_with_them", group, GroupResult{Push: push, Cause: Cause{Complete: true, Targets: []CauseTarget{{Label: "//c:test", Members: []int{3}}}}, NotReady: notReady(group, 1)},
			StagingLeaves, map[int]string{1: LeftNotReady, 2: LeftLayerBelow, 3: LeftOwnFailure}, nil},
		{"no_proven_cause_splits_the_others", group, GroupResult{Push: push, Cause: Cause{Complete: true, Targets: []CauseTarget{{Label: "//a:test", Members: []int{3, 4}}}}, NotReady: notReady(group, 1)},
			StagingSplits, gone, [][]int{{3}, {4, 5}}},
		{"the_others_that_cannot_split_go_to_the_next_group", group, GroupResult{Push: push, Cause: Cause{Complete: true, Targets: []CauseTarget{{Label: "//a:test", Members: []int{3, 4, 5}}}}, NotReady: notReady(group, 1, 3, 4)},
			StagingNotReady, map[int]string{1: LeftNotReady, 2: LeftLayerBelow, 3: LeftNotReady, 4: LeftNotReady}, nil},
		{"no_result_the_others_go_to_the_next_group", group, GroupResult{Push: push, NoResult: true, RunAgain: []string{BuildServiceWork}, NotReady: notReady(group, 1)},
			StagingNotReady, gone, nil},
		{"every_member_gone_is_no_pass", group, GroupResult{Push: push, Passed: true, NotReady: notReady(group, 1, 3, 4, 5)},
			StagingNotReady, map[int]string{1: LeftNotReady, 2: LeftLayerBelow, 3: LeftNotReady, 4: LeftNotReady, 5: LeftNotReady}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := DecideGroupOutcome(tc.s, tc.result)
			if o.Verdict != tc.verdict || len(o.Left) != len(tc.left) || !maps.Equal(reasons(o.Left), tc.left) ||
				!slices.EqualFunc(o.Halves, tc.halves, slices.Equal[[]int]) || len(o.RunAgain) != 0 {
				t.Fatalf("outcome %+v; want %s, departures %v and halves %v", o, tc.verdict, tc.left, tc.halves)
			}
		})
	}
}

// R5: a failed first run whose result plans a second run (GroupResult.SecondRun) runs it at the
// same commit before the bot judges a cause, also when a member is not ready at the run's end:
// that member leaves at the second run's end. A run with no plan is judged, and a failure of the
// build service itself runs the whole group again as before.
func TestMergeBotDecidesASecondRunOfTheFailedTestsFirst(t *testing.T) {
	t.Parallel()
	group := outcomeStaging(Member{Number: 1, Head: "h1"}, Member{Number: 2, Head: "h2", Lower: 1}, Member{Number: 3, Head: "h3"})
	push := StagingPush{N: 1, Run: 84}
	proven := Cause{Complete: true, Targets: []CauseTarget{{Label: "//a:test", Status: "FAILED", Members: []int{1}}}}
	named, full := SecondRunPlan{Named: []string{"//a:test"}}, SecondRunPlan{Full: true}
	for _, tc := range []struct {
		name        string
		r           GroupResult
		wantSecond  SecondRunPlan
		wantVerdict StagingVerdict
	}{
		{"named_plan_runs_the_second_run", GroupResult{Push: push, Cause: proven, SecondRun: named}, named, ""},
		{"full_plan_runs_the_second_run", GroupResult{Push: push, Cause: proven, SecondRun: full}, full, ""},
		{"no_plan_is_judged", GroupResult{Push: push, Cause: proven}, SecondRunPlan{}, StagingLeaves},
		{"not_ready_member_keeps_the_second_run", GroupResult{Push: push, Cause: proven, SecondRun: named,
			NotReady: []StagingLeft{{Number: 3, Head: "h3", Reason: LeftNotReady}}}, named, ""},
		{"no_member_left_ends_not_ready", GroupResult{Push: push, Cause: proven, SecondRun: named, NotReady: []StagingLeft{{Number: 1, Head: "h1", Reason: LeftNotReady},
			{Number: 2, Head: "h2", Reason: LeftNotReady}, {Number: 3, Head: "h3", Reason: LeftNotReady}}}, SecondRunPlan{}, StagingNotReady},
		{"stalled_run_ends_stalled", GroupResult{Push: push, Cause: proven, SecondRun: named, Stalled: "the base stayed unread"}, SecondRunPlan{}, StagingStalled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := DecideGroupOutcome(group, tc.r)
			if !slices.Equal(o.SecondRun.Named, tc.wantSecond.Named) || o.SecondRun.Full != tc.wantSecond.Full || o.Verdict != tc.wantVerdict {
				t.Fatalf("outcome %+v; want second run %+v and verdict %q", o, tc.wantSecond, tc.wantVerdict)
			}
			if tc.wantSecond.Due() && (len(o.Left) != 0 || len(o.Halves) != 0 || len(o.RunAgain) != 0) {
				t.Fatalf("outcome %+v; want no departure, split or run again before the second run", o)
			}
		})
	}
	t.Run("build_service_failure_runs_the_group_again", func(t *testing.T) {
		o := DecideGroupOutcome(group, GroupResult{Push: push, Cause: Cause{Complete: true, NoResult: []string{"part-2"}},
			RunAgain: []string{BuildServiceWork}, RunAgainNamed: []int{}})
		if o.SecondRun.Due() || o.Verdict != "" || len(o.RunAgain) == 0 {
			t.Fatalf("outcome %+v; want the whole group to run again, with no second run", o)
		}
	})
}

// R5: a failed first run plans its failed and blocked targets, less each failure that the group's
// base already has (Cause.Omitted), once more at the same commit. It plans the full list when a
// list cannot stand for the run: the result does not list all its failed targets or tests with
// missing output, a test outside the list has missing output, or the list is too long for a Job's
// command. A cause that runs the group again, or a list with only the base's failures, plans none.
func TestMergeBotPlansTheSecondRun(t *testing.T) {
	t.Parallel()
	jobs := func(failed, blocked []string) RunFailures {
		return RunFailures{Jobs: []FailedJob{{Name: "part-1", Failed: failed}, {Name: "part-2", Blocked: blocked}}}
	}
	base := Cause{Complete: true, Omitted: []OmittedTarget{{Job: "part-1", Label: "//b:test"}}}
	fits := BuildSettings{}.namedListFits
	var long []string
	for fits(long) {
		for range 100 {
			i := uint64(len(long))
			long = append(long, fmt.Sprintf("//p%016x:t_%016x_test", i*0x9e3779b97f4a7c15, i*0xbf58476d1ce4e5b9))
		}
	}
	for _, tc := range []struct {
		name  string
		read  BuildRead
		cause Cause
		want  SecondRunPlan
	}{
		{"failed_tests_less_the_base_failures", BuildRead{Failures: jobs([]string{"//b:test", "//a:test", "//a:test"}, nil)}, base,
			SecondRunPlan{Named: []string{"//a:test"}}},
		{"blocked_targets_run_too", BuildRead{Failures: jobs([]string{"//a:test"}, []string{"//c:test"})}, base,
			SecondRunPlan{Named: []string{"//a:test", "//c:test"}}},
		{"unknown_cause_plans_the_failed_tests", BuildRead{Failures: jobs([]string{"//c:test"}, nil)}, Cause{Unknown: "the run has no failed-target file"},
			SecondRunPlan{Named: []string{"//c:test"}}},
		{"base_failure_alone_plans_none", BuildRead{Failures: jobs([]string{"//b:test"}, nil)}, base, SecondRunPlan{}},
		{"cause_that_runs_again_plans_none", BuildRead{Failures: jobs([]string{"//a:test"}, nil)}, Cause{Complete: true, NoResult: []string{"part-2"}},
			SecondRunPlan{}},
		{"unlisted_result_plans_the_full_list", BuildRead{Failures: jobs([]string{"//a:test"}, nil), Unlisted: true}, base, SecondRunPlan{Full: true}},
		{"missing_output_in_the_list_stays_named", BuildRead{Failures: jobs([]string{"//a:test"}, nil), MissingTestOutputs: []string{"//a:test"}}, base,
			SecondRunPlan{Named: []string{"//a:test"}}},
		{"missing_output_outside_the_list_plans_the_full_list", BuildRead{Failures: jobs([]string{"//a:test"}, nil), MissingTestOutputs: []string{"//c:test"}},
			base, SecondRunPlan{Full: true}},
		{"missing_output_of_a_base_failure_plans_the_full_list", BuildRead{Failures: jobs([]string{"//a:test", "//b:test"}, nil),
			MissingTestOutputs: []string{"//b:test"}}, base, SecondRunPlan{Full: true}},
		{"missing_output_beside_only_base_failures_plans_the_full_list", BuildRead{Failures: jobs([]string{"//b:test"}, nil),
			MissingTestOutputs: []string{"//c:test"}}, base, SecondRunPlan{Full: true}},
		{"list_too_long_for_the_command_plans_the_full_list", BuildRead{Failures: jobs(long, nil)}, base, SecondRunPlan{Full: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := secondRunPlan(tc.read, tc.cause, fits); !slices.Equal(got.Named, tc.want.Named) || got.Full != tc.want.Full {
				t.Fatalf("plan %+v; want %+v", got, tc.want)
			}
		})
	}
}
