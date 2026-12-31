package mergebot_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

const untestedTreeLine = "a merge gave an untested tree"

func newTreeLanding(t *testing.T, testedTrees ...string) *waitingLanding {
	t.Helper()
	r := newStagingRig(t)
	r.builder.memberCommits = true
	r, g := finishLandingRig(t, r, len(testedTrees))
	for i, tree := range testedTrees {
		g.commits[fmt.Sprintf("member-commit-%d", i+1)] = mergebot.Commit{Tree: tree, Parents: []string{"base"}}
	}
	return waitingLandingOn(t, r, g)
}

// A merge that gives the default branch another tree than its staging tested stops nothing: the bot
// logs one error for the first such merge, and tells that pull request's issue once.
func TestALandingGoesOnWhereAMergeGivesATreeThatNoStagingTested(t *testing.T) {
	w := newTreeLanding(t, "partial-1", "tested-2", "tree")
	w.landSteps(t, w.g, 2)
	mergebot.RestartForTest(w.b)
	w.landSteps(t, w.g, 2)
	if got := w.g.merges(); !slices.Equal(got, []string{"merge #1 head-1", "merge #2 head-2", "merge #3 head-3"}) || !landed(t, w.stagingRig) {
		t.Fatalf("the difference stopped the landing: %v\n%s", got, w.logs.String())
	}
	if got := logLines(w.logs.String(), "level=ERROR", untestedTreeLine, "member=2", "tree=partial-2", "tested=tested-2"); len(got) != 1 || len(logLines(w.logs.String(), untestedTreeLine)) != 1 {
		t.Fatalf("want one error that names #2 and both trees:\n%s", w.logs.String())
	}
	w.step(t)
	if len(w.told) != 1 || w.told[0].Number != 2 || w.told[0].Head != "head-2" || w.told[0].Tree != "partial-2" || w.told[0].TestedTree != "tested-2" || w.told[0].Commit != w.g.pulls[2].mergeCommit {
		t.Fatalf("the issues were told %+v, want one notice, of #2, with its commit and both trees", w.told)
	}
}

// After a merge that gave another tree, each later one is compared by its own change on its own parent.
// So a second change that nobody tested is told too, and a tree that only holds the first one is not.
func TestALandingReportsEachMergeWhoseOwnChangeNoStagingTested(t *testing.T) {
	w := newTreeLanding(t, "tested-1", "tested-2", "tree")
	w.builder.changeTree = "tested-change"
	w.landSteps(t, w.g, 3)
	w.step(t)
	var told []int
	for _, n := range w.told {
		told = append(told, n.Number)
	}
	if got := logLines(w.logs.String(), "level=ERROR", untestedTreeLine); len(got) != 3 || !slices.Equal(told, []int{1, 2, 3}) || !landed(t, w.stagingRig) {
		t.Fatalf("landed=%t, %d errors, told %v; want one of each for #1, #2 and #3:\n%s", landed(t, w.stagingRig), len(got), told, w.logs.String())
	}
}

type unrecordedTrees struct {
	landingStore
	fails int
}

func (s *unrecordedTrees) RecordTestedTrees(ctx context.Context, id int64, layers []mergebot.MergeLayer) error {
	if s.fails > 0 {
		s.fails--
		return errors.New("the bot stops before it records the tested tree")
	}
	return s.landingStore.RecordTestedTrees(ctx, id, layers)
}

// The bot logs a difference before it records that it compared the merge. A bot that stops between the
// two logs it again after its restart, so the page is never lost.
func TestALandingLogsADifferenceThatItCouldNotRecord(t *testing.T) {
	w := newTreeLanding(t, "tested-1", "tree")
	w.b.Stagings = &unrecordedTrees{landingStore: w.b.Stagings.(landingStore), fails: 1}
	w.landSteps(t, w.g, 1)
	w.step(t)
	logged := func() int { return len(logLines(w.logs.String(), "level=ERROR", untestedTreeLine, "member=1")) }
	if logged() != 1 {
		t.Fatalf("the bot logged the difference %d times before its record failed, want once:\n%s", logged(), w.logs.String())
	}
	mergebot.RestartForTest(w.b)
	w.stepAfter(t, mergebot.MergeCallWait)
	w.stepAfter(t, mergebot.MergeCallWait)
	if logged() != 2 {
		t.Fatalf("after its restart the bot logged the difference %d times in all, want 2:\n%s", logged(), w.logs.String())
	}
}

