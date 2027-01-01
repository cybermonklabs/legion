//go:build testhooks

package mergebot_test

import (
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/checknames"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergebot"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
)

// legionCodeOwners is cybermonklabs/legion's .github/CODEOWNERS as read on 2026-12-17.
const legionCodeOwners = "**/AGENTS.md @sjawhar\n**/ARCHITECTURE.md @sjawhar\n**/CLAUDE.md @sjawhar\n**/SKILL.md @sjawhar\nskills/ @sjawhar\n"

// reviewsRow is one case of the review rules through the real path from the window's admission
// list to the bot: change edits #7, ready by every other fact, and the snapshot the window judges;
// want is the record of #7 left out, its number and rank aside, the zero value #7 taken, and
// notAdmitted #7 neither taken nor recorded, since the window, which may hold it, admits it not.
type reviewsRow struct {
	name   string
	change func(*mergewindow.PullRequest, *mergewindow.Snapshot)
	want   mergebot.LeftOut
}

// notAdmitted is a reviewsRow's want for a pull request whose readiness the window could not read:
// it judges the pull request Not judged, which may hold others, and admits it to no group.
var notAdmitted = mergebot.LeftOut{Reason: "not admitted"}

// runReviewsRows builds, for each row, the window's evaluation of a snapshot holding #7 alone and
// the bot's group from that evaluation's admission list, and requires the row's answer.
func runReviewsRows(t *testing.T, rows []reviewsRow) {
	t.Helper()
	for _, row := range rows {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := mergewindow.Snapshot{Repo: botRepo, DefaultBranch: botBranch, BaseSHA: botBaseSHA,
				RequiredChecks: botRequired, PullRequests: []mergewindow.PullRequest{readyPull(7, 1)}}
			row.change(&s.PullRequests[0], &s)
			evaluation := mergewindow.Evaluate(s, nil)
			g := mergebot.Build(mergebot.Input{Repo: botRepo, Now: botPassAt, Mode: mergebot.ModePrint, Snapshot: s, Evaluation: evaluation,
				Results: map[int]mergebot.IssueResults{7: {Read: true}}, Size: 50})
			if row.want == notAdmitted {
				if len(g.Members) != 0 || len(g.LeftOut) != 0 || len(evaluation.Admissions) != 0 {
					t.Fatalf("the window admits %+v and the group holds %v and leaves out %+v, want no admission and neither", evaluation.Admissions, botMembers(g), g.LeftOut)
				}
				return
			}
			if row.want == (mergebot.LeftOut{}) {
				if members := botMembers(g); len(members) != 1 || members[0] != 7 || len(g.LeftOut) != 0 {
					t.Fatalf("the group holds %v and leaves out %+v, want #7 and nothing left out; the window admits %+v", members, g.LeftOut, evaluation.Admissions)
				}
				return
			}
			want := row.want
			want.Number, want.Head, want.Rank = 7, s.PullRequests[0].Head, s.PullRequests[0].Rank
			requireLeftOut(t, g, want)
		})
	}
}

// ownedBy makes #7 a change to skills/x/SKILL.md under ruleset 12331919's review rule, one
// approval and a code owner's, with the CODEOWNERS file codeOwners, GitHub's review decision
// decision at its head ("" for none read), and approvals as its standing approvals.
func ownedBy(codeOwners, decision string, approvals ...mergewindow.Approval) func(*mergewindow.PullRequest, *mergewindow.Snapshot) {
	return func(p *mergewindow.PullRequest, _ *mergewindow.Snapshot) {
		p.ReviewRules = mergewindow.ReviewRules{Approvals: 1, CodeOwners: true}
		p.CodeOwners = mergewindow.ParseCodeOwners(codeOwners).Sets([]string{"skills/x/SKILL.md"})
		p.ReviewDecision = decision
		p.Approvals = approvals
	}
}

