package mergewindowtest

import (
	"encoding/json"
	"maps"
	"slices"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// GitHubInputCase changes one observed fact while the older approval and CI records stay unchanged.
// The window and merge bot use the same cases against their own admission paths.
type GitHubInputCase struct {
	Name   string
	Change func(*mergewindow.PullRequest)
	Ready  bool
	Failed string
}

const RequiredCheckApp int64 = 15368

// DispatchApp stands for Dispatch's own App, which the setting DISPATCH_APP_ID names. The window
// and the bot take it from their callers, never from a constant of the code under test.
const DispatchApp int64 = 88001

func requireDispatchVerification(p *mergewindow.PullRequest, pins []int64, check mergewindow.GitHubCheckEvidence) {
	o := p.GitHubReadiness
	o.Rules.Required = append(o.Rules.Required, checknames.DispatchVerificationCheck)
	if pins != nil {
		o.Rules.Checks.CheckApps[checknames.DispatchVerificationCheck] = pins
	}
	check.Name = checknames.DispatchVerificationCheck
	o.HeadChecks.Contexts = append(o.HeadChecks.Contexts, check)
}

func dispatchVerificationRun(app int64) mergewindow.GitHubCheckEvidence {
	return mergewindow.GitHubCheckEvidence{Run: 3, App: app, State: "COMPLETED", Conclusion: "SUCCESS"}
}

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

// SetHeadRollup gives a GitHub check rollup at head. Zero runs is a readable empty rollup.
func (g *GitHub) SetHeadRollup(head string, checks ...mergewindow.GitHubCheckEvidence) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.headRollups[head] = slices.Clone(checks)
}

// HideHeadRollup makes a read of GitHub's checks at head incomplete.
func (g *GitHub) HideHeadRollup(head string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	delete(g.headRollups, head)
}

// SetMergeRollup gives GitHub's check results at the test merge of this exact head and base.
func (g *GitHub) SetMergeRollup(base, head string, checks ...mergewindow.GitHubCheckEvidence) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.mergeRollups[[2]string{base, head}] = slices.Clone(checks)
}

// PinCheck names the Apps GitHub requires for a check. RequireChecks sets the names.
func (g *GitHub) PinCheck(name string, apps ...int64) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.requiredCheckApps[name] = slices.Clone(apps)
}

// rulesBody is the rules GitHub applies to its default branch, as its rules endpoint answers them:
// the required checks, each pinned to its Apps, and a pull_request rule. The caller holds g.mu.
func (g *GitHub) rulesBody() []any {
	checks := make([]map[string]any, 0, len(g.requiredChecks))
	for _, name := range g.requiredChecks {
		if apps := g.requiredCheckApps[name]; len(apps) != 0 {
			for _, app := range apps {
				checks = append(checks, map[string]any{"context": name, "integration_id": app})
			}
		} else {
			checks = append(checks, map[string]any{"context": name})
		}
	}
	rules := []any{map[string]any{"type": "required_status_checks", "parameters": map[string]any{"required_status_checks": checks}}}
	return append(rules, map[string]any{"type": "pull_request", "parameters": map[string]any{
		"required_approving_review_count": 1, "require_code_owner_review": g.codeOwnerReview, "require_last_push_approval": false,
		"dismiss_stale_reviews_on_push": false, "required_review_thread_resolution": false}})
}

// rulesVersion is the Version a read of rulesBody gives (githubapp.BranchRulesOf), which a readiness
// read records with the facts it reads under them. The caller holds g.mu.
func (g *GitHub) rulesVersion() string {
	body, err := json.Marshal(g.rulesBody())
	if err != nil {
		g.t.Error(err)
		return ""
	}
	var rules []githubapp.BranchRuleEvidence
	if err := json.Unmarshal(body, &rules); err != nil {
		g.t.Error(err)
		return ""
	}
	result, err := githubapp.BranchRulesOf(rules)
	if err != nil {
		g.t.Error(err)
	}
	return result.Version
}

// ReadGitHub records a targeted observation, without renewing repository-wide coverage.
// Tests that deliver a raw event can stop before this read to exercise an invalidation.
func (h *Harness) ReadGitHub(numbers ...int) {
	h.t.Helper()
	h.observeGitHub(false, numbers)
}

// ReadGitHubSweep records the fake GitHub's complete open-pull census at the current base.
// The fixture does not claim a completed sweep if a current subject or a required rollup is unread.
func (h *Harness) ReadGitHubSweep() {
	h.t.Helper()
	h.observeGitHub(true, nil)
}

