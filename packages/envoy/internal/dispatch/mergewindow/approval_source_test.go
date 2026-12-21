package mergewindow

import (
	"testing"
	"time"
)

// R6, the approval source by repository: until the repository's rules require the deployment's
// approval check, approval is a standing approving review; from the step at which they require
// it, approval is only a passing run of that check by the configured App at the current head. In
// that mode an approving review alone, a run of the same name by another App and a run at an
// older head supply none, and no approval stands across a merge of the base: the check's writer
// posts the check at the resulting head. A queued pull request stays ready by its queue place in
// both modes. One row lists the approval check as passed in the CI view, by another App, and it
// still supplies no approval: the CI record keys runs by name with no App, so check mode reads the
// check only from PullRequest.ApprovalCheck.
func TestReadinessApprovalSource(t *testing.T) {
	t.Parallel()
	const head, older = "abcdef0123456789", "fedcba9876543210"
	approval := ApprovalCheck{Name: "dispatch-approval", AppID: 7}
	beforeCutover := []string{"ci-ok", CheckRunName}
	afterCutover := []string{"ci-ok", CheckRunName, approval.Name}
	reviewedAt, completedAt := time.Date(2026, 12, 7, 8, 0, 0, 0, time.UTC), time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)
	// reviewed is a standing approving review of commit.
	reviewed := func(commit string) []Approval {
		return []Approval{{Reviewer: "alice", Commit: commit, At: reviewedAt}}
	}
	// passed is a run of the approval check by app at commit that concluded success.
	passed := func(commit string, app int64) *ApprovalCheckRun {
		return &ApprovalCheckRun{Head: commit, AppID: app, ID: 41, Conclusion: "success", CompletedAt: completedAt}
	}
	noRun := Readiness{Reason: "no run of the approval check dispatch-approval by App 7 at abcdef0"}
	for _, row := range []struct {
		name     string
		required []string
		change   func(*PullRequest)
		want     Readiness
	}{
		{"review mode before cutover", beforeCutover, func(p *PullRequest) { p.Approvals = reviewed(head) },
			Readiness{Ready: true, Basis: "approved at abcdef0", Since: reviewedAt}},
		{"review mode before cutover, a review of an earlier head", beforeCutover, func(p *PullRequest) { p.Approvals = reviewed(older) },
			Readiness{Ready: true, Basis: "approved at fedcba9", Since: reviewedAt}},
		{"check mode current head check", afterCutover, func(p *PullRequest) { p.ApprovalCheck = passed(head, 7) },
			Readiness{Ready: true, Basis: "approval check dispatch-approval passed at abcdef0", Since: completedAt}},
		// The other App's run is in the CI view, which keys it by its name alone.
		{"check mode check of another app", afterCutover, func(p *PullRequest) {
			p.ApprovalCheck, p.PassedChecks = passed(head, 99), append(p.PassedChecks, approval.Name)
		}, noRun},
		{"check mode check of an older head", afterCutover, func(p *PullRequest) { p.ApprovalCheck = passed(older, 7) }, noRun},
		{"check mode review alone", afterCutover, func(p *PullRequest) { p.Approvals = reviewed(head) }, noRun},
		{"check mode queued", afterCutover, func(p *PullRequest) {
			p.Queued, p.QueueHead = true, head
			p.PassedChecks, p.FailedChecks = nil, []string{"ci-ok"}
		}, Readiness{Ready: true, Basis: "queued"}},
		// Head merged the base and resolved a conflict: the review of the earlier head would count
		// at Head in review mode, and the approval check passed there, but no check ran at Head.
		{"check mode conflict resolution", afterCutover, func(p *PullRequest) {
			p.Approvals, p.ApprovalCheck = reviewed(older), passed(older, 7)
		}, noRun},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := PullRequest{Number: 7, Head: head, FactsHead: head, BaseRef: "main", ChecksHead: head, PassedChecks: []string{"ci-ok"}}
			row.change(&p)
			got := Ready(p, row.required, approval)
			if got.Ready != row.want.Ready || got.Basis != row.want.Basis || got.Unread != row.want.Unread || got.Reason != row.want.Reason || !got.Since.Equal(row.want.Since) {
				t.Fatalf("Ready = %+v, want %+v", got, row.want)
			}
		})
	}
}

