package mergebot

import (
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
	t.Run("member_not_ready_leaves_and_the_others_merge", func(t *testing.T) {
		notReady := []StagingLeft{{Repo: group.Repo, Staging: group.ID, Number: 1, Head: "h1", Reason: LeftNotReady, Run: 83, Test: "draft"}}
		o := DecideGroupOutcome(group, GroupResult{Push: push, Passed: true, NotReady: notReady})
		if o.Verdict != StagingPassed || !slices.Equal(leftNumbers(o.Left), []int{1, 2}) || o.Left[0].Reason != LeftNotReady || o.Left[1].Reason != LeftLayerBelow {
			t.Fatalf("passed run with #1 not ready at its end: outcome %+v; want a pass with #1 gone, the layer above it with it", o)
		}
	})
	t.Run("third_end_with_no_result_ends_the_group", func(t *testing.T) {
		for _, r := range []GroupResult{
			{Push: push, NoResult: true, RunAgain: []string{BuildServiceWork}, RunAgainNamed: []int{}},
			{Push: push, Cause: Cause{Complete: true, Cancelled: true, Targets: []CauseTarget{{Label: "//outside:test"}}}, RunAgain: []string{BuildServiceWork}, RunAgainNamed: []int{}},
		} {
			for _, count := range []int{CancelLimit - 1, CancelLimit} {
				s := group
				s.Cancels = map[string]int{BuildServiceWork: count}
				o := DecideGroupOutcome(s, r)
				if count < CancelLimit {
					if o.Verdict != "" || !slices.Equal(o.RunAgain, []string{BuildServiceWork}) {
						t.Fatalf("end %d with no result (%+v): outcome %+v; want the same commit to run again", count, r, o)
					}
					continue
				}
				if o.Verdict != StagingCancelledThrice || !slices.Equal(leftNumbers(o.Left), []int{1, 2, 3}) || len(o.RunAgain) != 0 {
					t.Fatalf("end %d with no result (%+v): outcome %+v; want the group to end with every member gone", count, r, o)
				}
				for _, l := range o.Left {
					if l.Reason != LeftCancelledThrice || l.Run != 83 || l.Test != BuildServiceWork || l.Named == nil {
						t.Fatalf("departure %+v; want cancelled_three_times at run 83 for %s, naming no pull request", l, BuildServiceWork)
					}
				}
			}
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
