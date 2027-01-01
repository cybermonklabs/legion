//go:build testhooks

package mergebot_test

import (
	"testing"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

type reviewsRow struct {
	name   string
	change func(*mergewindow.PullRequest)
	want   mergebot.LeftOut
}

func runReviewsRows(t *testing.T, rows []reviewsRow) {
	t.Helper()
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			p := readyPull(7, 1)
			row.change(&p)
			in := botInput([]mergewindow.PullRequest{p}, 50)
			s := &in.Snapshot
			s.Bot = &mergewindow.BotFacts{}
			evaluation := mergewindow.Evaluate(*s, nil)
			free := row.want == (mergebot.LeftOut{})
			if free && (len(evaluation.Admissions) != 1 || evaluation.Admissions[0].Kind != mergewindow.Free) ||
				!free && len(evaluation.Admissions) != 0 {
				t.Fatalf("the window admits %+v; want free=%t", evaluation.Admissions, free)
			}
			g := mergebot.Build(in)
			if free {
				if members := botMembers(g); len(members) != 1 || members[0] != 7 || len(g.LeftOut) != 0 {
					t.Fatalf("the group holds %v and leaves out %+v, want #7 and nothing left out", members, g.LeftOut)
				}
				return
			}
			want := row.want
			want.Number, want.Head, want.Rank = 7, s.PullRequests[0].Head, s.PullRequests[0].Rank
			requireLeftOut(t, g, want)
		})
	}
}

func observedReview(rules mergewindow.ReviewRules, decision string) func(*mergewindow.PullRequest) {
	return func(p *mergewindow.PullRequest) {
		p.GitHubReadiness.Rules.Reviews, p.GitHubReadiness.Review = rules, decision
	}
}

// GitHub's decision controls a pull request subject to a code-owner review rule.
func TestMergeBotReadyRequiresTheCodeOwnersApproval(t *testing.T) {
	t.Parallel()
	rules := mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}
	runReviewsRows(t, []reviewsRow{
		{"GitHub requires a review", observedReview(rules, "REVIEW_REQUIRED"),
			mergebot.LeftOut{Reason: mergebot.LeftOutNotApproved}},
		{"GitHub reports approval", observedReview(rules, "APPROVED"), mergebot.LeftOut{}},
		{"GitHub still approves after a push", func(p *mergewindow.PullRequest) {
			observeAfterPush(p)
			observedReview(rules, "APPROVED")(p)
		}, mergebot.LeftOut{}},
		{"GitHub's review decision was not read", observedReview(rules, ""),
			mergebot.LeftOut{Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactReviews}},
		{"GitHub reports approval but a required check failed", func(p *mergewindow.PullRequest) {
			p.GitHubReadiness.Rules.Reviews = rules
			observedCheck(p, "legion-verdict").Conclusion = "FAILURE"
		}, mergebot.LeftOut{Reason: mergebot.LeftOutCheckNotPassed, Check: "legion-verdict"}},
	})
	// R1 leaves the window's own check out of readiness, whoever reads it: the window posts Legion
	// merge order from Dispatch's App (Producer.DispatchApp), so a rule that takes it from that App
	// alone holds nothing for the bot either. A check of that name pinned to another App counts.
	t.Run("a required check named Legion merge order with no run at its head", func(t *testing.T) {
		p := readyPull(7, 1)
		o := p.GitHubReadiness
		const windowApp = 7
		o.Rules.Required = append(o.Rules.Required, checknames.MergeOrderCheck)
		o.Rules.Checks.CheckApps[checknames.MergeOrderCheck] = []int64{windowApp}
		if got := mergewindow.WindowReadiness(p, botBaseSHA, mergewindow.AdmissionProducer{App: windowApp, Check: checknames.MergeOrderCheck}, mergewindow.BranchRulesAdmission); !got.Ready {
			t.Fatalf("the window did not exempt its own pinned check: %+v", got)
		}
		in := botInput([]mergewindow.PullRequest{p}, 50)
		in.Snapshot.Producer.DispatchApp = windowApp
		g := mergebot.Build(in)
		if members := botMembers(g); len(members) != 1 || members[0] != 7 || len(g.LeftOut) != 0 {
			t.Fatalf("the group holds %v and leaves out %+v, want #7: the window's own check holds nothing", members, g.LeftOut)
		}
		o.Rules.Checks.CheckApps[checknames.MergeOrderCheck] = []int64{windowApp + 1}
		in = botInput([]mergewindow.PullRequest{p}, 50)
		in.Snapshot.Producer.DispatchApp = windowApp
		requireLeftOut(t, mergebot.Build(in), mergebot.LeftOut{Number: 7, Head: p.Head, Rank: p.Rank,
			Reason: mergebot.LeftOutCheckNotPassed, Check: checknames.MergeOrderCheck})
	})
}

