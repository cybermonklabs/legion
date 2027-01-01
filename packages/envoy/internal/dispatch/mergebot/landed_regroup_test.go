package mergebot_test

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/mergewindowtest"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMergeBotTakesNoPullRequestItLandedAgain: after the bot lands #1 alone, the window can judge
// again before it reads that merge. Its read still holds #1 open and ready at the landed head,
// beside #2, #3 and #4, on main as it stood before the merge. The group that the bot records from
// that judgment holds #2, #3 and #4 on that base, and no staging starts on that base or with #1,
// since the bot reads main before it starts one; so too where the bot recorded the group of all
// four before the landing ended. A read of the new main that still holds #1 open gives a group of
// the other three there. Once the window reads the merge, the other three stage on the new main.
//
// It fails where the bot takes a pull request it landed into a group again, or stages a group on a
// base that main has left for another tree.
func TestMergeBotTakesNoPullRequestItLandedAgain(t *testing.T) {
	t.Run("a judgment after the landing that has not read it", func(t *testing.T) {
		r, g, first := landedAlone(t, nil)
		requireGroupOn(t, r, "base", []int{2, 3, 4})
		r.step(t)
		requireNotRegrouped(t, r, first)
		requireOthersStageAfterTheMerge(t, r, g, first)
	})
	t.Run("a group recorded before the landing ended", func(t *testing.T) {
		r, g, first := landedAlone(t, func(r *stagingRig) {
			group, recorded := judgeLanded(t, r)
			if !recorded || !slices.Equal(botMembers(group), []int{1, 2, 3, 4}) || group.BaseSHA != "base" {
				t.Fatalf("setup: the group recorded before the landing (recorded=%t) holds %v on %s; want #1 to #4 on base", recorded, botMembers(group), group.BaseSHA)
			}
		})
		r.step(t)
		requireNotRegrouped(t, r, first)
		requireOthersStageAfterTheMerge(t, r, g, first)
	})
	t.Run("a read of the new main that still holds #1 open", func(t *testing.T) {
		r, g, first := landedAlone(t, nil)
		r.readMain(t, g.main)
		requireGroupOn(t, r, g.main, []int{2, 3, 4})
		r.step(t)
		requireNotRegrouped(t, r, first)
		requireStagedOn(t, r, first, g.main, []int{2, 3, 4})
	})
}

// TestMergeBotStartsWhereTheLandingWouldLand: the read of main before a start refuses only a start
// that the landing would refuse because main moved. After #1 lands and the window reads the new
// main, main can move again to a commit of the same tree: the landing lands a staging on the base
// that main left where the trees are the same, and the bot starts the group of #2, #3 and #4 on
// that base. Where GitHub does not answer the read of main, the bot starts the group as it did
// before it read main, and says so; the landing reads main again.
//
// It fails where the bot refuses a start on a base whose tree main still holds, or refuses a start
// because it could not read main.
func TestMergeBotStartsWhereTheLandingWouldLand(t *testing.T) {
	for _, row := range []struct {
		name  string
		setup func(*landingGitHub)
		log   string
	}{
		{"main moved to the same tree", func(g *landingGitHub) {
			g.commits["same-tree"] = mergebot.Commit{Tree: g.commits[g.main].Tree, Parents: []string{g.main}}
			g.main = "same-tree"
		}, ""},
		{"main is unreadable", func(g *landingGitHub) { g.mainReadFails = true }, "dispatch: merge bot: read main before a start"},
	} {
		t.Run(row.name, func(t *testing.T) {
			r, g, first := landedAlone(t, nil)
			squash := g.main
			r.readMain(t, squash, 1)
			requireGroupOn(t, r, squash, []int{2, 3, 4})
			g.mu.Lock()
			row.setup(g)
			g.mu.Unlock()
			r.step(t)
			requireStagedOn(t, r, first, squash, []int{2, 3, 4})
			if !strings.Contains(r.logs.String(), row.log) {
				t.Fatalf("the bot did not say %q: logs=%s", row.log, r.logs.String())
			}
		})
	}
}

