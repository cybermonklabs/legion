package mergebot_test

import (
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// TestMergeBotTakesNoPullRequestItLandedAgain: after the bot lands #1 alone, the window can judge
// again before it reads that merge. Its read still holds #1 open and ready at the landed head,
// beside #2, #3 and #4, on main as it stood before the merge. No group that the bot records from
// that judgment holds #1, and no staging starts on that base or with #1, also where the bot
// recorded the group of all four before the landing ended. A read of the new main that still holds
// #1 open gives a group of the other three there. Once the window reads the merge, the other three
// stage on the new main.
//
// It fails where the bot takes a pull request it landed into a group again, or stages a group on a
// base older than its last landed commit.
func TestMergeBotTakesNoPullRequestItLandedAgain(t *testing.T) {
	t.Run("a judgment after the landing that has not read it", func(t *testing.T) {
		r, g, first := landedAlone(t, nil)
		if group, recorded := judgeLanded(t, r); recorded && slices.ContainsFunc(group.Members, func(m mergebot.Member) bool { return m.Number == 1 }) {
			t.Fatalf("the group of a judgment that has not read #1's merge holds #1 again: %v on %s", botMembers(group), group.BaseSHA)
		}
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
		r.readMain(g.main)
		requireGroupOn(t, r, g.main, []int{2, 3, 4})
		r.step(t)
		requireNotRegrouped(t, r, first)
		requireStagedOn(t, r, first, g.main, []int{2, 3, 4})
	})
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
	r.readMain(g.main, 1)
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

func (r *stagingRig) readMain(main string, closed ...int) {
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
			if o.MergeChecks != nil {
				o.MergeChecks.Commit = "test-merge-" + main + "-" + pr.Head
			}
		}
	}
}
