package mergebot_test

import (
	"testing"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func TestMergeBotReadyTakesOnlyAHeadWhereEveryFactHolds(t *testing.T) {
	t.Parallel()
	const old = "head0000000000000000000000000000000old"
	for _, row := range []struct {
		name   string
		change func(*mergewindow.PullRequest, *mergebot.Input)
		want   mergebot.LeftOut
	}{
		{"every fact holds at its head", func(*mergewindow.PullRequest, *mergebot.Input) {}, mergebot.LeftOut{}},
		{"a READY comment and no approval at its head", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.GitHubReadiness.Review = "REVIEW_REQUIRED"
		}, mergebot.LeftOut{Reason: mergebot.LeftOutNotApproved}},
		{"GitHub still approves after a push", func(p *mergewindow.PullRequest, in *mergebot.Input) {
			observeAfterPush(p)
			in.Evaluation.Admissions[0].Head = p.Head
		}, mergebot.LeftOut{}},
		{"an explicit hold names it", func(_ *mergewindow.PullRequest, in *mergebot.Input) {
			in.Evaluation.Admissions[0].Kind = mergewindow.Held
		}, mergebot.LeftOut{Reason: mergebot.LeftOutHeld}},
		{"its tree turned it back to a draft", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.Draft = true
		}, mergebot.LeftOut{Reason: mergebot.LeftOutDraft}},
		{"it waits for the queue cap", func(_ *mergewindow.PullRequest, in *mergebot.Input) {
			in.Evaluation.Admissions[0].Kind = mergewindow.WaitsForCap
		}, mergebot.LeftOut{Reason: mergebot.LeftOutWaitsForCap}},
		{"the window did not judge it", func(_ *mergewindow.PullRequest, in *mergebot.Input) {
			in.Evaluation.Admissions[0].Kind = mergewindow.NotJudged
		}, mergebot.LeftOut{Reason: mergebot.LeftOutNotJudged}},
		{"a failed before_merge result of its issue", func(_ *mergewindow.PullRequest, in *mergebot.Input) {
			in.Results[7] = acceptedIssueResults("c-ready")
		}, mergebot.LeftOut{Reason: mergebot.LeftOutIssueResultsNotPassed}},
		{"the results of its issue were not read", func(_ *mergewindow.PullRequest, in *mergebot.Input) {
			in.Results[7] = mergebot.IssueResults{}
		}, mergebot.LeftOut{Reason: mergebot.LeftOutFactNotRead, Fact: "issue_results"}},
		{"a running ci-ok", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			check := observedCheck(p, mergebot.CIOKCheck)
			check.State, check.Conclusion = "IN_PROGRESS", ""
		}, mergebot.LeftOut{Reason: mergebot.LeftOutCIOKNotPassed}},
		{"a failed ci-ok at its head", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			observedCheck(p, mergebot.CIOKCheck).Conclusion = "FAILURE"
		}, mergebot.LeftOut{Reason: mergebot.LeftOutCIOKNotPassed}},
		{"a missing ci-ok at its head", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			removeObservedCheck(p, mergebot.CIOKCheck)
		}, mergebot.LeftOut{Reason: mergebot.LeftOutCIOKNotPassed}},
		{"only ci-ok (run <n> tests this head) passed at its head", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			observedCheck(p, mergebot.CIOKCheck).Name = "ci-ok (run 8 tests this head)"
		}, mergebot.LeftOut{Reason: mergebot.LeftOutCIOKNotPassed}},
		{"only ci-ok (not tested: the merge window holds this pull request) passed at its head", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			observedCheck(p, mergebot.CIOKCheck).Name = "ci-ok (not tested: the merge window holds this pull request)"
		}, mergebot.LeftOut{Reason: mergebot.LeftOutCIOKNotPassed}},
		{"a neutral ci-ok and a successful ci-ok (run <n> tests this head) at its head", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			observedCheck(p, mergebot.CIOKCheck).Conclusion = "NEUTRAL"
			p.GitHubReadiness.HeadChecks.Contexts = append(p.GitHubReadiness.HeadChecks.Contexts, mergewindow.GitHubCheckEvidence{
				Name: "ci-ok (run 8 tests this head)", App: actionsApp, Run: 19, State: "COMPLETED", Conclusion: "SUCCESS",
			})
		}, mergebot.LeftOut{}},
		{"a failed ci-ok the repository does not require", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.GitHubReadiness.Rules.Required = []string{"pr-title", "legion-verdict"}
			observedCheck(p, mergebot.CIOKCheck).Conclusion = "FAILURE"
		}, mergebot.LeftOut{}},
		{"a required check that has not passed", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			removeObservedCheck(p, "legion-verdict")
		}, mergebot.LeftOut{Reason: mergebot.LeftOutCheckNotPassed, Check: "legion-verdict"}},
		{"a failed required check", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			observedCheck(p, "legion-verdict").Conclusion = "FAILURE"
		}, mergebot.LeftOut{Reason: mergebot.LeftOutCheckNotPassed, Check: "legion-verdict"}},
		{"a missing pr-title at its head", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			removeObservedCheck(p, "pr-title")
		}, mergebot.LeftOut{Reason: mergebot.LeftOutCheckNotPassed, Check: "pr-title"}},
		{"a failed pr-title at its head", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			observedCheck(p, "pr-title").Conclusion = "FAILURE"
		}, mergebot.LeftOut{Reason: mergebot.LeftOutCheckNotPassed, Check: "pr-title"}},
		{"a passed pr-title at its head", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.FailedChecks = []string{"pr-title"}
		}, mergebot.LeftOut{}},
		{"the bot's own check failed at its head", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.GitHubReadiness.Rules.Required = append(p.GitHubReadiness.Rules.Required, checknames.MergeBotCheck)
			p.GitHubReadiness.Rules.Checks.CheckApps[checknames.MergeBotCheck] = []int64{mergewindow.MergeBotApp}
			p.GitHubReadiness.HeadChecks.Contexts = append(p.GitHubReadiness.HeadChecks.Contexts, mergewindow.GitHubCheckEvidence{
				Name: checknames.MergeBotCheck, App: mergewindow.MergeBotApp, Run: 42, State: "COMPLETED", Conclusion: "FAILURE",
			})
		}, mergebot.LeftOut{}},
		{"merge-bot from another App failed at its head", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.GitHubReadiness.Rules.Required = append(p.GitHubReadiness.Rules.Required, checknames.MergeBotCheck)
			p.GitHubReadiness.Rules.Checks.CheckApps[checknames.MergeBotCheck] = []int64{actionsApp}
			p.GitHubReadiness.HeadChecks.Contexts = append(p.GitHubReadiness.HeadChecks.Contexts, mergewindow.GitHubCheckEvidence{
				Name: checknames.MergeBotCheck, App: actionsApp, Run: 42, State: "COMPLETED", Conclusion: "FAILURE",
			})
		}, mergebot.LeftOut{Reason: mergebot.LeftOutCheckNotPassed, Check: checknames.MergeBotCheck}},
		{"an UNKNOWN mergeable answer", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.GitHubReadiness.Conflict = mergewindow.MergeableUnknown
		}, mergebot.LeftOut{Reason: mergebot.LeftOutFactNotRead, Fact: "mergeable"}},
		{"a CONFLICTING mergeable answer", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.GitHubReadiness.Conflict = mergewindow.MergeableConflicting
		}, mergebot.LeftOut{Reason: mergebot.LeftOutNotMergeable}},
		{"its checks were read at an older head", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.GitHubReadiness.HeadChecks.Commit = old
		}, mergebot.LeftOut{Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactChecks}},
		{"its checks were not read", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.GitHubReadiness.HeadChecks = nil
		}, mergebot.LeftOut{Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactChecks}},
		{"its state was not read at its head", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.GitHubReadiness.Head = old
		}, mergebot.LeftOut{Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactState}},
		{"its reviews were not read", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.GitHubReadiness.Review = ""
		}, mergebot.LeftOut{Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactReviews}},
		{"GitHub approved under a code-owner rule", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.GitHubReadiness.Rules.Reviews.CodeOwners = true
		}, mergebot.LeftOut{}},
		{"GitHub still requires a code-owner review", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.GitHubReadiness.Rules.Reviews.CodeOwners = true
			p.GitHubReadiness.Review = "REVIEW_REQUIRED"
		}, mergebot.LeftOut{Reason: mergebot.LeftOutNotApproved}},
		{"GitHub approved under a last-push review rule", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.GitHubReadiness.Rules.Reviews.LastPushApproval = true
		}, mergebot.LeftOut{}},
		{"its queue place was not read", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.Unread = []string{mergewindow.UnreadQueue}
		}, mergebot.LeftOut{Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactQueue}},
		{"its rank was not read", func(p *mergewindow.PullRequest, _ *mergebot.Input) {
			p.Rank = mergewindow.DeliveryRank{Unread: "the Dispatch issue of #7"}
		}, mergebot.LeftOut{Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactRank}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			in := botInput([]mergewindow.PullRequest{readyPull(7, 1)}, 50)
			row.change(&in.Snapshot.PullRequests[0], &in)
			g := mergebot.Build(in)
			if row.want == (mergebot.LeftOut{}) {
				if members := botMembers(g); len(members) != 1 || members[0] != 7 || len(g.LeftOut) != 0 {
					t.Fatalf("the group holds %v and leaves out %+v, want #7 and nothing left out", members, g.LeftOut)
				}
				return
			}
			want := row.want
			want.Number, want.Head, want.Rank = 7, in.Snapshot.PullRequests[0].Head, in.Snapshot.PullRequests[0].Rank
			requireLeftOut(t, g, want)
		})
	}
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