func landedAlone(t *testing.T, before func(*stagingRig)) (*stagingRig, *landingGitHub, mergebot.Staging) {
	t.Helper()
	r, g := newLandingRigWithSize(t, 1)
	r.b.GroupSizes = mergebot.GroupSizes{stagingRepo: 4}
	for n := 2; n <= 4; n++ {
		r.g.pull[n] = mergebot.PullRequestState{Head: "head-" + strconv.Itoa(n), Base: botBranch}
	}
	if before != nil {
		before(r)
	}
	for range 3 {
		if landed(t, r) {
			break
		}
		r.step(t)
	}
	first := r.first(t)
	if !landed(t, r) || !slices.Equal(g.merges(), []string{"merge #1 head-1"}) || len(r.all(t)) != 1 {
		t.Fatalf("setup: #1 did not land alone: staging=%+v merges=%v stagings=%d failure=%q logs=%s", first, g.merges(), len(r.all(t)), landingFailure(t, r), r.logs.String())
	}
	var open []int
	for _, pr := range r.readiness.Snapshot.PullRequests {
		open = append(open, pr.Number)
	}
	if !slices.Equal(open, []int{1, 2, 3, 4}) || r.readiness.Snapshot.BaseSHA != "base" {
		t.Fatalf("setup: the window's read holds %v on %s; want #1 to #4 on base", open, r.readiness.Snapshot.BaseSHA)
	}
	return r, g, first
}

func judgeLanded(t *testing.T, r *stagingRig) (mergebot.Group, bool) {
	t.Helper()
	var now time.Time
	if err := r.p.QueryRow(t.Context(), `select now()`).Scan(&now); err != nil {
		t.Fatal(err)
	}
	e := &r.readiness.Evaluation
	e.InputFingerprint = "staging-fixture-input"
	e.Judgement = storetest.Judgement(t, r.p, now)
	e.PassAt = now
	r.readiness.Snapshot.GitHubReadinessCompleteAt = &now
	r.recordWindowDecision(t, stagingRepo, e.InputFingerprint, now, e.Judgement)
	mergebot.StagingEvaluationForTest(r.b, stagingRepo, r.readiness.Snapshot, r.readiness.Evaluation)
	if !mergebot.RecordGroupForTest(t.Context(), r.b, stagingRepo) {
		t.Fatalf("the bot failed to judge a group: logs=%s", r.logs.String())
	}
	group, found, err := r.s.LastGroup(t.Context(), stagingRepo)
	if err != nil || !found {
		t.Fatalf("the last group = %+v, %t, %v", group, found, err)
	}
	if group.Judgement != e.Judgement {
		return group, false
	}
	if group.Mode != mergebot.ModeLand {
		t.Fatalf("the bot recorded a group in %s mode; want land", group.Mode)
	}
	r.group = group
	return group, true
}

func requireGroupOn(t *testing.T, r *stagingRig, base string, numbers []int) {
	t.Helper()
	group, recorded := judgeLanded(t, r)
	if !recorded || !slices.Equal(botMembers(group), numbers) || group.BaseSHA != base {
		t.Fatalf("the group (recorded=%t) holds %v on %s and leaves out\n%s\nwant %v on %s; logs=%s",
			recorded, botMembers(group), group.BaseSHA, leftOutText(group.LeftOut), numbers, base, r.logs.String())
	}
}

func requireNotRegrouped(t *testing.T, r *stagingRig, first mergebot.Staging) {
	t.Helper()
	for _, s := range r.all(t) {
		if s.ID == first.ID {
			continue
		}
		if s.BaseSHA == first.BaseSHA || slices.Contains(stagedNumbers(s), 1) {
			t.Fatalf("after #1 landed the bot started staging %s of %v on %s; want none on %s and none with #1; logs=%s",
				s.ID, stagedNumbers(s), s.BaseSHA, first.BaseSHA, r.logs.String())
		}
	}
}

func requireOthersStageAfterTheMerge(t *testing.T, r *stagingRig, g *landingGitHub, first mergebot.Staging) {
	t.Helper()
	r.readMain(t, g.main, 1)
	requireGroupOn(t, r, g.main, []int{2, 3, 4})
	r.step(t)
	requireNotRegrouped(t, r, first)
	requireStagedOn(t, r, first, g.main, []int{2, 3, 4})
}

func requireStagedOn(t *testing.T, r *stagingRig, first mergebot.Staging, base string, numbers []int) {
	t.Helper()
	all := r.all(t)
	if !slices.ContainsFunc(all, func(s mergebot.Staging) bool {
		return s.ID != first.ID && s.BaseSHA == base && slices.Equal(stagedNumbers(s), numbers)
	}) {
		t.Fatalf("no staging of %v started on %s: stagings=%+v logs=%s", numbers, base, all, r.logs.String())
	}
}

