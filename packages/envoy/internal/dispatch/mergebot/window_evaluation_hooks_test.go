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
		unapproved := stackBottom(readyPull(30, 2))
		unapproved.GitHubReadiness.Review = "REVIEW_REQUIRED"
		in := botInput([]mergewindow.PullRequest{unapproved, top, other}, 50)
		in.Snapshot.QueueCap = 5
		s := in.Snapshot
		answers := mergewindow.Answers{}
		for _, q := range mergewindow.Needed(s) {
			answers[mergewindow.ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}] = conflicts.Answer{
				Question: q, Verdict: conflicts.VerdictClean, Method: conflicts.MethodVersion}
		}
		in.Evaluation = mergewindow.Evaluate(s, answers)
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
		running := stackBottom(readyPull(30, 2))
		check := observedCheck(&running, mergebot.CIOKCheck)
		check.State, check.Conclusion = "IN_PROGRESS", ""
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
		setStagingGitHubInputs(&lost, "the-head-of-branch-gone")
		lost.GitHubReadiness.Rules.Ref = botBranch
		g := mergebot.Build(botInput([]mergewindow.PullRequest{lost, other}, 50))
		if want := []int{40}; !slices.Equal(botMembers(g), want) {
			t.Fatalf("the group applies %v, want %v", botMembers(g), want)
		}
		want := []mergebot.LeftOut{{Number: 31, Head: top.Head, Rank: top.Rank, Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactState}}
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
	in := botInput([]mergewindow.PullRequest{pull}, 50)
	evaluation := mergewindow.Evaluate(in.Snapshot, nil)
	if len(evaluation.Admissions) != 1 || evaluation.Admissions[0].Kind != mergewindow.Free {
		t.Fatalf("the window admits %+v, want #7 free before the merge-bot rule is read", evaluation.Admissions)
	}
	in.Evaluation = evaluation
	o := pull.GitHubReadiness
	o.Rules.Required = append(o.Rules.Required, checknames.MergeBotCheck)
	o.Rules.Checks.CheckApps[checknames.MergeBotCheck] = []int64{mergewindow.MergeBotApp}
	o.HeadChecks.Contexts = append(o.HeadChecks.Contexts, mergewindow.GitHubCheckEvidence{
		Name: checknames.MergeBotCheck, App: mergewindow.MergeBotApp, Run: 42, State: "COMPLETED", Conclusion: "FAILURE",
	})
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
	o := pull.GitHubReadiness
	o.Rules.Required = append(o.Rules.Required, checknames.MergeBotCheck)
	o.Rules.Checks.CheckApps[checknames.MergeBotCheck] = []int64{actionsApp}
	o.HeadChecks.Contexts = append(o.HeadChecks.Contexts, mergewindow.GitHubCheckEvidence{
		Name: checknames.MergeBotCheck, App: actionsApp, Run: 42, State: "COMPLETED", Conclusion: "FAILURE",
	})
	for _, policy := range []mergewindow.AdmissionPolicy{mergewindow.BranchRulesAdmission, mergewindow.RequireHeadCIOK} {
		in := botInput([]mergewindow.PullRequest{pull}, 50)
		in.Snapshot.Producer, in.Snapshot.Admission = mergebot.CheckProducer(), policy
		in.Evaluation = mergewindow.Evaluate(in.Snapshot, nil)
		const want = "not ready: the required check merge-bot has no passing run"
		if admissions := in.Evaluation.Admissions; len(admissions) != 1 || admissions[0].Readiness != want {
			t.Fatalf("policy=%v: the window admits %+v, want #7 read %q", policy, admissions, want)
		}
		g := mergebot.Build(in)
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
						answers[mergewindow.ConflictKey{Base: s.BaseSHA, Below: q.Below, Head: q.Head, Protected: q.Protected}] =
							conflicts.Answer{Question: q, Method: conflicts.MethodVersion, Verdict: v}
					}
				}
				old := r.readiness.Evaluation
				r.readiness.Evaluation = mergewindow.Evaluate(*s, answers)
				r.readiness.Evaluation.InputFingerprint = old.InputFingerprint
				r.readiness.Evaluation.Judgement, r.readiness.Evaluation.PassAt = old.Judgement, old.PassAt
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