// TestMergeBotReadyRecordsEveryCodeOnce checks a fixed, test-owned set of exact omitted rows,
// including each row's reason, check, fact, dependency and delivery rank. Changing the reason
// enum does not add a test case to this fixture.
func TestMergeBotReadyRecordsEveryCodeOnce(t *testing.T) {
	t.Parallel()
	var prs []mergewindow.PullRequest
	for number := 1; number <= 11; number++ {
		prs = append(prs, readyPull(number, 1))
	}
	broken := map[int]func(*mergewindow.PullRequest){
		21: func(p *mergewindow.PullRequest) { p.GitHubReadiness.Review = "REVIEW_REQUIRED" },
		22: func(p *mergewindow.PullRequest) { removeObservedCheck(p, mergebot.CIOKCheck) },
		23: func(p *mergewindow.PullRequest) { removeObservedCheck(p, "legion-verdict") },
		24: func(p *mergewindow.PullRequest) { p.GitHubReadiness.Conflict = mergewindow.MergeableConflicting },
		25: func(*mergewindow.PullRequest) {},
		26: func(p *mergewindow.PullRequest) { p.Draft = true },
		27: func(*mergewindow.PullRequest) {},
		28: func(*mergewindow.PullRequest) {},
		29: func(*mergewindow.PullRequest) {},
		30: func(*mergewindow.PullRequest) {},
		31: func(p *mergewindow.PullRequest) { p.GitHubReadiness.Review = "" },
	}
	for number := 21; number <= 31; number++ {
		p := readyPull(number, 2)
		broken[number](&p)
		prs = append(prs, p)
	}
	in := botInput(prs, 10)
	kinds := map[int]mergewindow.VerdictKind{25: mergewindow.Held, 28: mergewindow.WaitsForLayer,
		29: mergewindow.WaitsForCap, 30: mergewindow.NotJudged}
	for i, a := range in.Evaluation.Admissions {
		if kind, ok := kinds[a.Number]; ok {
			in.Evaluation.Admissions[i].Kind = kind
		}
	}
	in.Results[27] = acceptedIssueResults("c-ready")
	in.Evaluation.Heads = append(in.Evaluation.Heads, mergewindow.HeadVerdict{Head: botHead(28),
		PullRequests: []mergewindow.PullRequestVerdict{{Number: 28, Kind: mergewindow.WaitsForLayer, LowerLayer: 41}}})
	g := mergebot.Build(in)
	rank := func(number int) mergewindow.DeliveryRank {
		for _, p := range in.Snapshot.PullRequests {
			if p.Number == number {
				return p.Rank
			}
		}
		t.Fatalf("no #%d", number)
		return mergewindow.DeliveryRank{}
	}
	want := []mergebot.LeftOut{
		{Number: 11, Reason: mergebot.LeftOutBeyondSize},
		{Number: 21, Reason: mergebot.LeftOutNotApproved},
		{Number: 22, Reason: mergebot.LeftOutCIOKNotPassed},
		{Number: 23, Reason: mergebot.LeftOutCheckNotPassed, Check: "legion-verdict"},
		{Number: 24, Reason: mergebot.LeftOutNotMergeable},
		{Number: 26, Reason: mergebot.LeftOutDraft},
		{Number: 27, Reason: mergebot.LeftOutIssueResultsNotPassed},
		{Number: 31, Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactReviews},
		{Number: 25, Reason: mergebot.LeftOutHeld},
		{Number: 28, Reason: mergebot.LeftOutWaitsForLayer, Behind: 41},
		{Number: 29, Reason: mergebot.LeftOutWaitsForCap},
		{Number: 30, Reason: mergebot.LeftOutNotJudged},
	}
	for i := range want {
		want[i].Rank, want[i].Head = rank(want[i].Number), botHead(want[i].Number)
	}
	if !leftOutEqual(g.LeftOut, want) {
		t.Fatalf("the group leaves out\n%v\nwant\n%v", leftOutText(g.LeftOut), leftOutText(want))
	}
}

