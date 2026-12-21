package mergewindowtest

import "github.com/sjawhar/envoy/internal/dispatch/mergewindow"

// GitHubInputCase changes one observed fact while the older approval and CI records stay unchanged.
// The window and merge bot use the same cases against their own admission paths.
type GitHubInputCase struct {
	Name   string
	Change func(*mergewindow.PullRequest)
	Ready  bool
	Failed string
}

const RequiredCheckApp int64 = 15368

func SetGitHubInputs(p *mergewindow.PullRequest, base string) {
	p.GitHubReadiness = &mergewindow.GitHubReadiness{
		Head: p.Head, BaseRef: p.BaseRef, Base: base, Review: "APPROVED", Conflict: "MERGEABLE",
		Rules: &mergewindow.GitHubReadinessRules{
			Ref: p.BaseRef, Required: []string{"ci-ok"},
			Checks:  mergewindow.BranchRules{Read: true, CheckApps: map[string][]int64{"ci-ok": {RequiredCheckApp}}},
			Reviews: mergewindow.ReviewRules{Approvals: 1},
		},
		HeadChecks: &mergewindow.GitHubReadinessChecks{
			Commit:   p.Head,
			Contexts: []mergewindow.GitHubCheckEvidence{{Name: "ci-ok", Run: 1, App: RequiredCheckApp, State: "COMPLETED", Conclusion: "SUCCESS"}},
		},
		MergeChecks: &mergewindow.GitHubReadinessChecks{Commit: "test-merge"},
	}
}

func GitHubInputCases() []GitHubInputCase {
	return []GitHubInputCase{
		{Name: "review_approved", Ready: true, Change: func(p *mergewindow.PullRequest) { p.Approvals = nil }},
		{Name: "approval_survives_push", Ready: true, Change: func(p *mergewindow.PullRequest) {
			p.Approvals = []mergewindow.Approval{{Reviewer: "alice", Commit: p.Head}}
			p.ChangesRequested = []string{"stale-local-review"}
			p.Head = "new-head"
			p.GitHubReadiness.Head = p.Head
			p.GitHubReadiness.HeadChecks.Commit = p.Head
		}},
		{Name: "review_required", Change: func(p *mergewindow.PullRequest) { p.GitHubReadiness.Review = "REVIEW_REQUIRED" }},
		{Name: "changes_requested", Change: func(p *mergewindow.PullRequest) { p.GitHubReadiness.Review = "CHANGES_REQUESTED" }},
		{Name: "zero_null", Ready: true, Change: func(p *mergewindow.PullRequest) {
			p.Approvals = nil
			p.GitHubReadiness.Review = "NONE"
			p.GitHubReadiness.Rules.Reviews = mergewindow.ReviewRules{CodeOwners: true}
		}},
		{Name: "positive_count_null", Change: func(p *mergewindow.PullRequest) { p.GitHubReadiness.Review = "NONE" }},
		{Name: "missing_rule", Change: func(p *mergewindow.PullRequest) { p.GitHubReadiness.Rules = nil }},
		{Name: "missing_review", Change: func(p *mergewindow.PullRequest) { p.GitHubReadiness.Review = "" }},
		{Name: "wrong_app", Failed: "ci-ok", Change: func(p *mergewindow.PullRequest) {
			p.GitHubReadiness.HeadChecks.Contexts[0].App = 42
		}},
		{Name: "required_pending", Failed: "ci-ok", Change: func(p *mergewindow.PullRequest) {
			r := &p.GitHubReadiness.HeadChecks.Contexts[0]
			r.State, r.Conclusion = "IN_PROGRESS", ""
		}},
		{Name: "optional_failure", Ready: true, Change: func(p *mergewindow.PullRequest) {
			h := p.GitHubReadiness.HeadChecks
			h.Contexts = append(h.Contexts, mergewindow.GitHubCheckEvidence{Name: "optional", Run: 2, App: RequiredCheckApp, State: "COMPLETED", Conclusion: "FAILURE"})
		}},
		{Name: "ordinary_check_failed", Failed: "ci-ok", Change: func(p *mergewindow.PullRequest) {
			p.GitHubReadiness.HeadChecks.Contexts[0].Conclusion = "FAILURE"
		}},
		{Name: "conflict", Change: func(p *mergewindow.PullRequest) { p.GitHubReadiness.Conflict = "CONFLICTING" }},
		{Name: "draft", Change: func(p *mergewindow.PullRequest) { p.Draft = true }},
		{Name: "stale_input", Change: func(p *mergewindow.PullRequest) { p.GitHubReadiness.Base = "old-base" }},
		{Name: "missing_required_result", Failed: "ci-ok", Change: func(p *mergewindow.PullRequest) {
			p.GitHubReadiness.HeadChecks.Contexts = nil
		}},
		{Name: "renamed_ci_ok", Failed: "ci-ok", Change: func(p *mergewindow.PullRequest) {
			p.GitHubReadiness.HeadChecks.Contexts[0].Name = "ci-ok (not tested)"
		}},
		{Name: "conflict_unknown", Change: func(p *mergewindow.PullRequest) { p.GitHubReadiness.Conflict = "UNKNOWN" }},
		{Name: "pinned_status_wrong_source", Failed: "ci-ok", Change: func(p *mergewindow.PullRequest) {
			p.GitHubReadiness.HeadChecks.Contexts[0] = mergewindow.GitHubCheckEvidence{Name: "ci-ok", State: "SUCCESS"}
		}},
		{Name: "unpinned_context", Ready: true, Change: func(p *mergewindow.PullRequest) {
			p.GitHubReadiness.Rules.Checks.CheckApps = nil
			p.GitHubReadiness.HeadChecks.Contexts[0] = mergewindow.GitHubCheckEvidence{Name: "ci-ok", State: "SUCCESS"}
		}},
		{Name: "stack_trunk_rules", Change: func(p *mergewindow.PullRequest) {
			p.BaseRef, p.StackKnown, p.Stack = "below", true, &mergewindow.StackPlace{Number: 91, Trunk: "main"}
			p.GitHubReadiness.BaseRef = "below"
			p.GitHubReadiness.Rules.Ref = "below"
		}},
		{Name: "test_merge_commit", Failed: "ci-ok", Change: func(p *mergewindow.PullRequest) {
			p.GitHubReadiness.MergeChecks.Contexts = []mergewindow.GitHubCheckEvidence{{Name: "ci-ok", Run: 2, App: RequiredCheckApp, State: "COMPLETED", Conclusion: "FAILURE"}}
		}},
	}
}