// In check mode an approval check that was not read answers Unread, naming it, whatever else the
// pull request holds; a run still in progress and one that concluded otherwise than success are
// settled refusals that name the check and how it stands at the head.
func TestReadinessApprovalCheckRun(t *testing.T) {
	t.Parallel()
	const head = "abcdef0123456789"
	approval := ApprovalCheck{Name: "dispatch-approval", AppID: 7}
	required := []string{"ci-ok", approval.Name}
	for _, row := range []struct {
		name   string
		change func(*PullRequest)
		want   Readiness
	}{
		{"not read", func(p *PullRequest) { p.Unread = []string{UnreadApprovalCheck} },
			Readiness{Unread: "the approval check of #7 at abcdef0", Fact: UnreadApprovalCheck}},
		{"still running", func(p *PullRequest) { p.ApprovalCheck.Conclusion, p.ApprovalCheck.CompletedAt = "", time.Time{} },
			Readiness{Reason: "the approval check dispatch-approval is still running at abcdef0"}},
		{"concluded failure", func(p *PullRequest) { p.ApprovalCheck.Conclusion = "failure" },
			Readiness{Reason: "the approval check dispatch-approval concluded failure at abcdef0"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := PullRequest{Number: 7, Head: head, FactsHead: head, ChecksHead: head, PassedChecks: []string{"ci-ok"},
				ApprovalCheck: &ApprovalCheckRun{Head: head, AppID: 7, ID: 41, Conclusion: "success", CompletedAt: time.Date(2026, 12, 7, 9, 0, 0, 0, time.UTC)}}
			row.change(&p)
			if got := Ready(p, required, approval); got != row.want {
				t.Fatalf("Ready = %+v, want %+v", got, row.want)
			}
		})
	}
}

func TestTheWindowHoldsAPullRequestUntilDispatchVerificationPasses(t *testing.T) {
	t.Parallel()
	const (
		head         = "abcdef0123456789"
		verification = "Dispatch verification"
		dispatchApp  = 5341305
	)
	pr := PullRequest{Number: 7, Head: head, FactsHead: head, ChecksHead: head, PassedChecks: []string{"ci-ok"}}
	rules := []string{"ci-ok", verification}
	approvalRun := func(conclusion string) *ApprovalCheckRun {
		return &ApprovalCheckRun{Head: head, AppID: dispatchApp, ID: 41, Conclusion: conclusion}
	}
	const missingCheck = "the required check Dispatch verification has no passing run at abcdef0"

	t.Run("review mode", func(t *testing.T) {
		p := pr
		p.Approvals = []Approval{{Reviewer: "alice", Commit: head}}
		if got := Ready(p, rules, ApprovalCheck{}); got.Ready || got.Failed != verification || got.Reason != missingCheck {
			t.Errorf("Ready before success = %+v, want a refusal for missing Dispatch verification", got)
		}
		p.PassedChecks = append(p.PassedChecks, verification)
		if got := Ready(p, rules, ApprovalCheck{}); !got.Ready {
			t.Errorf("Ready after success = %+v, want ready", got)
		}
	})

	t.Run("verification supplies approval", func(t *testing.T) {
		p := pr
		approval := ApprovalCheck{Name: verification, AppID: dispatchApp}
		p.ApprovalCheck = approvalRun("failure")
		const failedApproval = "the approval check Dispatch verification concluded failure at abcdef0"
		if got := Ready(p, rules, approval); got.Ready || got.Reason != failedApproval {
			t.Errorf("Ready before success = %+v, want %q", got, failedApproval)
		}
		p.ApprovalCheck = approvalRun("success")
		if got := Ready(p, rules, approval); !got.Ready {
			t.Errorf("Ready after success = %+v, want ready", got)
		}
	})

	t.Run("another check supplies approval", func(t *testing.T) {
		p := pr
		approval := ApprovalCheck{Name: "dispatch-approval", AppID: dispatchApp}
		modeRules := []string{"ci-ok", approval.Name, verification}
		p.ApprovalCheck = approvalRun("success")
		if got := Ready(p, modeRules, approval); got.Ready || got.Failed != verification || got.Reason != missingCheck {
			t.Errorf("Ready before success = %+v, want a refusal for missing Dispatch verification", got)
		}
		p.PassedChecks = append(p.PassedChecks, verification)
		if got := Ready(p, modeRules, approval); !got.Ready {
			t.Errorf("Ready after success = %+v, want ready", got)
		}
	})
}