func TestMergeBotUsesGitHubRequiredChecksRatherThanTheWindowsApprovalCheck(t *testing.T) {
	t.Parallel()
	const approval = "dispatch-approval"
	for _, row := range []struct {
		name   string
		change func(*mergewindow.PullRequest)
		want   mergebot.LeftOut
	}{
		{"trusted check at the head without reviews", func(*mergewindow.PullRequest) {}, mergebot.LeftOut{}},
		{"another App", func(p *mergewindow.PullRequest) { observedCheck(p, approval).App = 8 },
			mergebot.LeftOut{Reason: mergebot.LeftOutCheckNotPassed, Check: approval}},
		{"another head", func(p *mergewindow.PullRequest) { p.GitHubReadiness.HeadChecks.Commit = "old" },
			mergebot.LeftOut{Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactChecks}},
		{"approval check unread", func(p *mergewindow.PullRequest) { p.GitHubReadiness.HeadChecks = nil },
			mergebot.LeftOut{Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactChecks}},
		{"approval check still running", func(p *mergewindow.PullRequest) {
			check := observedCheck(p, approval)
			check.State, check.Conclusion = "IN_PROGRESS", ""
		}, mergebot.LeftOut{Reason: mergebot.LeftOutCheckNotPassed, Check: approval}},
		{"neutral approval check", func(p *mergewindow.PullRequest) {
			observedCheck(p, approval).Conclusion = "NEUTRAL"
		}, mergebot.LeftOut{}},
		{"window accepted a neutral ci-ok", func(p *mergewindow.PullRequest) {
			observedCheck(p, mergebot.CIOKCheck).Conclusion = "NEUTRAL"
		}, mergebot.LeftOut{}},
		{"window accepted a skipped required check", func(p *mergewindow.PullRequest) {
			observedCheck(p, "legion-verdict").Conclusion = "SKIPPED"
		}, mergebot.LeftOut{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			in := botInput([]mergewindow.PullRequest{readyPull(7, 1)}, 50)
			p := &in.Snapshot.PullRequests[0]
			o := p.GitHubReadiness
			o.Review, o.Rules.Reviews = "NONE", mergewindow.ReviewRules{}
			o.Rules.Required = append(o.Rules.Required, approval)
			o.Rules.Checks.CheckApps[approval] = []int64{7}
			o.HeadChecks.Contexts = append(o.HeadChecks.Contexts, mergewindow.GitHubCheckEvidence{
				Name: approval, App: 7, Run: 41, State: "COMPLETED", Conclusion: "SUCCESS",
			})
			row.change(p)
			g := mergebot.Build(in)
			if row.want == (mergebot.LeftOut{}) {
				if members := botMembers(g); len(members) != 1 || members[0] != 7 || len(g.LeftOut) != 0 {
					t.Fatalf("the group holds %v and leaves out %+v, want #7 with no reviews", members, g.LeftOut)
				}
				return
			}
			want := row.want
			want.Number, want.Head, want.Rank = 7, p.Head, p.Rank
			requireLeftOut(t, g, want)
		})
	}
}