func (h *Harness) observeGitHub(sweep bool, numbers []int) {
	h.t.Helper()
	if !sweep && len(numbers) == 0 {
		return
	}
	at := h.Clock.Now().UTC().Truncate(time.Microsecond)
	g := h.GitHub
	g.mu.Lock()
	var pulls []Pull
	if sweep {
		pulls = g.sorted()
	} else {
		pulls = make([]Pull, 0, len(numbers))
		for _, n := range numbers {
			if p, ok := g.pulls[n]; ok {
				pulls = append(pulls, p)
			}
		}
	}
	base := g.base
	bases := map[string]string{"main": base}
	branches := make(map[string]int, len(g.pulls))
	for _, p := range g.pulls {
		if first := branches[p.HeadRef]; p.HeadRef != "" && p.HeadRef != "main" && !p.Cross && (first == 0 || p.Number < first) {
			branches[p.HeadRef] = p.Number
			bases[p.HeadRef] = p.Head
		}
	}
	pins := maps.Clone(g.requiredCheckApps)
	required := slices.Clone(g.requiredChecks)
	reviews := mergewindow.ReviewRules{Approvals: 1, CodeOwners: g.codeOwnerReview}
	version := g.rulesVersion()
	read := make(map[int]mergewindow.GitHubReadiness, len(pulls))
	for _, p := range pulls {
		ref := p.BaseRef
		if p.Stack != nil {
			ref = p.Stack.Trunk
		}
		o := mergewindow.GitHubReadiness{Head: p.Head, BaseRef: p.BaseRef, Base: bases[p.BaseRef],
			Review: p.ReviewDecision, Conflict: p.Mergeable, ReadAt: at,
			Rules: &mergewindow.GitHubReadinessRules{Ref: ref, Required: required, Reviews: reviews, ReadAt: at,
				Checks: mergewindow.BranchRules{Read: true, CheckApps: pins, Version: version}}}
		if runs, ok := g.headRollups[p.Head]; ok {
			o.HeadChecks = &mergewindow.GitHubReadinessChecks{Commit: p.Head, Contexts: runs}
		}
		if o.Conflict == mergewindow.MergeableYes && o.Base != "" {
			o.MergeChecks = &mergewindow.GitHubReadinessChecks{Commit: queueGroupHead(o.Base + ":" + p.Head),
				Contexts: g.mergeRollups[[2]string{o.Base, p.Head}]}
		}
		read[p.Number] = o
	}
	g.mu.Unlock()
	complete := sweep
	for _, p := range pulls {
		o, found := read[p.Number]
		if !found {
			continue
		}
		tag := h.Exec(`update pull_request_window_facts f set github_readiness=$5
			from pull_request_heads h where f.repo=$1 and f.number=$2 and f.head_sha=$3
			and h.repo=f.repo and h.number=f.number and h.head_sha=$3 and h.base_ref=$4 and h.state='open'`,
			Repo, p.Number, o.Head, o.BaseRef, o)
		settled := o.Conflict == mergewindow.MergeableConflicting || o.Review == "REVIEW_REQUIRED" ||
			o.Review == "CHANGES_REQUESTED" || o.Rules.Ref != "main"
		complete = complete && tag.RowsAffected() == 1 && o.Base != "" && o.Review != "" && o.Conflict != "" &&
			(settled || o.HeadChecks != nil && (o.Conflict != mergewindow.MergeableYes || o.MergeChecks != nil))
	}
	if complete {
		h.Exec(`update merge_window_repositories set github_readiness_complete_at=$2 where repo=$1 and base_sha=$3
			and (select count(*) from pull_request_heads where repo=$1 and state='open')=$4
			and not exists (
				select from pull_request_heads h left join pull_request_window_facts f on f.repo=h.repo and f.number=h.number
				where h.repo=$1 and h.state='open' and
				((f.github_readiness->>'head') is distinct from h.head_sha or
				 (f.github_readiness->>'base_ref') is distinct from h.base_ref or
				 (f.github_readiness->>'read_at')::timestamptz is distinct from $2)
			)`, Repo, at, base, len(read))
	}
}