func TestALandingWhoseMergesGiveTheTestedTreesSaysNothing(t *testing.T) {
	w := newTreeLanding(t, "partial-1", "tree")
	w.landSteps(t, w.g, 2)
	w.step(t)
	if !landed(t, w.stagingRig) || len(w.told) != 0 || len(logLines(w.logs.String(), untestedTreeLine)) != 0 {
		t.Fatalf("landed=%t told=%+v\n%s", landed(t, w.stagingRig), w.told, w.logs.String())
	}
}

// A staging commit that GitHub does not answer holds no merge. The bot compares it once it is read.
func TestALandingComparesATreeOnceGitHubAnswersIt(t *testing.T) {
	w := newTreeLanding(t, "tested-1", "partial-2", "tree")
	tested := w.g.commits["member-commit-1"]
	delete(w.g.commits, "member-commit-1")
	w.landSteps(t, w.g, 2)
	if got := w.g.merges(); len(got) != 2 || len(logLines(w.logs.String(), untestedTreeLine)) != 0 {
		t.Fatalf("setup: merges=%v\n%s", got, w.logs.String())
	}
	w.g.commits["member-commit-1"] = tested
	w.now = w.now.Add(mergebot.MergeCallWait)
	w.landSteps(t, w.g, 1)
	if got := logLines(w.logs.String(), "level=ERROR", untestedTreeLine, "member=1"); len(got) != 1 || !landed(t, w.stagingRig) {
		t.Fatalf("landed=%t, %d errors name #1, want 1:\n%s", landed(t, w.stagingRig), len(got), w.logs.String())
	}
}

// While GitHub does not answer one staging commit, the bot does not know whether that merge differed.
// So it compares each later one by its own change. A last merge that brings the tested tree back can
// still hold a change that nobody tested, and it is told.
func TestALandingComparesTheChangeOfAMergeAfterOneThatItCannotCompare(t *testing.T) {
	w := newTreeLanding(t, "tested-1", "tree")
	delete(w.g.commits, "member-commit-1")
	w.builder.changeTree = "own-change"
	w.landSteps(t, w.g, 2)
	for range 2 {
		w.stepAfter(t, mergebot.MergeCallWait)
	}
	got := logLines(w.logs.String(), "level=ERROR", untestedTreeLine, "member=2", "tree=tree", "tested=own-change")
	if len(got) != 1 || len(logLines(w.logs.String(), untestedTreeLine)) != 1 {
		t.Fatalf("%d errors name #2, want 1 and no other:\n%s", len(got), w.logs.String())
	}
}

// A comparison that fails holds no landing open. The bot makes it once GitHub answers, also after the
// landing ended.
func TestALandingThatEndedIsStillComparedWithItsTestedTrees(t *testing.T) {
	w := newTreeLanding(t, "tested-1", "tree")
	tested := w.g.commits["member-commit-1"]
	delete(w.g.commits, "member-commit-1")
	w.landSteps(t, w.g, 2)
	if got := w.g.merges(); len(got) != 2 || !landed(t, w.stagingRig) || len(logLines(w.logs.String(), untestedTreeLine)) != 0 {
		t.Fatalf("the merge that is not compared held the landing: merges=%v landed=%t\n%s", got, landed(t, w.stagingRig), w.logs.String())
	}
	w.g.commits["member-commit-1"] = tested
	for range 2 {
		w.stepAfter(t, mergebot.MergeCallWait)
	}
	if got := logLines(w.logs.String(), "level=ERROR", untestedTreeLine, "member=1"); len(got) != 1 || len(w.told) != 1 || w.told[0].Number != 1 {
		t.Fatalf("told=%+v and %d errors name #1, want one of each:\n%s", w.told, len(got), w.logs.String())
	}
}

// A difference is logged and told once, also while another layer of the same stack is not compared.
func TestAStacksDifferenceIsToldOnceWhileAnotherLayerIsUnread(t *testing.T) {
	r := newStagingRig(t)
	r, g := finishLandingRig(t, r, 3, 2, 3)
	w := waitingLandingOn(t, r, g)
	w.pull(1).Draft = true
	w.builder.changeFails, w.builder.changeTree = 2, "another-tree"
	w.landSteps(t, g, 5)
	if got := g.merges(); len(got) != 1 || !landed(t, w.stagingRig) || len(departures(t, w.stagingRig, w.staging)) != 1 {
		t.Fatalf("setup: merges=%v landed=%t\n%s", got, landed(t, w.stagingRig), w.logs.String())
	}
	w.stepAfter(t, mergebot.MergeCallWait)
	w.step(t)
	if got := logLines(w.logs.String(), "level=ERROR", untestedTreeLine); len(got) != 1 || len(w.told) != 1 || w.told[0].Number != 3 {
		t.Fatalf("told=%+v and %d errors, want one of each, of #3:\n%s", w.told, len(got), w.logs.String())
	}
}

