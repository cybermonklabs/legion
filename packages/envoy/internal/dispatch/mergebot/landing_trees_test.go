package mergebot_test

import (
	"fmt"
	"slices"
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
	if got := logLines(w.logs.String(), "level=ERROR", untestedTreeLine, "number=2", "tree=partial-2", "tested=tested-2"); len(got) != 1 || len(logLines(w.logs.String(), untestedTreeLine)) != 1 {
		t.Fatalf("want one error that names #2 and both trees:\n%s", w.logs.String())
	}
	w.step(t)
	if len(w.told) != 1 || w.told[0].Number != 2 || w.told[0].Head != "head-2" || w.told[0].Tree != "partial-2" || w.told[0].TestedTree != "tested-2" || w.told[0].Commit != w.g.pulls[2].mergeCommit {
		t.Fatalf("the issues were told %+v, want one notice, of #2, with its commit and both trees", w.told)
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
	w.landSteps(t, w.g, 1)
	if got := logLines(w.logs.String(), "level=ERROR", untestedTreeLine, "number=1"); len(got) != 1 || !landed(t, w.stagingRig) {
		t.Fatalf("landed=%t, %d errors name #1, want 1:\n%s", landed(t, w.stagingRig), len(got), w.logs.String())
	}
}