// approvalBy is reviewer's standing approval of commit.
func approvalBy(reviewer, commit string) mergewindow.Approval {
	return mergewindow.Approval{Reviewer: reviewer, Commit: commit, At: botPassAt.Add(-30 * time.Minute)}
}

// A change to a file the base's CODEOWNERS file gives an owner joins a group only with a standing
// approval of one of that file's owners, of its head or of an earlier head, whatever commits
// followed it, as GitHub counts it. For a file a team owns, whose members the window does not
// read, GitHub's review decision at the head answers: APPROVED joins, any other leaves it out, and
// none read leaves it unread. An unreadable CODEOWNERS file leaves the pull request out, and a
// required check named Legion merge order, the window's check by its other name, is no head fact.
func TestMergeBotReadyRequiresTheCodeOwnersApproval(t *testing.T) {
	t.Parallel()
	const old = "head0000000000000000000000000000000old"
	const team = "skills/ @cybermonklabs/maintainers\n"
	head := botHead(7)
	runReviewsRows(t, []reviewsRow{
		{"approved at its head by a writer who owns nothing it changes", ownedBy(legionCodeOwners, "APPROVED", approvalBy("alice", head)),
			mergebot.LeftOut{Reason: mergebot.LeftOutNotApproved}},
		{"approved at its head by its owner", ownedBy(legionCodeOwners, "", approvalBy("sjawhar", head)), mergebot.LeftOut{}},
		{"its owner's approval of an earlier head followed by another commit", ownedBy(legionCodeOwners, "",
			approvalBy("alice", head), approvalBy("sjawhar", old)), mergebot.LeftOut{}},
		{"a team owner, GitHub's review decision approved", ownedBy(team, "APPROVED", approvalBy("bob", head)), mergebot.LeftOut{}},
		{"a team owner, GitHub's review decision review required", ownedBy(team, "REVIEW_REQUIRED", approvalBy("bob", head)),
			mergebot.LeftOut{Reason: mergebot.LeftOutNotApproved}},
		{"a team owner, GitHub's review decision not read", ownedBy(team, "", approvalBy("bob", head)), notAdmitted},
		{"an unreadable CODEOWNERS file", func(p *mergewindow.PullRequest, s *mergewindow.Snapshot) {
			ownedBy(legionCodeOwners, "", approvalBy("sjawhar", head))(p, s)
			p.CodeOwners, p.Unread = nil, []string{mergewindow.UnreadCodeOwners}
		}, notAdmitted},
		{"its code owners unread and a required check failed", func(p *mergewindow.PullRequest, s *mergewindow.Snapshot) {
			ownedBy(legionCodeOwners, "", approvalBy("sjawhar", head))(p, s)
			p.CodeOwners, p.Unread, p.FailedChecks = nil, []string{mergewindow.UnreadCodeOwners}, []string{"legion-verdict"}
		}, mergebot.LeftOut{Reason: mergebot.LeftOutCheckNotPassed, Check: "legion-verdict"}},
		{"a required check named Legion merge order with no run at its head", func(_ *mergewindow.PullRequest, s *mergewindow.Snapshot) {
			s.RequiredChecks = slices.Concat(botRequired, []string{checknames.MergeOrderCheck})
		}, mergebot.LeftOut{}},
	})
}