type endingReads struct {
	*landingGitHub
	last string
	end  func()
}

func (r *endingReads) Commit(ctx context.Context, repo, sha string) (mergebot.Commit, error) {
	if sha == r.last {
		r.end()
		return mergebot.Commit{}, ctx.Err()
	}
	return r.landingGitHub.Commit(ctx, repo, sha)
}

// The comparisons of one step share a bounded time. Where it ends in the middle of a stack, the layers that
// the bot compared stay recorded, so the next step goes on after them.
func TestTheBotKeepsEachComparisonThatItMadeBeforeItsTimeEnded(t *testing.T) {
	r := newStagingRig(t)
	r.builder.memberCommits = true
	r, g := finishLandingRig(t, r, 3, 1, 2)
	w := waitingLandingOn(t, r, g)
	reads := &endingReads{landingGitHub: g, last: "member-commit-2"}
	w.b.StagingGitHub = reads
	var layers []mergebot.MergeLayer
	for range 5 {
		ctx, cancel := context.WithCancel(t.Context())
		reads.end = cancel
		w.evaluate(t, w.b)
		mergebot.StagingStepForTest(ctx, w.b, stagingRepo)
		cancel()
		w.now = w.now.Add(mergebot.MergeCallWait)
		rows, err := w.s.Merges(t.Context(), stagingRepo, w.staging)
		if err != nil {
			t.Fatal(err)
		}
		if len(rows) > 0 && !rows[0].ConfirmedAt.IsZero() {
			layers = rows[0].Layers
		}
	}
	if len(layers) != 2 || layers[0].TestedTree == "" || layers[1].TestedTree != "" {
		t.Fatalf("the stack's layers = %+v; want the first one compared, and the second one not\ncalls=%v\n%s", layers, g.calls, w.logs.String())
	}
}

// One layer of a stack whose staging commit GitHub does not answer hides no difference of another.
func TestAStacksUnreadLayerHidesNoDifferenceOfAnother(t *testing.T) {
	r := newStagingRig(t)
	r.builder.memberCommits = true
	r, g := finishLandingRig(t, r, 2, 1, 2)
	w := waitingLandingOn(t, r, g)
	g.wrongTree, w.builder.changeTree = true, "tree"
	w.landSteps(t, g, 2)
	w.step(t)
	if got := logLines(w.logs.String(), "level=ERROR", untestedTreeLine, "member=2", "tree=another-tree", "tested=tree"); len(got) != 1 {
		t.Fatalf("%d errors name #2, want 1: calls=%v\n%s", len(got), g.calls, w.logs.String())
	}
}

// After a member left, the default branch never holds the tested trees. The bot then compares each
// later merge with the member's tested change on the same parent, and one before the departed member
// with its tested tree.
func TestALandingComparesTheChangeOfAMergeAfterAMemberLeft(t *testing.T) {
	for _, row := range []struct {
		name, tree string
		number     int
	}{
		{"the tested change", "partial-2", 0},
		{"another change", "another-tree", 3},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			w := newTreeLanding(t, "partial-1", "tested-2", "tree")
			w.g.refuse[2] = notMergeable
			w.landSteps(t, w.g, 2)
			w.builder.changeTree = row.tree
			w.stepAfter(t, mergebot.MergeCallWait)
			w.step(t)
			w.requireLeft(t, 2, "GitHub refused the merge of #2: ")
			w.step(t)
			parent := w.g.pulls[1].mergeCommit
			if last := w.builder.last; last.Push || last.Base != parent || len(last.Members) != 1 || last.Members[0].Number != 3 || last.Members[0].Head != "head-3" {
				t.Fatalf("the bot compared %+v, want the tested head of #3 on %s with no push", last, parent)
			}
			got := logLines(w.logs.String(), "level=ERROR", untestedTreeLine)
			if row.number == 0 {
				if len(got) != 0 || len(w.told) != 0 {
					t.Fatalf("the tested change counts as another: told=%+v\n%s", w.told, w.logs.String())
				}
				return
			}
			if len(got) != 1 || !strings.Contains(got[0], "member=3") || len(w.told) != 1 || w.told[0].Number != row.number || w.told[0].TestedTree != row.tree {
				t.Fatalf("told=%+v, want one error and one notice of #3\n%s", w.told, w.logs.String())
			}
		})
	}
}
