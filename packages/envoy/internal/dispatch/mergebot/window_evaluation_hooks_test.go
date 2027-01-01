//go:build testhooks

package mergebot_test

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/checknames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow/conflicts"
)

func TestMergeBotOrderTakesALayerOnlyAfterTheLayerBelowIt(t *testing.T) {
	t.Parallel()
	bottom := stackBottom(readyPull(30, 2))
	top := stackedOn(readyPull(31, 1), bottom)
	other := readyPull(40, 1)
	setBoardRank(&other, "OTHER", "r999")

	t.Run("the window's queue cap makes the top wait for a bottom it cannot free", func(t *testing.T) {
		t.Parallel()
		unapproved := bottom
		unapproved.Approvals = nil
		s := mergewindow.Snapshot{Repo: botRepo, DefaultBranch: botBranch, BaseSHA: botBaseSHA, RequiredChecks: botRequired,
			QueueCap: 5, PullRequests: []mergewindow.PullRequest{unapproved, top, other}}
		answers := mergewindow.Answers{}
		for _, q := range mergewindow.Needed(s) {
			answers[mergewindow.ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}] = conflicts.Answer{
				Question: q, Verdict: conflicts.VerdictClean, Method: conflicts.MethodVersion}
		}
		in := mergebot.Input{Repo: botRepo, Now: botPassAt, Mode: mergebot.ModePrint, Snapshot: s, Evaluation: mergewindow.Evaluate(s, answers),
			Results: map[int]mergebot.IssueResults{30: {Read: true}, 31: {Read: true}, 40: {Read: true}}, Size: 50}
		g := mergebot.Build(in)
		if want := []int{40}; !slices.Equal(botMembers(g), want) {
			t.Fatalf("the group applies %v, want %v", botMembers(g), want)
		}
		want := []mergebot.LeftOut{{Number: 31, Head: top.Head, Rank: top.Rank, Reason: mergebot.LeftOutWaitsForLayer, Behind: 30}}
		if !leftOutEqual(g.LeftOut, want) {
			t.Fatalf("the group leaves out\n%v\nwant\n%v", leftOutText(g.LeftOut), leftOutText(want))
		}
	})

	t.Run("the bot's readiness leaves out a bottom the window frees", func(t *testing.T) {
		t.Parallel()
		running := bottom
		running.SuccessfulChecks = []string{"pr-title", "legion-verdict"}
		g := mergebot.Build(botInput([]mergewindow.PullRequest{running, top, other}, 50))
		if want := []int{40}; !slices.Equal(botMembers(g), want) {
			t.Fatalf("the group applies %v, want %v: the top has no bottom to stand on", botMembers(g), want)
		}
		want := []mergebot.LeftOut{
			{Number: 30, Head: bottom.Head, Rank: bottom.Rank, Reason: mergebot.LeftOutCIOKNotPassed},
			{Number: 31, Head: top.Head, Rank: top.Rank, Reason: mergebot.LeftOutWaitsForLayer, Behind: 30},
		}
		if !leftOutEqual(g.LeftOut, want) {
			t.Fatalf("the group leaves out\n%v\nwant\n%v", leftOutText(g.LeftOut), leftOutText(want))
		}
	})

	t.Run("a ready top takes its bottom in at its own rank", func(t *testing.T) {
		t.Parallel()
		g := mergebot.Build(botInput([]mergewindow.PullRequest{bottom, top, other}, 50))
		if want := []int{30, 31, 40}; !slices.Equal(botMembers(g), want) || len(g.LeftOut) != 0 {
			t.Fatalf("the group applies %v and leaves out\n%v\nwant %v and nothing left out", botMembers(g), leftOutText(g.LeftOut), want)
		}
	})

	t.Run("a top whose bottom fills N goes in with it", func(t *testing.T) {
		t.Parallel()
		var prs []mergewindow.PullRequest
		for number := 1; number <= 9; number++ {
			prs = append(prs, readyPull(number, 0))
		}
		g := mergebot.Build(botInput(append(prs, bottom, top), 10))
		if want := []int{1, 2, 3, 4, 5, 6, 7, 8, 9, 30, 31}; !slices.Equal(botMembers(g), want) || len(g.LeftOut) != 0 {
			t.Fatalf("the group applies %v and leaves out\n%v\nwant %v and nothing left out", botMembers(g), leftOutText(g.LeftOut), want)
		}
	})

	t.Run("a layer whose base branch no open pull request heads", func(t *testing.T) {
		t.Parallel()
		lost := top
		lost.BaseRef = "branch-gone"
		g := mergebot.Build(botInput([]mergewindow.PullRequest{lost, other}, 50))
		if want := []int{40}; !slices.Equal(botMembers(g), want) {
			t.Fatalf("the group applies %v, want %v", botMembers(g), want)
		}
		want := []mergebot.LeftOut{{Number: 31, Head: top.Head, Rank: top.Rank, Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactStack}}
		if !leftOutEqual(g.LeftOut, want) {
			t.Fatalf("the group leaves out\n%v\nwant\n%v", leftOutText(g.LeftOut), leftOutText(want))
		}
	})
}

