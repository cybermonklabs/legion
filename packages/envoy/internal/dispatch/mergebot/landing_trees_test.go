package mergebot_test

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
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

// After a merge that gave another tree, each later merge is still compared with its staging commit
// (plan task t-landing-wait (5)): the bot and GitHub merged on the chain that the staging tested. So a
// later merge that differs is told too, and a last one that brings the tested tree back is not, also
// where its own change differs from the tested one.
func TestALandingComparesEachMergeWithItsStagingCommitAfterADifference(t *testing.T) {
	w := newTreeLanding(t, "tested-1", "tested-2", "tree")
	w.builder.changeTree = "own-change"
	w.landSteps(t, w.g, 3)
	w.step(t)
	var told []int
	for _, n := range w.told {
		told = append(told, n.Number)
	}
	errs := logLines(w.logs.String(), "level=ERROR", untestedTreeLine)
	second := logLines(w.logs.String(), "level=ERROR", untestedTreeLine, "member=2", "tree=partial-2", "tested=tested-2")
	if len(errs) != 2 || len(second) != 1 || !slices.Equal(told, []int{1, 2}) || !landed(t, w.stagingRig) {
		t.Fatalf("landed=%t, %d errors (%d of #2 against its staging commit), told %v; want one of each for #1 and #2 and none for #3:\n%s",
			landed(t, w.stagingRig), len(errs), len(second), told, w.logs.String())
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

// While GitHub does not answer one staging commit, the later merges are still compared with theirs:
// a merge that the bot could not compare yet changes nothing for them.
func TestALandingComparesTheMergesAfterOneThatItCannotCompareWithTheirStagingCommits(t *testing.T) {
	w := newTreeLanding(t, "tested-1", "tree")
	delete(w.g.commits, "member-commit-1")
	w.builder.changeTree = "own-change"
	w.landSteps(t, w.g, 2)
	for range 2 {
		w.stepAfter(t, mergebot.MergeCallWait)
	}
	if got := logLines(w.logs.String(), untestedTreeLine); len(got) != 0 || !landed(t, w.stagingRig) {
		t.Fatalf("landed=%t, %d errors; want none, since #2 gave its tested tree:\n%s", landed(t, w.stagingRig), len(got), w.logs.String())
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

// GitHub can merge the lower layer of a stack and refuse the rest. That layer is a merge of the bot, so
// it is compared and told once, also where the rest merges later and a second row holds both layers. A
// layer that merged on a main that moved is a merge of the bot too, compared with its own change on
// that main.
func TestAStacksPartThatMergedAloneIsComparedOnce(t *testing.T) {
	for _, row := range []struct {
		name, tested string
		differs      int
		onPost       func(*landingGitHub)
		afterCall    func(*landingGitHub)
		changeOn     func(base string) string
	}{
		{"and the rest stays open", "tested-2", 1, nil, nil, nil},
		{"and the rest merges later", "tested-2", 1, nil, func(g *landingGitHub) {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.apply(3)
		}, nil},
		{"on a main that moved before it", "partial-2", 0, func(g *landingGitHub) {
			g.onPost = func(post githubapp.CheckRunPost) {
				if post.HeadSHA == "head-2" && post.Conclusion == "success" {
					g.commitN++
					sha := fmt.Sprintf("outside-%d", g.commitN)
					g.commits[sha] = mergebot.Commit{Tree: "outside", Parents: []string{g.main}}
					g.main = sha
				}
			}
		}, nil, func(base string) string {
			if strings.HasPrefix(base, "outside-") {
				return "partial-2"
			}
			return ""
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			r := newStagingRig(t)
			r.builder.memberCommits = true
			r, g := finishLandingRig(t, r, 3, 2, 3)
			g.commits["member-commit-1"] = mergebot.Commit{Tree: "partial-1", Parents: []string{"base"}}
			g.commits["member-commit-2"] = mergebot.Commit{Tree: "tested-2", Parents: []string{"base"}}
			g.autoMerge[2] = true
			w := waitingLandingOn(t, r, g)
			w.b.Writes = refusedStackAnswer{g}
			holdNewStagings(w.stagingRig)
			w.builder.changeOn = row.changeOn
			if row.onPost != nil {
				row.onPost(g)
			}
			w.landSteps(t, g, 2)
			if !slices.Contains(g.merges(), "merge-async #3 head-3") || !g.pulls[2].merged || g.pulls[3].merged {
				t.Fatalf("setup: GitHub did not merge #2 alone: %v\n%s", g.calls, w.logs.String())
			}
			if row.afterCall != nil {
				row.afterCall(g)
			}
			w.landSteps(t, g, 2)
			for range 4 {
				w.stepAfter(t, mergebot.MergeCallWait)
			}
			got := logLines(w.logs.String(), "level=ERROR", untestedTreeLine)
			if len(got) != row.differs || len(w.told) != row.differs || row.differs == 1 && (w.told[0].Number != 2 || w.told[0].Tree != "partial-2" || w.told[0].TestedTree != "tested-2") {
				t.Fatalf("told=%+v and %d errors, want %d of each, of #2:\n%s", w.told, len(got), row.differs, w.logs.String())
			}
			rows, err := w.s.Merges(t.Context(), stagingRepo, w.staging)
			tested := ""
			for _, a := range rows {
				for _, layer := range a.Layers {
					if layer.Number == 2 && layer.TestedTree != "" {
						tested = layer.TestedTree
					}
				}
			}
			if err != nil || tested != row.tested {
				t.Fatalf("#2 was compared with %q (%v), want %q: rows=%+v\n%s", tested, err, row.tested, rows, w.logs.String())
			}
		})
	}
}

// GitHub can merge a pull request after it gave no answer to the merge call, while the bot posts
// failure on its head. That merge is the bot's, so it is compared with the tested tree, also where the
// landing ends before it counts the merge again.
func TestAMergeThatGitHubMadeWhileTheBotPostedItsFailureIsCompared(t *testing.T) {
	w := newTreeLanding(t, "tested-1", "tree")
	mergeWhileTheBotPostsFailure(t, w)
	holdNewStagings(w.stagingRig)
	w.b.Modes[stagingRepo] = mergebot.ModeStage
	for range 3 {
		w.stepAfter(t, mergebot.MergeCallWait)
	}
	if w.open(t) {
		t.Fatalf("setup: the landing did not end in stage mode: calls=%v\n%s", w.g.calls, w.logs.String())
	}
	got := logLines(w.logs.String(), "level=ERROR", untestedTreeLine, "member=1", "tree=partial-1", "tested=tested-1")
	if len(got) != 1 || len(logLines(w.logs.String(), untestedTreeLine)) != 1 {
		t.Fatalf("%d errors name #1 and both trees, want 1 and no other:\n%s", len(got), w.logs.String())
	}
}

func mergeWhileTheBotPostsFailure(t *testing.T, w *waitingLanding) {
	t.Helper()
	reads := 0
	w.g.onPullRead = func(number int) {
		if number != 1 || w.g.pulls[1].merged || !slices.Contains(w.g.calls, "merge #1 head-1") {
			return
		}
		if reads++; reads == 2 {
			sha := w.g.apply(1)
			c := w.g.commits[sha]
			c.Message += "\n\n" + w.g.messages[len(w.g.messages)-1]
			w.g.commits[sha] = c
		}
	}
	w.g.fail[1] = true
	w.step(t)
	rows, err := w.s.Merges(t.Context(), stagingRepo, w.staging)
	if err != nil || len(rows) != 1 || rows[0].Action != mergebot.MergeFailurePosted || rows[0].Layers[0].Commit == "" {
		t.Fatalf("setup: GitHub did not merge #1 while the bot posted its failure: rows=%+v (%v) calls=%v\n%s", rows, err, w.g.calls, w.logs.String())
	}
}

// Two rows of the journal can hold one merge: the row of a call whose failure the bot posted while
// GitHub merged, and the row that then counts that merge. The merge is compared and told once, also
// where the later row was compared first, since GitHub answered the earlier row's read of the staging
// commit only later. The earlier row then takes the tested tree of the later one, so no stage step
// compares that staging again.
func TestAMergeThatTwoRowsHoldIsToldOnce(t *testing.T) {
	w := newTreeLanding(t, "tested-1", "tree")
	mergeWhileTheBotPostsFailure(t, w)
	tested := w.g.commits["member-commit-1"]
	delete(w.g.commits, "member-commit-1")
	w.step(t)
	reads := 0
	w.g.onCommitRead = func(sha string) {
		if sha == "member-commit-1" {
			if reads++; reads == 2 {
				w.g.commits[sha] = tested
			}
		}
	}
	w.now = w.now.Add(mergebot.MergeCallWait)
	w.landSteps(t, w.g, 1)
	w.g.onCommitRead = nil
	rows, err := w.s.Merges(t.Context(), stagingRepo, w.staging)
	of1 := func() []string { return logLines(w.logs.String(), "level=ERROR", untestedTreeLine, "member=1") }
	if err != nil || len(rows) < 2 || rows[0].Layers[0].TestedTree != "" || rows[1].Layers[0].TestedTree != "tested-1" || len(of1()) != 1 {
		t.Fatalf("setup: want #1's later row compared and the earlier one not: rows=%+v (%v)\n%s", rows, err, w.logs.String())
	}
	w.g.commits["member-commit-1"] = tested
	for range 3 {
		w.stepAfter(t, mergebot.MergeCallWait)
	}
	if got := of1(); len(got) != 1 {
		t.Fatalf("%d errors name #1, want 1:\n%s", len(got), w.logs.String())
	}
	told := 0
	for _, n := range w.told {
		if n.Number == 1 {
			told++
		}
	}
	if told != 1 {
		t.Fatalf("#1's issue was told %d times, want once: %+v", told, w.told)
	}
	rows, err = w.s.Merges(t.Context(), stagingRepo, w.staging)
	if err != nil || len(rows) < 2 || rows[0].Layers[0].TestedTree != "tested-1" || rows[1].Layers[0].TestedTree != "tested-1" {
		t.Fatalf("want #1's tested tree on both rows that hold its merge: rows=%+v (%v)\n%s", rows, err, w.logs.String())
	}
	if owed, err := w.s.UncomparedStagings(t.Context(), stagingRepo); err != nil || slices.Contains(owed, w.staging) {
		t.Fatalf("staging %s is still owed a comparison: %v (%v)", w.staging, owed, err)
	}
}

// slowReads cannot read a staging commit until it is ready, and ends the step's time at its first
// read that fails.
type slowReads struct {
	*landingGitHub
	ready  map[string]bool
	tries  []string
	failed int
	end    func()
}

func (r *slowReads) Commit(ctx context.Context, repo, sha string) (mergebot.Commit, error) {
	if !strings.HasPrefix(sha, "member-commit-") {
		return r.landingGitHub.Commit(ctx, repo, sha)
	}
	r.tries = append(r.tries, sha)
	if r.ready[sha] {
		return r.landingGitHub.Commit(ctx, repo, sha)
	}
	if r.failed++; r.failed == 1 {
		r.end()
	}
	return mergebot.Commit{}, context.DeadlineExceeded
}

// Comparisons that take all the time of a step come after the others in the next one.
func TestTheBotComparesFirstWhatItDidNotTryLastTime(t *testing.T) {
	w := newTreeLanding(t, "partial-1", "partial-2", "partial-3", "tree")
	kept := w.b.Stagings.(landingStore)
	w.b.Stagings = &unrecordedTrees{landingStore: kept, fails: 1000}
	w.landSteps(t, w.g, 4)
	w.step(t)
	if !landed(t, w.stagingRig) {
		t.Fatalf("setup: the landing did not end: %v\n%s", w.g.calls, w.logs.String())
	}
	w.b.Stagings = kept
	reads := &slowReads{landingGitHub: w.g, ready: map[string]bool{"member-commit-1": true, "member-commit-3": true}}
	w.b.StagingGitHub = reads
	holdNewStagings(w.stagingRig)
	var steps [][]string
	for range 2 {
		ctx, cancel := context.WithCancel(t.Context())
		reads.end, reads.tries = cancel, nil
		w.now = w.now.Add(mergebot.MergeCallWait)
		w.evaluate(t, w.b)
		mergebot.StagingStepForTest(ctx, w.b, stagingRepo)
		cancel()
		steps = append(steps, reads.tries)
	}
	first, order := steps[0], []string{"member-commit-1", "member-commit-2", "member-commit-3"}
	var want []string
	for _, again := range []bool{false, true} {
		for _, sha := range order {
			if slices.Contains(first, sha) == again && !(again && reads.ready[sha]) {
				want = append(want, sha)
			}
		}
	}
	if len(first) == 0 || len(first) == len(order) || reads.ready[first[len(first)-1]] || !slices.Equal(steps[1], want) {
		t.Fatalf("the steps read the staging commits %v, want the first step to end at a failed read with a commit untried, and the second to read %v\n%s", steps, want, w.logs.String())
	}
	rows, err := w.s.Merges(t.Context(), stagingRepo, w.staging)
	if err != nil || len(rows) != 4 || rows[2].Layers[0].TestedTree != "partial-3" {
		t.Fatalf("the merges = %+v (%v), want #3 compared\n%s", rows, err, w.logs.String())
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
	g.commits["member-commit-1"] = mergebot.Commit{Tree: "partial-1", Parents: []string{"base"}}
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
