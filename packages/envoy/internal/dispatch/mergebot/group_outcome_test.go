package mergebot

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"path/filepath"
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

type identifierUse struct{ function, at string }

func packageIdentifierUses(t *testing.T) map[string][]identifierUse {
	t.Helper()
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	files := token.NewFileSet()
	uses := map[string][]identifierUse{}
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, err := parser.ParseFile(files, name, nil, 0)
		if err != nil {
			t.Fatal(err)
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			ast.Inspect(fn.Body, func(n ast.Node) bool {
				if id, ok := n.(*ast.Ident); ok {
					uses[id.Name] = append(uses[id.Name], identifierUse{fn.Name.Name, files.Position(id.Pos()).String()})
				}
				return true
			})
		}
	}
	if len(uses["DecideGroupOutcome"]) == 0 {
		t.Fatalf("read %d files and no use of DecideGroupOutcome; want the package's own code", len(names))
	}
	return uses
}

func TestMergeBotEndsAStalledOrThriceCancelledOrNotReadyRunOnlyAsDecideGroupOutcomeDecides(t *testing.T) {
	t.Parallel()
	uses := packageIdentifierUses(t)
	for _, tc := range []struct {
		name  string
		owner map[string]string
	}{
		{"stall", map[string]string{"StagingStalled": "DecideGroupOutcome", "EndStalledStaging": "applyGroupOutcome"}},
		{"third_cancel", map[string]string{"StagingCancelledThrice": "DecideGroupOutcome", "LeftCancelledThrice": "DecideGroupOutcome",
			"CancelLimit": "DecideGroupOutcome", "ObserveCancels": "applyGroupOutcome"}},
		{"not_ready", map[string]string{"StagingNotReady": "DecideGroupOutcome"}},
		{"second_run", map[string]string{"PushSecondRun": "applyGroupOutcome"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for name, owner := range tc.owner {
				var owned bool
				var outside []string
				for _, use := range uses[name] {
					switch use.function {
					case owner:
						owned = true
					case "DecideGroupOutcome", "applyGroupOutcome":
					default:
						outside = append(outside, use.function+" at "+use.at)
					}
				}
				if !owned || len(outside) != 0 {
					t.Errorf("%s: used in %s %t, and outside DecideGroupOutcome and applyGroupOutcome in %v; want it in %s and in neither other function",
						name, owner, owned, outside, owner)
				}
			}
		})
	}
}

// R5: a failed run of a tester that can run named tests (the build service) runs its failed
// tests once more at the same commit before the bot judges a cause, less each failure that the
// group's base already has (Cause.Omitted). The second run's failures are judged, and a failure
// of the build service itself runs the whole group again as before. A member not ready at the
// run's end does not take the second run from the others: it leaves at the second run's end. The
// second run is a full run when a list of targets cannot stand for it: the failure list is
// incomplete, a test outside the list has missing output, or the list is too long for the Job's
// command.
func TestMergeBotDecidesASecondRunOfTheFailedTestsFirst(t *testing.T) {
	t.Parallel()
	group := outcomeStaging(Member{Number: 1, Head: "h1"}, Member{Number: 2, Head: "h2", Lower: 1}, Member{Number: 3, Head: "h3"})
	push := StagingPush{N: 1, Run: 84}
	proven := Cause{Complete: true, Targets: []CauseTarget{{Label: "//a:test", Status: "FAILED", Members: []int{1}}},
		Omitted: []OmittedTarget{{Job: "part-1", Label: "//b:test"}}}
	var long []string
	for i := 0; len(namedTargetsValue(long)) <= maxNamedTargetsBytes; i++ {
		long = append(long, fmt.Sprintf("//packages/p%05d/a/long/package/path:target_number_%05d_test", i, i))
	}
	for _, tc := range []struct {
		name        string
		r           GroupResult
		wantSecond  []string
		wantFull    bool
		wantVerdict StagingVerdict
	}{
		{"first_run_runs_failed_tests_again", GroupResult{Push: push, Cause: proven, Failed: []string{"//b:test", "//a:test", "//a:test"}},
			[]string{"//a:test"}, false, ""},
		{"second_run_is_judged", GroupResult{Push: StagingPush{N: 2, Run: 85, Named: []string{"//a:test"}, NamedOf: 1}, Cause: proven, Failed: []string{"//a:test"}, SecondRun: true},
			nil, false, StagingLeaves},
		{"unknown_cause_runs_again_first", GroupResult{Push: push, Cause: Cause{Unknown: "the run has no failed-target file"}, Failed: []string{"//c:test"}},
			[]string{"//c:test"}, false, ""},
		{"base_failure_alone_is_judged", GroupResult{Push: push, Cause: Cause{Complete: true, Omitted: []OmittedTarget{{Job: "part-1", Label: "//b:test"}}}, Failed: []string{"//b:test"}},
			nil, false, StagingLands},
		{"not_ready_member_keeps_the_second_run", GroupResult{Push: push, Cause: proven, Failed: []string{"//a:test"},
			NotReady: []StagingLeft{{Number: 3, Head: "h3", Reason: LeftNotReady}}}, []string{"//a:test"}, false, ""},
		{"missing_output_outside_the_list_runs_a_full_second_run", GroupResult{Push: push, Cause: proven, Failed: []string{"//a:test"},
			MissingOutput: []string{"//c:test"}}, nil, true, ""},
		{"incomplete_list_runs_a_full_second_run", GroupResult{Push: push, Cause: proven, Failed: []string{"//a:test"}, TargetsUnlisted: true},
			nil, true, ""},
		{"list_too_long_for_the_command_runs_a_full_second_run", GroupResult{Push: push, Cause: proven, Failed: long},
			nil, true, ""},
		{"full_second_run_is_judged", GroupResult{Push: StagingPush{N: 2, Run: 85, NamedOf: 1}, Cause: proven, Failed: []string{"//a:test"},
			MissingOutput: []string{"//c:test"}, SecondRun: true}, nil, false, StagingLeaves},
		{"github_result_has_no_second_run", GroupResult{Push: push, Cause: proven},
			nil, false, StagingLeaves},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := DecideGroupOutcome(group, tc.r)
			if !slices.Equal(o.SecondRun, tc.wantSecond) || o.FullSecondRun != tc.wantFull || o.Verdict != tc.wantVerdict {
				t.Fatalf("outcome %+v; want second run %v, full %t and verdict %q", o, tc.wantSecond, tc.wantFull, tc.wantVerdict)
			}
			if (len(tc.wantSecond) > 0 || tc.wantFull) && (len(o.Left) != 0 || len(o.Halves) != 0 || len(o.RunAgain) != 0) {
				t.Fatalf("outcome %+v; want no departure, split or run again before the second run", o)
			}
		})
	}
	t.Run("build_service_failure_runs_the_group_again", func(t *testing.T) {
		o := DecideGroupOutcome(group, GroupResult{Push: push, Cause: Cause{Complete: true, NoResult: []string{"part-2"}}, Failed: []string{"//a:test"},
			RunAgain: []string{BuildServiceWork}, RunAgainNamed: []int{}})
		if len(o.SecondRun) != 0 || o.Verdict != "" || len(o.RunAgain) == 0 {
			t.Fatalf("outcome %+v; want the whole group to run again, with no second run of named tests", o)
		}
	})
}