func TestMergeBotReadyRequiresEveryRulesetCheckAtTheHead(t *testing.T) {
	pull := readyPull(7, 1)
	pull.GitHubReadiness.Rules.Required = []string{"ci-ok", "pr-title"}
	removeObservedCheck(&pull, "pr-title")
	read := func() mergebot.Readiness {
		return mergebot.Ready(pull, freeAdmission(pull), acceptedIssueResults(), botBranch, botBaseSHA, 0)
	}
	if got := read(); got.Reason != mergebot.LeftOutCheckNotPassed || got.Check != "pr-title" {
		t.Fatalf("missing pr-title: got %+v", got)
	}
	setRequiredGitHubCheck(&pull, "pr-title", "SUCCESS")
	if got := read(); !got.Ready {
		t.Fatalf("every ruleset check passed: got %+v", got)
	}
	pull.GitHubReadiness.Rules.Required = nil
	if got := read(); !got.Ready {
		t.Fatalf("a complete rules read with no checks asks none: got %+v", got)
	}
}

func TestReadyRefusesAnUnreadDefaultBranch(t *testing.T) {
	pull := readyPull(7, 1)
	pull.GitHubReadiness = &mergewindow.GitHubReadiness{
		Head: pull.Head, BaseRef: botBranch, Base: botBaseSHA, Review: "APPROVED", Conflict: mergewindow.MergeableYes,
		Rules: &mergewindow.GitHubReadinessRules{Ref: botBranch, Checks: mergewindow.BranchRules{Read: true}},
	}
	if got := mergebot.Ready(pull, freeAdmission(pull), mergebot.IssueResults{Read: true}, "", botBaseSHA, 0); got.Reason != mergebot.LeftOutFactNotRead || got.Fact != "default_branch" {
		t.Fatalf("unread default branch: got %+v", got)
	}
	if got := mergebot.Ready(pull, freeAdmission(pull), acceptedIssueResults(), botBranch, botBaseSHA, 0); !got.Ready {
		t.Fatalf("known default branch: got %+v", got)
	}
}