// GitHub counts: a commit status alone can pass it, and each producer must satisfy it.
func TestMergeBotReadyRequiresEveryProducerOfAName(t *testing.T) {
	t.Parallel()
	run := func(name string, app int64, conclusion string) mergewindow.GitHubCheckEvidence {
		return mergewindow.GitHubCheckEvidence{Name: name, App: app, Run: 11, State: "COMPLETED", Conclusion: conclusion}
	}
	ok := run(mergebot.CIOKCheck, actionsApp, "SUCCESS")
	lint := func(app int64, conclusion string) []mergewindow.GitHubCheckEvidence {
		return []mergewindow.GitHubCheckEvidence{ok, run("lint", app, conclusion)}
	}
	for _, tc := range []struct {
		name           string
		runs           []mergewindow.GitHubCheckEvidence
		context, state string
		unpinned       string
		check          string
	}{
		{name: "lint success beside pending lint status", runs: lint(actionsApp, "SUCCESS"), context: "lint", state: "PENDING"},
		{name: "lint success beside failed lint status", runs: lint(actionsApp, "SUCCESS"), context: "lint", state: "FAILURE"},
		{name: "skipped required run beside successful status", runs: lint(actionsApp, "SKIPPED"), context: "lint", state: "SUCCESS"},
		{name: "neutral required run beside successful status", runs: lint(actionsApp, "NEUTRAL"), context: "lint", state: "SUCCESS"},
		{name: "distinct successful names remain ready", runs: lint(actionsApp, "SUCCESS"), context: "legacy", state: "SUCCESS"},
		{name: "distinct pending status leaves head ready", runs: lint(actionsApp, "SUCCESS"), context: "legacy", state: "PENDING"},
		{name: "distinct failed status leaves head ready", runs: lint(actionsApp, "SUCCESS"), context: "legacy", state: "FAILURE"},
		{name: "same-name successes remain ready", runs: lint(actionsApp, "SUCCESS"), context: "lint", state: "SUCCESS"},
		{name: "only a lint status passes", runs: []mergewindow.GitHubCheckEvidence{ok}, context: "lint", state: "SUCCESS", check: "lint"},
		{name: "only another App's lint run passes", runs: lint(mergewindow.MergeBotApp, "SUCCESS"), context: "legacy", state: "SUCCESS", check: "lint"},
		{name: "only a ci-ok status passes", runs: []mergewindow.GitHubCheckEvidence{run("lint", actionsApp, "SUCCESS")}, context: mergebot.CIOKCheck, state: "SUCCESS", check: mergebot.CIOKCheck},
		{name: "only another App's ci-ok run passes", runs: []mergewindow.GitHubCheckEvidence{run(mergebot.CIOKCheck, mergewindow.MergeBotApp, "SUCCESS"), run("lint", actionsApp, "SUCCESS")},
			context: "legacy", state: "SUCCESS", check: mergebot.CIOKCheck},
		{name: "ci-ok success from Actions beside a failed ci-ok status", runs: lint(actionsApp, "SUCCESS"), context: mergebot.CIOKCheck, state: "FAILURE"},
		{name: "an unpinned required check passes as a status alone", runs: lint(actionsApp, "SUCCESS"), context: "legacy", state: "SUCCESS", unpinned: "legacy"},
		{name: "an unpinned required check's run passes beside its failed status",
			runs: append(lint(actionsApp, "SUCCESS"), run("legacy", actionsApp, "SUCCESS")), context: "legacy", state: "FAILURE", unpinned: "legacy", check: "legacy"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := readyPull(1, 1)
			o := p.GitHubReadiness
			required := []string{mergebot.CIOKCheck, "lint"}
			if tc.unpinned != "" {
				required = append(required, tc.unpinned)
			}
			o.Rules.Required = required
			o.Rules.Checks.CheckApps = map[string][]int64{mergebot.CIOKCheck: {actionsApp}, "lint": {actionsApp}}
			o.HeadChecks.Contexts = append([]mergewindow.GitHubCheckEvidence{{Name: tc.context, State: tc.state}}, tc.runs...)
			in := botInput([]mergewindow.PullRequest{p}, 4)
			in.Snapshot.Bot = &mergewindow.BotFacts{}
			window := mergewindow.Evaluate(in.Snapshot, nil)
			free := len(window.Admissions) == 1 && window.Admissions[0].Kind == mergewindow.Free
			if free != (tc.check == "") {
				t.Fatalf("window free=%t, want %t: %+v", free, tc.check == "", window.Admissions)
			}
			group := mergebot.Build(in)
			if tc.check == "" {
				if !slices.Equal(botMembers(group), []int{1}) || len(group.LeftOut) != 0 {
					t.Fatalf("successful producers must leave #1 ready: %+v", group)
				}
				return
			}
			want := mergebot.LeftOut{Number: 1, Head: p.Head, Rank: p.Rank, Reason: mergebot.LeftOutCheckNotPassed, Check: tc.check}
			if tc.check == mergebot.CIOKCheck {
				want.Reason, want.Check = mergebot.LeftOutCIOKNotPassed, ""
			}
			requireLeftOut(t, group, want)
		})
	}
}
