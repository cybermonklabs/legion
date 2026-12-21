package mergebot_test

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// A reviewsRow changes one ready pull request. The window filters the same
// observation that the bot rechecks when an earlier evaluation freed the head.
type reviewsRow struct {
	name   string
	change func(*mergewindow.PullRequest, *mergewindow.Snapshot)
	want   mergebot.LeftOut
}

// runReviewsRows checks both sides of admission: what the window lists from the
// current observation, and what the bot does if an earlier pass freed the head.
func runReviewsRows(t *testing.T, rows []reviewsRow) {
	t.Helper()
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			in := botInput([]mergewindow.PullRequest{readyPull(7, 1)}, 50)
			s := &in.Snapshot
			s.Bot = &mergewindow.BotFacts{}
			row.change(&s.PullRequests[0], s)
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

func observedReview(rules mergewindow.ReviewRules, decision string, approvals ...mergewindow.Approval) func(*mergewindow.PullRequest, *mergewindow.Snapshot) {
	return func(p *mergewindow.PullRequest, _ *mergewindow.Snapshot) {
		p.GitHubReadiness.Rules.Reviews, p.GitHubReadiness.Review = rules, decision
		if approvals != nil {
			p.Approvals = approvals
		}
	}
}

func approvalBy(reviewer, commit string) mergewindow.Approval {
	return mergewindow.Approval{Reviewer: reviewer, Commit: commit, At: botPassAt}
}

// GitHub's review decision, not the locally parsed owners or counted reviews,
// decides whether a required code-owner review passes.
func TestMergeBotReadyRequiresTheCodeOwnersApproval(t *testing.T) {
	t.Parallel()
	const old = "head0000000000000000000000000000000old"
	rules := mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}
	head := botHead(7)
	runReviewsRows(t, []reviewsRow{
		{"approved at its head by a writer who owns nothing it changes", observedReview(rules, "REVIEW_REQUIRED", approvalBy("alice", head)),
			mergebot.LeftOut{Reason: mergebot.LeftOutNotApproved}},
		{"approved at its head by its owner", observedReview(rules, "APPROVED"), mergebot.LeftOut{}},
		{"its owner's approval of an earlier head followed by another commit", func(p *mergewindow.PullRequest, s *mergewindow.Snapshot) {
			observedReview(rules, "APPROVED", approvalBy("sjawhar", old))(p, s)
			p.ChangesRequested = []string{"stale-local-review"}
		}, mergebot.LeftOut{}},
		{"a team owner, GitHub's review decision approved", observedReview(rules, "APPROVED"), mergebot.LeftOut{}},
		{"a team owner, GitHub's review decision review required", observedReview(rules, "REVIEW_REQUIRED", approvalBy("bob", head)),
			mergebot.LeftOut{Reason: mergebot.LeftOutNotApproved}},
		{"a team owner, GitHub's review decision not read", observedReview(rules, "", approvalBy("bob", head)),
			mergebot.LeftOut{Reason: mergebot.LeftOutFactNotRead, Fact: mergebot.LeftOutFactReviews}},
		{"an unreadable CODEOWNERS file", func(p *mergewindow.PullRequest, _ *mergewindow.Snapshot) {
			p.GitHubReadiness.Rules.Reviews = rules
			p.ReviewRules, p.Unread = rules, []string{mergewindow.UnreadCodeOwners}
		}, mergebot.LeftOut{}},
		{"its code owners unread and a required check failed", func(p *mergewindow.PullRequest, _ *mergewindow.Snapshot) {
			p.GitHubReadiness.Rules.Reviews = rules
			p.ReviewRules, p.Unread = rules, []string{mergewindow.UnreadCodeOwners}
			observedCheck(p, "legion-verdict").Conclusion = "FAILURE"
		}, mergebot.LeftOut{Reason: mergebot.LeftOutCheckNotPassed, Check: "legion-verdict"}},
	})
	t.Run("a required check named Legion merge order with no run at its head", func(t *testing.T) {
		p := readyPull(7, 1)
		o := p.GitHubReadiness
		const windowApp = 7
		o.Rules.Required = append(o.Rules.Required, mergewindow.OrderCheckRunName)
		o.Rules.Checks.CheckApps[mergewindow.OrderCheckRunName] = []int64{windowApp}
		if got := mergewindow.WindowReadiness(p, botBaseSHA, mergewindow.AdmissionProducer{App: windowApp, Check: mergewindow.OrderCheckRunName}); !got.Ready {
			t.Fatalf("the window did not exempt its own pinned check: %+v", got)
		}
		in := botInput([]mergewindow.PullRequest{p}, 50)
		requireLeftOut(t, mergebot.Build(in), mergebot.LeftOut{Number: 7, Head: p.Head, Rank: p.Rank,
			Reason: mergebot.LeftOutCheckNotPassed, Check: mergewindow.OrderCheckRunName})
	})
}