func TestMergeBotReadyLeavesAQueuedPullRequestToTheQueue(t *testing.T) {
	t.Parallel()
	pull := readyPull(7, 1)
	pull.Queued, pull.QueueHead = true, pull.Head
	s := mergewindow.Snapshot{Repo: botRepo, DefaultBranch: botBranch, BaseSHA: botBaseSHA,
		RequiredChecks: botRequired, PullRequests: []mergewindow.PullRequest{pull}}
	evaluation := mergewindow.Evaluate(s, nil)
	if len(evaluation.Admissions) != 0 {
		t.Fatalf("the window admits %+v, want none: #7 is in the merge queue", evaluation.Admissions)
	}
	g := mergebot.Build(mergebot.Input{Repo: botRepo, Now: botPassAt, Mode: mergebot.ModePrint, Snapshot: s, Evaluation: evaluation,
		Results: map[int]mergebot.IssueResults{7: {Read: true}}, Size: 50})
	if len(g.Members) != 0 || len(g.LeftOut) != 0 {
		t.Fatalf("the group holds %v and leaves out %+v, want neither: #7 is in the merge queue", botMembers(g), g.LeftOut)
	}
}

func TestMergeBotReadyTakesAHeadTheWindowAdmitsWithItsOwnCheckFailed(t *testing.T) {
	t.Parallel()
	pull := readyPull(7, 1)
	pull.FailedChecks = []string{checknames.MergeBotCheck}
	s := mergewindow.Snapshot{Repo: botRepo, DefaultBranch: botBranch, BaseSHA: botBaseSHA,
		RequiredChecks: botRequired, PullRequests: []mergewindow.PullRequest{pull}}
	evaluation := mergewindow.Evaluate(s, nil)
	if len(evaluation.Admissions) != 1 || evaluation.Admissions[0].Kind != mergewindow.Free {
		t.Fatalf("the window admits %+v, want #7 free with its merge-bot check failed", evaluation.Admissions)
	}
	in := mergebot.Input{Repo: botRepo, Now: botPassAt, Mode: mergebot.ModePrint, Snapshot: s, Evaluation: evaluation,
		Results: map[int]mergebot.IssueResults{7: {Read: true}}, Size: 50}
	g := mergebot.Build(in)
	if members := botMembers(g); len(members) != 1 || members[0] != 7 {
		t.Fatalf("the group holds %v, want #7; it left out %+v", members, g.LeftOut)
	}
}

