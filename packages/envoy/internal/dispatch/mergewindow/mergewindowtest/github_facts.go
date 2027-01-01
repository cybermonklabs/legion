package mergewindowtest

import (
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"sync"
	"time"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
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
	o.Rules.Checks.Version = RulesVersion(*o.Rules)
	check.Name = checknames.DispatchVerificationCheck
	o.HeadChecks.Contexts = append(o.HeadChecks.Contexts, check)
}

func dispatchVerificationRun(app int64) mergewindow.GitHubCheckEvidence {
	return mergewindow.GitHubCheckEvidence{Run: 3, App: app, State: "COMPLETED", Conclusion: "SUCCESS"}
}

// SetGitHubInputs gives p the GitHub facts of a ready pull request, read under the rules a harness's
// fake GitHub applies by default (ci-ok pinned to RequiredCheckApp, one approval), their Version
// included, and the git worker's answer that p's head merges clean with base (SetGitClean).
func SetGitHubInputs(p *mergewindow.PullRequest, base string) {
	SetGitClean(p, base)
	rules := gitHubInputsRules(p.BaseRef)
	rules.Checks.Version = gitHubInputsVersion()
	p.GitHubReadiness = &mergewindow.GitHubReadiness{
		Head: p.Head, BaseRef: p.BaseRef, Base: base, Review: "APPROVED", Conflict: "MERGEABLE",
		Rules: rules,
		HeadChecks: &mergewindow.GitHubReadinessChecks{
			Commit:   p.Head,
			Contexts: []mergewindow.GitHubCheckEvidence{{Name: "ci-ok", Run: 1, App: RequiredCheckApp, State: "COMPLETED", Conclusion: "SUCCESS"}},
		},
		MergeChecks: &mergewindow.GitHubReadinessChecks{Commit: "test-merge"},
	}
}

// SetGitClean gives p the git worker's answer that its head merges with base, the head of its
// base branch, without a conflict (mergewindow.GitConflict), as the window's pass sets it.
func SetGitClean(p *mergewindow.PullRequest, base string) {
	p.GitConflict = &mergewindow.GitConflict{Head: p.Head, Base: base, Branch: p.BaseRef, Verdict: conflicts.VerdictClean}
}

// SetGitConflict gives p the git worker's answer that its head conflicts with base in files.
func SetGitConflict(p *mergewindow.PullRequest, base string, files ...string) {
	p.GitConflict = &mergewindow.GitConflict{Head: p.Head, Base: base, Branch: p.BaseRef, Verdict: conflicts.VerdictChangeConflictsBase, Files: files}
}

func gitHubInputsRules(ref string) *mergewindow.GitHubReadinessRules {
	return &mergewindow.GitHubReadinessRules{
		Ref: ref, Required: []string{"ci-ok"},
		Checks:  mergewindow.BranchRules{Read: true, CheckApps: map[string][]int64{"ci-ok": {RequiredCheckApp}}},
		Reviews: mergewindow.ReviewRules{Approvals: 1},
	}
}

var gitHubInputsVersion = sync.OnceValue(func() string { return RulesVersion(*gitHubInputsRules("")) })

// RulesVersion is the Version a read of GitHub's rules endpoint gives where it answers the rules
// that rules describe (githubapp.BranchRulesOf): a fixture whose facts change the rules they were
// read under sets it again, so the facts carry the Version of their own rules, as a read's do.
func RulesVersion(rules mergewindow.GitHubReadinessRules) string {
	return rulesVersionOf(rulesBodyOf(rules.Required, rules.Checks.CheckApps, rules.Reviews, rules.Checks))
}

// rulesBodyOf is GitHub's answer for the rules of a branch that require the checks required, each
// pinned to its Apps in apps (a required check with none unpinned), and reviews: a
// required_status_checks rule and a pull_request rule, with the merge methods and a merge_queue rule
// of checks where it has them.
func rulesBodyOf(required []string, apps map[string][]int64, reviews mergewindow.ReviewRules, checks mergewindow.BranchRules) []any {
	contexts := make([]map[string]any, 0, len(required))
	for _, name := range required {
		if pins := apps[name]; len(pins) != 0 {
			for _, app := range pins {
				contexts = append(contexts, map[string]any{"context": name, "integration_id": app})
			}
		} else {
			contexts = append(contexts, map[string]any{"context": name})
		}
	}
	pullRequest := map[string]any{
		"required_approving_review_count": reviews.Approvals, "require_code_owner_review": reviews.CodeOwners,
		"require_last_push_approval": reviews.LastPushApproval, "dismiss_stale_reviews_on_push": false,
		"required_review_thread_resolution": reviews.ThreadResolution}
	if reviews.RequiredReviewers {
		pullRequest["required_reviewers"] = []any{map[string]any{"minimum_approvals": 1, "file_patterns": []string{"*"},
			"reviewer": map[string]any{"id": 1, "type": "Team"}}}
	}
	if checks.MergeMethods != nil {
		pullRequest["allowed_merge_methods"] = checks.MergeMethods
	}
	rules := []any{
		map[string]any{"type": "required_status_checks", "parameters": map[string]any{"required_status_checks": contexts}},
		map[string]any{"type": "pull_request", "parameters": pullRequest},
	}
	if checks.MergeQueue {
		rules = append(rules, map[string]any{"type": "merge_queue", "parameters": map[string]any{}})
	}
	return rules
}