// The review decision carries GitHub's answer for each kind of effective rule.
func TestMergeBotReadyHoldsEveryReviewRule(t *testing.T) {
	t.Parallel()
	withPassingApprovalCheck := func(rules mergewindow.ReviewRules, decision string) func(*mergewindow.PullRequest) {
		return func(p *mergewindow.PullRequest) {
			observedReview(rules, decision)(p)
			o := p.GitHubReadiness
			const check = "dispatch-approval"
			o.Rules.Required = append(o.Rules.Required, check)
			o.Rules.Checks.CheckApps[check] = []int64{7}
			o.HeadChecks.Contexts = append(o.HeadChecks.Contexts, mergewindow.GitHubCheckEvidence{
				Name: check, App: 7, Run: 41, State: "COMPLETED", Conclusion: "SUCCESS",
			})
		}
	}
	runReviewsRows(t, []reviewsRow{
		{"GitHub still requires reviews when two are required", observedReview(mergewindow.ReviewRules{Approvals: 2}, "REVIEW_REQUIRED"), mergebot.LeftOut{Reason: mergebot.LeftOutNotApproved}},
		{"GitHub reports changes requested", observedReview(mergewindow.ReviewRules{Approvals: 1}, "CHANGES_REQUESTED"), mergebot.LeftOut{Reason: mergebot.LeftOutNotApproved}},
		{"GitHub reports approval", observedReview(mergewindow.ReviewRules{Approvals: 1}, "APPROVED"), mergebot.LeftOut{}},
		{"the review rules not read", func(p *mergewindow.PullRequest) {
			p.GitHubReadiness.Rules = nil
		}, mergebot.LeftOut{Reason: mergebot.LeftOutFactNotRead, Fact: mergewindow.UnreadReviewRules}},
		{"the review rules not read and a required check failed", func(p *mergewindow.PullRequest) {
			observedCheck(p, "legion-verdict").Conclusion = "FAILURE"
			p.GitHubReadiness.Rules = nil
		}, mergebot.LeftOut{Reason: mergebot.LeftOutFactNotRead, Fact: mergewindow.UnreadReviewRules}},
		{"required reviewers required", observedReview(mergewindow.ReviewRules{Approvals: 1, RequiredReviewers: true}, "REVIEW_REQUIRED"), mergebot.LeftOut{Reason: mergebot.LeftOutNotApproved}},
		{"GitHub approves when two reviews are required", observedReview(mergewindow.ReviewRules{Approvals: 2}, "APPROVED"), mergebot.LeftOut{}},
		{"GitHub still approves after a push when two reviews are required", func(p *mergewindow.PullRequest) {
			observeAfterPush(p)
			observedReview(mergewindow.ReviewRules{Approvals: 2}, "APPROVED")(p)
		}, mergebot.LeftOut{}},
		{"the last push approval required", observedReview(mergewindow.ReviewRules{Approvals: 1, LastPushApproval: true}, "REVIEW_REQUIRED"), mergebot.LeftOut{Reason: mergebot.LeftOutNotApproved}},
		{"thread resolution required", observedReview(mergewindow.ReviewRules{Approvals: 1, ThreadResolution: true}, "REVIEW_REQUIRED"), mergebot.LeftOut{Reason: mergebot.LeftOutNotApproved}},
		{"a passing approval check with no general review required", withPassingApprovalCheck(mergewindow.ReviewRules{}, "NONE"), mergebot.LeftOut{}},
		{"a passing approval check cannot replace a required review", withPassingApprovalCheck(mergewindow.ReviewRules{Approvals: 1}, "REVIEW_REQUIRED"), mergebot.LeftOut{Reason: mergebot.LeftOutNotApproved}},
		{"a passing approval check cannot replace a required code-owner review", withPassingApprovalCheck(mergewindow.ReviewRules{CodeOwners: true}, "REVIEW_REQUIRED"), mergebot.LeftOut{Reason: mergebot.LeftOutNotApproved}},
	})
}