// Merge-bot that the rules take from another App is no check of the bot's own (spec R1, "Required
// checks and conflict"): where it failed at a head whose other facts hold, the window reads the
// head not ready, by its own rule and by the strict rule of the bot's mode, and the head stays out
// of the group, unlike the bot's own failed merge-bot above.
func TestMergeBotReadyLeavesOutAHeadWhoseMergeBotFromAnotherAppFailed(t *testing.T) {
	t.Parallel()
	pull := readyPull(7, 1)
	pull.FailedChecks = []string{checknames.MergeBotCheck}
	pull.CheckRuns = append(pull.CheckRuns, mergewindow.CheckRun{Name: checknames.MergeBotCheck, Conclusion: "failure", App: actionsApp, Failed: true})
	for _, strict := range []bool{false, true} {
		s := mergewindow.Snapshot{Repo: botRepo, DefaultBranch: botBranch, BaseSHA: botBaseSHA, RequiredChecks: botRequired, BotHeadChecks: strict,
			Rules: mergewindow.BranchRules{Read: true, CheckApps: map[string][]int64{checknames.MergeBotCheck: {actionsApp}}}, PullRequests: []mergewindow.PullRequest{pull}}
		evaluation := mergewindow.Evaluate(s, nil)
		want := "not ready: the required check " + checknames.MergeBotCheck + " failed at " + pull.Head[:7]
		if len(evaluation.Admissions) != 1 || evaluation.Admissions[0].Readiness != want {
			t.Fatalf("strict=%t: the window admits %+v, want #7 read %q", strict, evaluation.Admissions, want)
		}
		g := mergebot.Build(mergebot.Input{Repo: botRepo, Now: botPassAt, Mode: mergebot.ModePrint, Snapshot: s, Evaluation: evaluation,
			Results: map[int]mergebot.IssueResults{7: {Read: true}}, Size: 50})
		requireLeftOut(t, g, mergebot.LeftOut{Number: 7, Head: pull.Head, Rank: pull.Rank, Reason: mergebot.LeftOutCheckNotPassed, Check: checknames.MergeBotCheck})
	}
}

func TestACompletedStagingKeepsItsRunWhileConflictAnswersArePending(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		answer conflicts.Verdict
		want   mergebot.StagingVerdict
	}{
		{"pending_then_clean", "", mergebot.StagingPassed},
		{"real_hold", conflicts.VerdictConflict, mergebot.StagingNotReady},
		{"base_conflict", conflicts.VerdictChangeConflictsBase, mergebot.StagingNotReady},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newStagingRig(t)
			r.group.Members = r.group.Members[:2]
			r.readiness.Snapshot.PullRequests = r.readiness.Snapshot.PullRequests[:2]
			r.recordGroup(t)
			r.g.jobs[100] = []mergebot.RunJob{{Name: "shard", Status: "in_progress"}}
			r.step(t)
			started := r.first(t)
			if len(started.Pushes) != 1 || started.Pushes[0].Run != 100 || !started.EndedAt.IsZero() {
				t.Fatalf("staging did not start one run: %+v", started)
			}

			s := &r.readiness.Snapshot
			for i := range s.PullRequests {
				s.PullRequests[i].Rank = mergewindow.DeliveryRank{Known: true}
				s.PullRequests[i].StackKnown = true
			}
			s.Bot = &mergewindow.BotFacts{InFlight: []mergewindow.HeadRef{{Number: 1, Head: "head-1"}, {Number: 2, Head: "head-2"}}}
			settle := func(verdict conflicts.Verdict) {
				answers := mergewindow.Answers{}
				for _, q := range mergewindow.Needed(*s) {
					v := conflicts.VerdictClean
					if q.Head == "head-1" {
						v = verdict
					}
					if v != "" {
						answers[mergewindow.ConflictKey{Base: s.BaseSHA, Head: q.Head, Protected: q.Protected}] =
							conflicts.Answer{Question: q, Method: conflicts.MethodVersion, Verdict: v}
					}
				}
				old := r.readiness.Evaluation
				r.readiness.Evaluation = mergewindow.Evaluate(*s, answers)
				r.readiness.Evaluation.InputFingerprint = old.InputFingerprint
			}
			settle(tc.answer)
			r.g.jobs[100] = greenStagingJobs()
			r.step(t)
			if tc.answer == "" {
				st := r.first(t)
				if st.Verdict != "" || !st.EndedAt.IsZero() || len(departures(t, r, st.ID)) != 0 || len(r.all(t)) != 1 {
					t.Fatalf("unanswered conflict ended or replaced the tested staging: %+v", st)
				}
				settle(conflicts.VerdictClean)
				r.step(t)
			}
			got := r.first(t)
			if got.ID != started.ID || got.Verdict != tc.want || len(got.Pushes) != 1 || got.Pushes[0].Run != 100 {
				t.Fatalf("original staging = %+v, want verdict %s at original run 100", got, tc.want)
			}
			if tc.want == mergebot.StagingNotReady {
				left := departures(t, r, got.ID)
				if len(left) != 1 || left[1].reason != mergebot.LeftNotReady {
					t.Fatalf("known conflict did not remove just #1: %+v", left)
				}
			}
		})
	}
}
