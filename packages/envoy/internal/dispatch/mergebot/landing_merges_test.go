package mergebot_test

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
)

// A unit every layer of which merged at its tested head, but not as the bot's merge lands it, is
// not journalled as the bot's merge when its landing ends: a member found merged onto a parent
// other than the commit the bot read, or a stack whose layers another token merged out of stack
// order. Its row records the failure, with each layer's commit, and no confirmation.
func TestMergeBotLandsDirectJournalsNoMergeOutsideTheLandingAsItsOwn(t *testing.T) {
	t.Run("merged onto another parent", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.lose[1] = true
		r.step(t)
		g.mu.Lock()
		g.commits["squash-1-of-1"] = mergebot.Commit{Tree: g.commits["squash-1-of-1"].Tree, Parents: []string{"another-parent"}}
		g.mu.Unlock()
		r.step(t)
		if landingFailure(t, r) == "" {
			t.Fatalf("setup: the landing did not stop; journal=\n%s", strings.Join(journal(t, r), "\n"))
		}
		want := []string{"failure_posted confirmed=false #1@head-1=squash-1-of-1"}
		if got := journal(t, r); !slices.Equal(got, want) {
			t.Fatalf("journal =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
		}
	})
	t.Run("a stack merged out of stack order", func(t *testing.T) {
		r, g := newLandingRig(t, 2, 3, 4)
		g.pending = 10
		r.step(t)
		g.mergeOutside(3)
		g.mergeOutside(2)
		g.mergeOutside(4)
		g.mu.Lock()
		for _, req := range g.requests {
			req.status, req.commit = mergebot.StackMergeMerged, g.main
		}
		g.mu.Unlock()
		r.step(t)
		if landingFailure(t, r) == "" {
			t.Fatalf("setup: the landing did not stop; journal=\n%s", strings.Join(journal(t, r), "\n"))
		}
		for _, row := range journal(t, r) {
			if strings.Contains(row, "#2@head-2") && !strings.HasPrefix(row, "failure_posted confirmed=false ") {
				t.Fatalf("a stack merged out of order is journalled as %q, want its failure and no confirmation:\n%s", row, strings.Join(journal(t, r), "\n"))
			}
		}
	})
}

// The bot's merge of a group's first unit that it finds done, after main moved before that merge
// to another commit holding the staging's tree, is journalled on the commit the bot read before its
// post, the parent of its squash commit, and not on the staging's base. Here main stands at such a
// commit, and either GitHub refused the bot's merge of #1 and the bot's failure post on its head
// did not go out, so another token merged #1 on the success standing there; or the outcome of the
// bot's merge call was unknown, the bot read #1 unmerged and posted failure on it, and GitHub then
// applied the merge.
func TestMergeBotLandsDirectJournalsAFoundFirstMergeOnTheCommitItRead(t *testing.T) {
	for _, tc := range []string{"a refused merge another token made", "a merge GitHub applied after the bot read it unmerged"} {
		t.Run(tc, func(t *testing.T) {
			r, g := newLandingRig(t)
			g.commits["same-tree"] = mergebot.Commit{Tree: "base-tree", Parents: []string{"base"}}
			g.main = "same-tree"
			if tc == "a refused merge another token made" {
				g.refuse[1] = "Base branch was modified. Review and try the merge again."
				g.failPostFor["failure"] = true
			} else {
				g.fail[1] = true
			}
			r.step(t)
			if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) || g.pulls[1].merged || landingFailure(t, r) != "" {
				t.Fatalf("setup: merges=%v merged=%t failure=%q", got, g.pulls[1].merged, landingFailure(t, r))
			}
			delete(g.refuse, 1)
			delete(g.failPostFor, "failure")
			g.mergeOutside(1)
			r.step(t)
			if !landed(t, r) {
				t.Fatalf("setup: the group did not land: failure=%q journal=\n%s", landingFailure(t, r), strings.Join(journal(t, r), "\n"))
			}
			rows, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
			if err != nil {
				t.Fatal(err)
			}
			i := slices.IndexFunc(rows, func(a mergebot.MergeAction) bool {
				return !a.ConfirmedAt.IsZero() && len(a.Layers) > 0 && a.Layers[0].Number == 1
			})
			if i < 0 {
				t.Fatalf("no confirmed row of #1: journal=\n%s", strings.Join(journal(t, r), "\n"))
			}
			commit := g.commits[rows[i].Layers[0].Commit]
			if rows[i].Main != "same-tree" || len(commit.Parents) != 1 || commit.Parents[0] != rows[i].Main {
				t.Fatalf("#1's confirmed row names main_before %q, want same-tree, the parent %v of its merge %s", rows[i].Main, commit.Parents, rows[i].Layers[0].Commit)
			}
		})
	}
}