func TestMergeBotReadyRequiresAcceptanceForEveryClaimedPullRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		claimed bool
		results mergebot.IssueResults
		want    mergebot.Readiness
	}{
		{"no_steps_no_acceptance", true, mergebot.IssueResults{Read: true}, mergebot.Readiness{Reason: mergebot.LeftOutIssueAcceptanceNotPassed}},
		{"no_steps_with_acceptance", true, mergebot.IssueResults{Read: true, AcceptanceRequired: true, AcceptancePassed: true}, mergebot.Readiness{Ready: true}},
		{"a_plan_pass_without_a_per_pr_read", true, mergebot.IssueResults{Read: true, AcceptancePassed: true}, mergebot.Readiness{Reason: mergebot.LeftOutIssueAcceptanceNotPassed}},
		{"wrong_pull_request", true, mergebot.IssueResults{Read: true, AcceptanceRequired: true}, mergebot.Readiness{Reason: mergebot.LeftOutIssueAcceptanceNotPassed}},
		{"complete_attribution_without_an_issue", false, mergebot.IssueResults{Read: true}, mergebot.Readiness{Ready: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pull := readyPull(7, 1)
			pull.Rank.HasIssue = tc.claimed
			if !tc.claimed {
				pull.Rank.IssueKey = ""
			}
			if got := mergebot.Ready(pull, freeAdmission(pull), tc.results, botBranch, botBaseSHA, 0); got != tc.want {
				t.Fatalf("claimed=%t, gate=%+v: readiness=%+v, want %+v", tc.claimed, tc.results, got, tc.want)
			}
		})
	}
}

// A check that fails only because Dispatch's CI record holds no row of the head is a fact the bot
// could not read; a check whose record holds a failure is not passed, also beside a missing one.
func TestMergeBotReadyReadsAMissingCIRecordAsNotRead(t *testing.T) {
	t.Parallel()
	accepted := func(failing, noRecord []string) mergebot.IssueResults {
		return mergebot.IssueResults{Read: true, AcceptanceRequired: true, AcceptancePassed: true, Failing: failing, RecordUndecided: noRecord}
	}
	for _, tc := range []struct {
		name    string
		results mergebot.IssueResults
		want    mergebot.Readiness
	}{
		{"no_record", accepted([]string{"c1"}, []string{"c1"}), mergebot.Readiness{Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactChecks}},
		{"failing_record", accepted([]string{"c1"}, nil), mergebot.Readiness{Reason: mergebot.LeftOutIssueResultsNotPassed}},
		{"failing_record_beside_no_record", accepted([]string{"c1", "c2"}, []string{"c1"}), mergebot.Readiness{Reason: mergebot.LeftOutIssueResultsNotPassed}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pull := readyPull(7, 1)
			if got := mergebot.Ready(pull, freeAdmission(pull), tc.results, botBranch, botBaseSHA, 0); got != tc.want {
				t.Fatalf("gate=%+v: readiness=%+v, want %+v", tc.results, got, tc.want)
			}
		})
	}
}