// The other review rules of the base hold too: as many standing approvals as the rules require,
// counted by reviewer, whichever head each approved; no writer's request for changes standing,
// which GitHub holds until that writer approves; and a parameter Ready does not enforce, which the
// rules turn on, leaves the pull request out as not read, in review mode the last push and thread
// rules, in check mode, where Ready reads no review, any review rule.
func TestMergeBotReadyHoldsEveryReviewRule(t *testing.T) {
	t.Parallel()
	head := botHead(7)
	rules := func(r mergewindow.ReviewRules, approvals ...mergewindow.Approval) func(*mergewindow.PullRequest, *mergewindow.Snapshot) {
		return func(p *mergewindow.PullRequest, _ *mergewindow.Snapshot) {
			p.ReviewRules = r
			if len(approvals) > 0 {
				p.Approvals = approvals
			}
		}
	}
	checkMode := func(r mergewindow.ReviewRules) func(*mergewindow.PullRequest, *mergewindow.Snapshot) {
		return func(p *mergewindow.PullRequest, s *mergewindow.Snapshot) {
			s.RequiredChecks = append(append([]string{}, botRequired...), "dispatch-approval")
			s.ApprovalCheck = mergewindow.ApprovalCheck{Name: "dispatch-approval", AppID: 7}
			p.Approvals, p.ReviewRules = nil, r
			p.PassedChecks = append(append([]string{}, p.PassedChecks...), "dispatch-approval")
			p.SuccessfulChecks = append(append([]string{}, p.SuccessfulChecks...), "dispatch-approval")
			p.ApprovalCheck = &mergewindow.ApprovalCheckRun{Head: p.Head, AppID: 7, ID: 1, Conclusion: "success", CompletedAt: botPassAt.Add(-30 * time.Minute)}
		}
	}
	runReviewsRows(t, []reviewsRow{
		{"two approvals required and one stands", rules(mergewindow.ReviewRules{Approvals: 2}), mergebot.LeftOut{Reason: mergebot.LeftOutNotApproved}},
		{"a writer's request for changes stands beside an approval", func(p *mergewindow.PullRequest, _ *mergewindow.Snapshot) {
			p.ReviewRules, p.ChangesRequested = mergewindow.ReviewRules{Approvals: 1}, []string{"bob"}
		}, mergebot.LeftOut{Reason: mergebot.LeftOutNotApproved}},
		{"no request for changes stands", func(p *mergewindow.PullRequest, _ *mergewindow.Snapshot) {
			p.ReviewRules, p.ChangesRequested = mergewindow.ReviewRules{Approvals: 1}, nil
		}, mergebot.LeftOut{}},
		{"the review rules not read", func(p *mergewindow.PullRequest, _ *mergewindow.Snapshot) {
			p.Unread = []string{mergewindow.UnreadReviewRules}
		}, notAdmitted},
		{"the review rules not read and a required check failed", func(p *mergewindow.PullRequest, _ *mergewindow.Snapshot) {
			p.Unread, p.FailedChecks = []string{mergewindow.UnreadReviewRules}, []string{"legion-verdict"}
		}, mergebot.LeftOut{Reason: mergebot.LeftOutCheckNotPassed, Check: "legion-verdict"}},
		{"required reviewers required", rules(mergewindow.ReviewRules{Approvals: 1, RequiredReviewers: true}), notAdmitted},
		{"two approvals required and two stand", rules(mergewindow.ReviewRules{Approvals: 2},
			approvalBy("alice", head), approvalBy("bob", head)), mergebot.LeftOut{}},
		{"two approvals required and one of two approved an earlier head", rules(mergewindow.ReviewRules{Approvals: 2},
			approvalBy("alice", head), approvalBy("bob", "head0000000000000000000000000000000old")), mergebot.LeftOut{}},
		{"two approvals required and both by one reviewer", rules(mergewindow.ReviewRules{Approvals: 2},
			approvalBy("alice", head), approvalBy("Alice", "head0000000000000000000000000000000old")), mergebot.LeftOut{Reason: mergebot.LeftOutNotApproved}},
		{"the last push approval required", rules(mergewindow.ReviewRules{Approvals: 1, LastPushApproval: true}), notAdmitted},
		{"thread resolution required", rules(mergewindow.ReviewRules{Approvals: 1, ThreadResolution: true}), notAdmitted},
		{"check mode with no review rule", checkMode(mergewindow.ReviewRules{}), mergebot.LeftOut{}},
		{"check mode under an approval rule", checkMode(mergewindow.ReviewRules{Approvals: 1}), notAdmitted},
		{"check mode under a code owner rule", checkMode(mergewindow.ReviewRules{CodeOwners: true}), notAdmitted},
	})
}