func GitHubInputCases() []GitHubInputCase {
	return []GitHubInputCase{
		{Name: "review_approved", Ready: true, Change: func(*mergewindow.PullRequest) {}},
		{Name: "approval_survives_push", Ready: true, Change: func(p *mergewindow.PullRequest) {
			p.Head = "new-head"
			p.GitHubReadiness.Head = p.Head
			p.GitHubReadiness.HeadChecks.Commit = p.Head
		}},
		{Name: "review_required", Change: func(p *mergewindow.PullRequest) { p.GitHubReadiness.Review = "REVIEW_REQUIRED" }},
		{Name: "changes_requested", Change: func(p *mergewindow.PullRequest) { p.GitHubReadiness.Review = "CHANGES_REQUESTED" }},
		{Name: "zero_null", Ready: true, Change: func(p *mergewindow.PullRequest) {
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
		{Name: "required_neutral", Ready: true, Change: func(p *mergewindow.PullRequest) {
			p.GitHubReadiness.HeadChecks.Contexts[0].Conclusion = "NEUTRAL"
		}},
		{Name: "required_skipped", Ready: true, Change: func(p *mergewindow.PullRequest) {
			p.GitHubReadiness.HeadChecks.Contexts[0].Conclusion = "SKIPPED"
		}},
		{Name: "required_cancelled", Failed: "ci-ok", Change: func(p *mergewindow.PullRequest) {
			p.GitHubReadiness.HeadChecks.Contexts[0].Conclusion = "CANCELLED"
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
		{Name: "renamed_ci", Failed: contracts.CIJob, Change: func(p *mergewindow.PullRequest) {
			o := p.GitHubReadiness
			o.Rules.Required = append(o.Rules.Required, contracts.CIJob)
			o.Rules.Checks.CheckApps[contracts.CIJob] = []int64{RequiredCheckApp}
			o.HeadChecks.Contexts = append(o.HeadChecks.Contexts, mergewindow.GitHubCheckEvidence{Name: contracts.CIJob + " (not tested)", Run: 4, App: RequiredCheckApp, State: "COMPLETED", Conclusion: "SUCCESS"})
		}},
		{Name: "conflict_unknown", Change: func(p *mergewindow.PullRequest) { p.GitHubReadiness.Conflict = "UNKNOWN" }},
		{Name: "pinned_status_wrong_source", Failed: "ci-ok", Change: func(p *mergewindow.PullRequest) {
			p.GitHubReadiness.HeadChecks.Contexts[0] = mergewindow.GitHubCheckEvidence{Name: "ci-ok", State: "SUCCESS"}
		}},
		{Name: "unpinned_context", Ready: true, Change: func(p *mergewindow.PullRequest) {
			const unpinned = "compat-status"
			o := p.GitHubReadiness
			o.Rules.Required = append(o.Rules.Required, unpinned)
			o.HeadChecks.Contexts = append(o.HeadChecks.Contexts, mergewindow.GitHubCheckEvidence{Name: unpinned, State: "SUCCESS"})
		}},
		{Name: "stack_trunk_rules", Change: func(p *mergewindow.PullRequest) {
			p.BaseRef, p.StackKnown, p.Stack = "below", true, &mergewindow.StackPlace{Number: 91, Trunk: "main"}
			p.GitHubReadiness.BaseRef = "below"
			p.GitHubReadiness.Rules.Ref = "below"
		}},
		{Name: "test_merge_commit", Failed: "ci-ok", Change: func(p *mergewindow.PullRequest) {
			p.GitHubReadiness.MergeChecks.Contexts = []mergewindow.GitHubCheckEvidence{{Name: "ci-ok", Run: 2, App: RequiredCheckApp, State: "COMPLETED", Conclusion: "FAILURE"}}
		}},
		{Name: "dispatch_verification_from_dispatch", Ready: true, Change: func(p *mergewindow.PullRequest) {
			requireDispatchVerification(p, nil, dispatchVerificationRun(DispatchApp))
		}},
		{Name: "dispatch_verification_pinned_to_dispatch", Ready: true, Change: func(p *mergewindow.PullRequest) {
			requireDispatchVerification(p, []int64{DispatchApp}, dispatchVerificationRun(DispatchApp))
		}},
		{Name: "dispatch_verification_from_another_app", Failed: checknames.DispatchVerificationCheck, Change: func(p *mergewindow.PullRequest) {
			requireDispatchVerification(p, nil, dispatchVerificationRun(RequiredCheckApp))
		}},
		{Name: "dispatch_verification_pinned_to_another_app", Failed: checknames.DispatchVerificationCheck, Change: func(p *mergewindow.PullRequest) {
			requireDispatchVerification(p, []int64{RequiredCheckApp}, dispatchVerificationRun(RequiredCheckApp))
		}},
		{Name: "dispatch_verification_status", Failed: checknames.DispatchVerificationCheck, Change: func(p *mergewindow.PullRequest) {
			requireDispatchVerification(p, nil, mergewindow.GitHubCheckEvidence{State: "SUCCESS"})
		}},
	}
}

// NoDispatchAppCase is dispatch_verification_from_dispatch for a caller that names no Dispatch App:
// the check passes from no App.
func NoDispatchAppCase() GitHubInputCase {
	return GitHubInputCase{Name: "dispatch_verification_no_dispatch_app", Failed: checknames.DispatchVerificationCheck, Change: func(p *mergewindow.PullRequest) {
		requireDispatchVerification(p, nil, dispatchVerificationRun(DispatchApp))
	}}
}