// A refused merge can complete after its failure post fails. The journal must retain the
// same-tree main commit read before the success, not the staging's older base.
func TestMergeBotLandsDirectKeepsTheMainReadForARefusedMergeFoundDone(t *testing.T) {
	r, g := newLandingRig(t)
	g.pushMainSameTree()
	g.refuse[1] = "Pull Request is not mergeable"
	g.failPostFor["failure"] = true
	r.step(t)
	rows, err := r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
	if err != nil || len(rows) != 1 || rows[0].Main != "outside-1" || rows[0].Refused == "" || !rows[0].ConfirmedAt.IsZero() {
		t.Fatalf("setup journal = %+v, err=%v", rows, err)
	}
	g.mergeOutside(1)
	g.mu.Lock()
	delete(g.failPostFor, "failure")
	g.mu.Unlock()
	r.step(t)
	rows, err = r.s.Merges(t.Context(), stagingRepo, r.first(t).ID)
	if err != nil || len(rows) == 0 || rows[0].Main != "outside-1" || rows[0].Action != mergebot.MergeFoundDone || rows[0].ConfirmedAt.IsZero() {
		t.Fatalf("found merge journal = %+v, err=%v; want found done on outside-1", rows, err)
	}
}

// The bot's own merge that GitHub made onto another commit than the one the bot read, after a push
// moved main between the bot's read and its merge call, is the bot's merge, and the group stops
// there: no later member merges onto that untested base.
func TestMergeBotLandsDirectStoppingWhenItsOwnMergeLandsOnAnotherCommit(t *testing.T) {
	r, g := newLandingRig(t)
	moved := false
	g.onPost = func(post githubapp.CheckRunPost) {
		if !moved && post.HeadSHA == "head-1" && post.Conclusion == "success" {
			moved = true
			g.commitN++
			sha := fmt.Sprintf("bypass-%d", g.commitN)
			g.commits[sha] = mergebot.Commit{Tree: "bypass", Parents: []string{g.main}}
			g.main = sha
		}
	}
	r.step(t)
	if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) {
		t.Fatalf("after its merge of #1 landed on a commit it did not read, the bot merged %v", got)
	}
	if failure := landingFailure(t, r); !strings.Contains(failure, "#1") {
		t.Fatalf("the landing's failure = %q, want one naming #1's merge", failure)
	}
	if got, want := journal(t, r), []string{"success_posted confirmed=true #1@head-1=squash-2-of-1"}; !slices.Equal(got, want) {
		t.Fatalf("journal =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

// Land merges no GitHub stack in a repository whose stack route is not proven (Bot.Stacks),
// whatever group its staging came from: the landing stops at the stack's unit, before any post on
// its heads, and the units before it stay merged.
func TestMergeBotLandsDirectNoStackOfAnUnprovenRepository(t *testing.T) {
	r, g := newLandingRig(t, 2, 3)
	r.b.Stacks = nil
	r.step(t)
	r.step(t)
	if got := g.merges(); !slices.Equal(got, []string{"merge #1 head-1"}) || slices.Contains(g.posts(), "post #2 head-2 success") {
		t.Fatalf("in a repository whose stack route is not proven the bot merged %v and posted %v", got, g.posts())
	}
	if failure := landingFailure(t, r); !strings.Contains(failure, string(mergebot.LeftOutStackNotProven)) {
		t.Fatalf("the landing's failure = %q, want one naming %s", failure, mergebot.LeftOutStackNotProven)
	}
}

// Land starts no staging from a group another mode recorded, built at that mode's size and with the
// stacks stage takes whatever their route: it waits for the window's next pass to record the land
// group.
func TestMergeBotLandsDirectStartsNoStagingFromAnotherModesGroup(t *testing.T) {
	r := newStagingRig(t)
	wireLandingGitHub(r)
	r.b.Modes[stagingRepo] = mergebot.ModeLand
	r.b.GroupSizes = mergebot.GroupSizes{stagingRepo: 2}
	// A staging step with no window pass before it: the last group is the one stage recorded.
	r.readiness.Evaluation.Judgement, r.readiness.Evaluation.PassAt = r.group.Judgement, r.group.PassAt
	mergebot.StagingEvaluationForTest(r.b, stagingRepo, r.readiness.Snapshot, r.readiness.Evaluation)
	mergebot.StagingStepForTest(t.Context(), r.b, stagingRepo)
	if all := r.all(t); len(all) != 0 {
		t.Fatalf("land started a staging from the group stage recorded: %+v", all)
	}
	r.step(t)
	if all := r.all(t); len(all) != 1 || all[0].StartedMode != mergebot.ModeLand {
		t.Fatalf("once the land group is recorded: stagings %+v, want one land started", all)
	}
}

// Each merge-bot failure the bot posts says why the pull request did not merge and what it waits
// for: a later group's test, before which no success stands on its head.
func TestMergeBotJustInTimeCheckFailureSaysWhatThePullRequestWaitsFor(t *testing.T) {
	const next = "tested again in a later group"
	t.Run("a refused merge", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.editTitle(2)
		r.step(t)
		text := g.text("head-2")
		if !strings.Contains(text, "GitHub refused the merge") || !strings.Contains(text, `"pr-title" is failing`) || !strings.Contains(text, next) {
			t.Fatalf("head-2's failure says %q, want GitHub's refusal and %q", text, next)
		}
	})
	t.Run("a success the sweep finds", func(t *testing.T) {
		r, g := newLandingRig(t)
		g.pulls[7] = &landingPull{head: "head-7", base: botBranch}
		g.checks["head-7"] = "success"
		r.step(t)
		text := g.text("head-7")
		if !strings.Contains(text, "no merge of the merge bot holds this success") || !strings.Contains(text, next) {
			t.Fatalf("head-7's failure says %q, want the sweep's reason and %q", text, next)
		}
	})
}