func (r *stagingRig) readMain(t *testing.T, main string, closed ...int) {
	t.Helper()
	s := &r.readiness.Snapshot
	s.PullRequests = slices.DeleteFunc(s.PullRequests, func(pr mergewindow.PullRequest) bool { return slices.Contains(closed, pr.Number) })
	e := &r.readiness.Evaluation
	e.Admissions = slices.DeleteFunc(e.Admissions, func(a mergewindow.Admission) bool { return slices.Contains(closed, a.Number) })
	s.BaseSHA = main
	stamp := time.Now().UTC()
	for i := range s.PullRequests {
		pr := &s.PullRequests[i]
		if o := pr.GitHubReadiness; o != nil && pr.BaseRef == s.DefaultBranch {
			o.ReadAt, o.Base = stamp, main
			// The window's pass at the new main asks the git worker again, as the reader reads
			// GitHub's facts again: each answer is at that main.
			mergewindowtest.SetGitClean(pr, main)
		}
	}
	// The window's repository row follows the push of main, as the window applies it (delivery's
	// recordWindowPush): the bot reads a member's stored facts only at the main that row holds, as
	// in landSteps.
	if _, err := r.p.Exec(t.Context(), `update merge_window_repositories set base_sha = $3, base_moved_at = clock_timestamp()
		where repo = $1 and default_branch = $2 and base_sha <> $3`, stagingRepo, s.DefaultBranch, main); err != nil {
		t.Fatalf("move the window's row of %s to %s: %v", stagingRepo, main, err)
	}
}

type landedReads struct{ landed map[int][]string }

func (landedReads) StagingHold(context.Context, string, []mergebot.Member) (mergebot.StagingHold, error) {
	return mergebot.StagingHold{}, nil
}
func (landedReads) StagingUnitHold(context.Context, string, []mergebot.Member) (mergebot.StagingHold, error) {
	return mergebot.StagingHold{}, nil
}
func (landedReads) StagingMemberCooldowns(context.Context, string, []mergebot.Member) (map[int]mergebot.StagingCooldown, error) {
	return nil, nil
}
func (landedReads) ExcludedHeads(context.Context, string, []mergebot.Member) (map[int][]string, error) {
	return nil, nil
}
func (r landedReads) LandedHeads(context.Context, string, []mergebot.Member) (map[int][]string, error) {
	return r.landed, nil
}

// TestReadStagingSelectionLeavesOutALandedHeadWithNoDrop: a half of a split can hold #1 after
// another staging landed it, while the current group, on the new main, holds only #2. The selection
// takes #2 and names no drop for #1, which is merged: no departure of the split and no tell. A half
// of landed heads alone matches with no members, so the bot consumes it. #1 at another head is no
// landed head, and the group's omission drops it as before.
//
// It fails where a selection stages a head the bot landed, or drops it as omitted from the group.
func TestReadStagingSelectionLeavesOutALandedHeadWithNoDrop(t *testing.T) {
	t.Parallel()
	group := mergebot.Group{Repo: stagingRepo, BaseSHA: "main-2", Members: []mergebot.Member{{Number: 2, Head: "head-2"}}}
	reads := landedReads{landed: map[int][]string{1: {"head-1"}}}
	numbers := func(members []mergebot.Member) []int {
		var out []int
		for _, m := range members {
			out = append(out, m.Number)
		}
		return out
	}
	dropped := func(drops []mergebot.StagingDrop) []int {
		var out []int
		for _, d := range drops {
			out = append(out, d.Member.Number)
		}
		return out
	}
	for _, row := range []struct {
		name       string
		candidates []mergebot.Member
		matched    bool
		members    []int
		drops      []int
	}{
		{"landed beside open", []mergebot.Member{{Number: 1, Head: "head-1"}, {Number: 2, Head: "head-2"}}, true, []int{2}, nil},
		{"landed alone", []mergebot.Member{{Number: 1, Head: "head-1"}}, true, nil, nil},
		{"another head", []mergebot.Member{{Number: 1, Head: "head-1b"}, {Number: 2, Head: "head-2"}}, true, []int{2}, []int{1}},
	} {
		got, err := mergebot.ReadStagingSelection(t.Context(), reads, stagingRepo, row.candidates, group)
		if err != nil || got.Matched != row.matched || got.CoolingDown || !slices.Equal(numbers(got.Members), row.members) || !slices.Equal(dropped(got.Drops), row.drops) {
			t.Fatalf("%s: selection = %+v, %v; want matched=%t members %v drops %v", row.name, got, err, row.matched, row.members, row.drops)
		}
	}
}