// rulesVersionOf is the Version githubapp.BranchRulesOf gives the rules body answers.
func rulesVersionOf(body []any) string {
	raw, err := json.Marshal(body)
	if err != nil {
		panic(fmt.Sprintf("encode a fixture's rules: %v", err))
	}
	var rules []githubapp.BranchRuleEvidence
	if err := json.Unmarshal(raw, &rules); err != nil {
		panic(fmt.Sprintf("decode a fixture's rules: %v", err))
	}
	result, err := githubapp.BranchRulesOf(rules)
	if err != nil {
		panic(fmt.Sprintf("version a fixture's rules: %v", err))
	}
	return result.Version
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
	return rulesBodyOf(g.requiredChecks, g.requiredCheckApps, mergewindow.ReviewRules{Approvals: 1, CodeOwners: g.codeOwnerReview},
		mergewindow.BranchRules{})
}

// rulesVersion is the Version a read of rulesBody gives (githubapp.BranchRulesOf), which a readiness
// read records with the facts it reads under them. The caller holds g.mu.
func (g *GitHub) rulesVersion() string {
	return rulesVersionOf(g.rulesBody())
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
		settled := o.Review == "REVIEW_REQUIRED" || o.Review == "CHANGES_REQUESTED" || o.Rules.Ref != "main"
		complete = complete && tag.RowsAffected() == 1 && o.Base != "" && o.Review != "" && o.Conflict != "" &&
			(settled || o.HeadChecks != nil)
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
			p.GitConflict.Head = p.Head
		}},
		{Name: "review_required", Change: func(p *mergewindow.PullRequest) { p.GitHubReadiness.Review = "REVIEW_REQUIRED" }},
		{Name: "changes_requested", Change: func(p *mergewindow.PullRequest) { p.GitHubReadiness.Review = "CHANGES_REQUESTED" }},
		{Name: "zero_null", Ready: true, Change: func(p *mergewindow.PullRequest) {
			p.GitHubReadiness.Review = "NONE"
			p.GitHubReadiness.Rules.Reviews = mergewindow.ReviewRules{CodeOwners: true}
			p.GitHubReadiness.Rules.Checks.Version = RulesVersion(*p.GitHubReadiness.Rules)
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
		// The conflict is the git worker's answer at the current main; GitHub's is none of it.
		{Name: "conflict", Change: func(p *mergewindow.PullRequest) { p.GitConflict.Verdict = conflicts.VerdictChangeConflictsBase }},
		{Name: "github_conflicting_git_clean", Ready: true, Change: func(p *mergewindow.PullRequest) {
			p.GitHubReadiness.Conflict, p.GitHubReadiness.MergeChecks = mergewindow.MergeableConflicting, nil
		}},
		{Name: "github_unknown_git_clean", Ready: true, Change: func(p *mergewindow.PullRequest) {
			p.GitHubReadiness.Conflict, p.GitHubReadiness.MergeChecks = "UNKNOWN", nil
		}},
		{Name: "git_answer_at_another_head", Change: func(p *mergewindow.PullRequest) { p.GitConflict.Head = "old-head" }},
		{Name: "git_answer_at_another_base", Change: func(p *mergewindow.PullRequest) { p.GitConflict.Base = "old-base" }},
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
			o.Rules.Checks.Version = RulesVersion(*o.Rules)
			o.HeadChecks.Contexts = append(o.HeadChecks.Contexts, mergewindow.GitHubCheckEvidence{Name: contracts.CIJob + " (not tested)", Run: 4, App: RequiredCheckApp, State: "COMPLETED", Conclusion: "SUCCESS"})
		}},
		{Name: "conflict_unknown", Change: func(p *mergewindow.PullRequest) { p.GitConflict = nil }},
		{Name: "pinned_status_wrong_source", Failed: "ci-ok", Change: func(p *mergewindow.PullRequest) {
			p.GitHubReadiness.HeadChecks.Contexts[0] = mergewindow.GitHubCheckEvidence{Name: "ci-ok", State: "SUCCESS"}
		}},
		{Name: "unpinned_context", Ready: true, Change: func(p *mergewindow.PullRequest) {
			const unpinned = "compat-status"
			o := p.GitHubReadiness
			o.Rules.Required = append(o.Rules.Required, unpinned)
			o.Rules.Checks.Version = RulesVersion(*o.Rules)
			o.HeadChecks.Contexts = append(o.HeadChecks.Contexts, mergewindow.GitHubCheckEvidence{Name: unpinned, State: "SUCCESS"})
		}},
		{Name: "stack_trunk_rules", Change: func(p *mergewindow.PullRequest) {
			p.BaseRef, p.StackKnown, p.Stack = "below", true, &mergewindow.StackPlace{Number: 91, Trunk: "main"}
			p.GitHubReadiness.BaseRef = "below"
			p.GitHubReadiness.Rules.Ref = "below"
		}},
		// Required checks count at the head; GitHub's test merge commit, which it may keep on an
		// older base, counts for nothing.
		{Name: "test_merge_commit", Ready: true, Change: func(p *mergewindow.PullRequest) {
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