// The review decision carries GitHub's answer for each kind of effective rule.
func TestMergeBotReadyHoldsEveryReviewRule(t *testing.T) {
	t.Parallel()
	head := botHead(7)
	checkMode := func(rules mergewindow.ReviewRules, decision string) func(*mergewindow.PullRequest, *mergewindow.Snapshot) {
		return func(p *mergewindow.PullRequest, s *mergewindow.Snapshot) {
			if decision == "REVIEW_REQUIRED" {
				// A passing local approval check cannot override GitHub's review decision.
				p.ApprovalCheck = &mergewindow.ApprovalCheckRun{Head: p.Head, AppID: 7, ID: 1, Conclusion: "success", CompletedAt: botPassAt}
			}
			observedReview(rules, decision)(p, s)
		}
	}
	runReviewsRows(t, []reviewsRow{
		{"two approvals required and one stands", observedReview(mergewindow.ReviewRules{Approvals: 2}, "REVIEW_REQUIRED"), mergebot.LeftOut{Reason: mergebot.LeftOutNotApproved}},
		{"a writer's request for changes stands beside an approval", observedReview(mergewindow.ReviewRules{Approvals: 1}, "CHANGES_REQUESTED", approvalBy("alice", head)), mergebot.LeftOut{Reason: mergebot.LeftOutNotApproved}},
		{"no request for changes stands", observedReview(mergewindow.ReviewRules{Approvals: 1}, "APPROVED"), mergebot.LeftOut{}},
		{"the review rules not read", func(p *mergewindow.PullRequest, _ *mergewindow.Snapshot) {
			p.GitHubReadiness.Rules = nil
		}, mergebot.LeftOut{Reason: mergebot.LeftOutFactNotRead, Fact: mergewindow.UnreadReviewRules}},
		{"the review rules not read and a required check failed", func(p *mergewindow.PullRequest, _ *mergewindow.Snapshot) {
			observedCheck(p, "legion-verdict").Conclusion = "FAILURE"
			p.GitHubReadiness.Rules = nil
		}, mergebot.LeftOut{Reason: mergebot.LeftOutFactNotRead, Fact: mergewindow.UnreadReviewRules}},
		{"required reviewers required", observedReview(mergewindow.ReviewRules{Approvals: 1, RequiredReviewers: true}, "REVIEW_REQUIRED"), mergebot.LeftOut{Reason: mergebot.LeftOutNotApproved}},
		{"two approvals required and two stand", observedReview(mergewindow.ReviewRules{Approvals: 2}, "APPROVED"), mergebot.LeftOut{}},
		{"two approvals required and one of two approved an earlier head", func(p *mergewindow.PullRequest, s *mergewindow.Snapshot) {
			rules := mergewindow.ReviewRules{Approvals: 2}
			p.ReviewRules = rules
			observedReview(rules, "APPROVED", approvalBy("bob", "head0000000000000000000000000000000old"))(p, s)
		}, mergebot.LeftOut{}},
		{"two approvals required and both by one reviewer", observedReview(mergewindow.ReviewRules{Approvals: 2}, "REVIEW_REQUIRED"), mergebot.LeftOut{Reason: mergebot.LeftOutNotApproved}},
		{"the last push approval required", observedReview(mergewindow.ReviewRules{Approvals: 1, LastPushApproval: true}, "REVIEW_REQUIRED"), mergebot.LeftOut{Reason: mergebot.LeftOutNotApproved}},
		{"thread resolution required", observedReview(mergewindow.ReviewRules{Approvals: 1, ThreadResolution: true}, "REVIEW_REQUIRED"), mergebot.LeftOut{Reason: mergebot.LeftOutNotApproved}},
		{"check mode with no review rule", checkMode(mergewindow.ReviewRules{}, "NONE"), mergebot.LeftOut{}},
		{"check mode under an approval rule", checkMode(mergewindow.ReviewRules{Approvals: 1}, "REVIEW_REQUIRED"), mergebot.LeftOut{Reason: mergebot.LeftOutNotApproved}},
		{"check mode under a code owner rule", checkMode(mergewindow.ReviewRules{CodeOwners: true}, "REVIEW_REQUIRED"), mergebot.LeftOut{Reason: mergebot.LeftOutNotApproved}},
	})
}
