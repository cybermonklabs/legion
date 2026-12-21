package mergewindow

import "testing"

const approvalContext = "dispatch-approval"

// requireApprovalContext describes a GitHub rule, not a deployment approval setting.
func requireApprovalContext(p *PullRequest) {
	o := p.GitHubReadiness
	o.Rules.Required = append(o.Rules.Required, approvalContext)
	o.Rules.Checks.CheckApps[approvalContext] = []int64{7}
}

func TestReadinessApprovalSource(t *testing.T) {
	t.Parallel()
	const head, older = "abcdef0123456789", "fedcba9876543210"
	approved := Readiness{Ready: true, Basis: "GitHub approved"}
	noRun := Readiness{Failed: approvalContext, Reason: "the required check dispatch-approval has no run from App 7"}
	for _, row := range []struct {
		name     string
		required bool
		change   func(*PullRequest)
		want     Readiness
	}{
		{"review mode before cutover", false, func(p *PullRequest) { p.Approvals = nil }, approved},
		{"review mode before cutover, a review of an earlier head", false, func(p *PullRequest) {
			p.Approvals = []Approval{{Reviewer: "alice", Commit: older}}
		}, approved},
		{"check mode current head check", true, func(p *PullRequest) {
			o := p.GitHubReadiness
			o.Review, o.Rules.Reviews = "NONE", ReviewRules{}
			o.HeadChecks.Contexts = []GitHubCheckEvidence{observedRun(approvalContext, 7, 41, "SUCCESS")}
		}, Readiness{Ready: true, Basis: "no general review required"}},
		{"check mode check of another app", true, func(p *PullRequest) {
			p.GitHubReadiness.HeadChecks.Contexts = []GitHubCheckEvidence{observedRun(approvalContext, 99, 41, "SUCCESS")}
			p.PassedChecks = []string{approvalContext}
		}, noRun},
		{"check mode check of an older head", true, func(p *PullRequest) {
			p.ApprovalCheck = &ApprovalCheckRun{Head: older, AppID: 7, ID: 41, Conclusion: "success"}
		}, noRun},
		{"check mode review alone", true, func(*PullRequest) {}, noRun},
		{"check mode queued", true, func(p *PullRequest) {
			p.Queued, p.QueueHead = true, head
			p.GitHubReadiness.HeadChecks = nil
		}, Readiness{Ready: true, Basis: "queued"}},
		{"check mode conflict resolution", true, func(p *PullRequest) {
			p.Approvals = []Approval{{Reviewer: "alice", Commit: older}}
			p.ApprovalCheck = &ApprovalCheckRun{Head: older, AppID: 7, ID: 41, Conclusion: "success"}
		}, noRun},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := observedPull(7, head)
			if row.required {
				requireApprovalContext(&p)
			}
			row.change(&p)
			if got := WindowReadiness(p, "base", AdmissionProducer{}); got != row.want {
				t.Fatalf("WindowReadiness = %+v, want %+v", got, row.want)
			}
		})
	}
}

func TestReadinessApprovalCheckRun(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		change func(*GitHubReadiness)
		want   Readiness
	}{
		{"not read", func(o *GitHubReadiness) { o.HeadChecks = nil },
			Readiness{Unread: "the required checks of #7", Fact: UnreadChecks}},
		{"still running", func(o *GitHubReadiness) {
			o.HeadChecks.Contexts[0].State, o.HeadChecks.Contexts[0].Conclusion = "IN_PROGRESS", ""
		},
			Readiness{Failed: approvalContext, Reason: "the required check dispatch-approval is still running"}},
		{"concluded failure", func(o *GitHubReadiness) { o.HeadChecks.Contexts[0].Conclusion = "FAILURE" },
			Readiness{Failed: approvalContext, Reason: "the required check dispatch-approval has no passing run"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := observedPull(7, "abcdef0123456789")
			requireApprovalContext(&p)
			o := p.GitHubReadiness
			o.HeadChecks.Contexts = []GitHubCheckEvidence{observedRun(approvalContext, 7, 41, "SUCCESS")}
			row.change(o)
			if got := WindowReadiness(p, "base", AdmissionProducer{}); got != row.want {
				t.Fatalf("WindowReadiness = %+v, want %+v", got, row.want)
			}
		})
	}
}

func TestApprovalCheckStillRequiresOtherPinnedApps(t *testing.T) {
	t.Parallel()
	p := observedPull(7, "abcdef0123456789")
	requireApprovalContext(&p)
	o := p.GitHubReadiness
	o.Rules.Checks.CheckApps[approvalContext] = []int64{7, 99}
	o.HeadChecks.Contexts = []GitHubCheckEvidence{observedRun(approvalContext, 7, 41, "SUCCESS")}
	if got := WindowReadiness(p, "base", AdmissionProducer{}); got.Ready || got.Failed != approvalContext {
		t.Errorf("only one required App passed: got %+v, want the other App required", got)
	}
	o.HeadChecks.Contexts = append(o.HeadChecks.Contexts, observedRun(approvalContext, 99, 42, "NEUTRAL"))
	if got := WindowReadiness(p, "base", AdmissionProducer{}); !got.Ready {
		t.Errorf("one required App passed and the other was neutral: got %+v, want ready", got)
	}
}
