package githubapp

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// BranchRulesOf is what rules, the rules GitHub applies to one branch, require: the names of the
// required status checks and code-scanning tools (Required, sorted); by required status check, the
// integration_id of each App a rule takes it from alone (CheckApps, ascending, a check no rule pins
// to an App absent); whether a merge_queue rule applies (MergeQueue); what the pull_request rules
// require of reviews (Reviews); and the merge methods every pull_request rule that names any allows
// (MergeMethods, sorted, nil where none names any). GitHub holds a pull request to every rule that
// applies to its base, so each part takes the strictest of the rules.
func BranchRulesOf(rules []BranchRuleEvidence) (BranchRuleResult, error) {
	var result BranchRuleResult
	names := make(map[string]struct{})
	apps := make(map[string][]int64)
	for _, rule := range rules {
		var parameters struct {
			Approvals        int  `json:"required_approving_review_count"`
			CodeOwners       bool `json:"require_code_owner_review"`
			LastPushApproval bool `json:"require_last_push_approval"`
			ThreadResolution bool `json:"required_review_thread_resolution"`
			Reviewers        []struct {
				MinimumApprovals int `json:"minimum_approvals"`
			} `json:"required_reviewers"`
			MergeMethods []string `json:"allowed_merge_methods"`
			Checks       []struct {
				Context       string `json:"context"`
				IntegrationID int64  `json:"integration_id"`
			} `json:"required_status_checks"`
			Tools []struct {
				Tool string `json:"tool"`
			} `json:"code_scanning_tools"`
		}
		if len(rule.Parameters) != 0 {
			if err := json.Unmarshal(rule.Parameters, &parameters); err != nil {
				return BranchRuleResult{}, fmt.Errorf("the parameters of a %s rule: %w", rule.Type, ShownErr(err))
			}
		}
		switch rule.Type {
		case "pull_request":
			p, reviews := parameters, &result.Reviews
			reviews.Approvals = max(reviews.Approvals, p.Approvals)
			reviews.CodeOwners = reviews.CodeOwners || p.CodeOwners
			reviews.LastPushApproval = reviews.LastPushApproval || p.LastPushApproval
			reviews.ThreadResolution = reviews.ThreadResolution || p.ThreadResolution
			for _, reviewer := range p.Reviewers {
				reviews.RequiredReviewers = reviews.RequiredReviewers || reviewer.MinimumApprovals > 0
			}
			if p.MergeMethods != nil {
				allowed := make([]string, 0, len(p.MergeMethods))
				for _, method := range p.MergeMethods {
					method = strings.ToLower(method)
					if (result.MergeMethods == nil || slices.Contains(result.MergeMethods, method)) && !slices.Contains(allowed, method) {
						allowed = append(allowed, method)
					}
				}
				slices.Sort(allowed)
				result.MergeMethods = allowed
			}
		case "required_status_checks":
			for _, check := range parameters.Checks {
				names[check.Context] = struct{}{}
				if check.Context != "" && check.IntegrationID > 0 && !slices.Contains(apps[check.Context], check.IntegrationID) {
					apps[check.Context] = append(apps[check.Context], check.IntegrationID)
				}
			}
		case "code_scanning":
			for _, tool := range parameters.Tools {
				names[tool.Tool] = struct{}{}
			}
		case "merge_queue":
			result.MergeQueue = true
		}
	}
	delete(names, "")
	result.Required = make([]string, 0, len(names))
	for name := range names {
		result.Required = append(result.Required, name)
	}
	slices.Sort(result.Required)
	for _, ids := range apps {
		slices.Sort(ids)
	}
	result.CheckApps = apps
	return result, nil
}

// Enforces reports whether GitHub enforces ruleset s on branch: s is active, targets branches, and
// its ref_name condition, where it has one, matches branch; a condition with no include list
// includes every branch (~ALL), and an empty one none. isDefault is whether branch is the
// repository's default branch, which ~DEFAULT_BRANCH names. A pattern MatchesBranch does not know
// is an error, not a miss.
func (s BranchRulesetSnapshot) Enforces(branch string, isDefault bool) (bool, error) {
	if s.Enforcement != "active" || s.Target != "branch" {
		return false, nil
	}
	ref := s.Conditions.RefName
	if ref == nil {
		return true, nil
	}
	condition := *ref
	if condition.Include == nil {
		condition.Include = []string{"~ALL"}
	}
	return condition.MatchesBranch(branch, isDefault)
}

// RulesetsFor is what rulesets require of branch: BranchRulesOf the rules of each ruleset GitHub
// enforces on branch (Enforces), in the order given. A ruleset enforced on branch whose rules are
// not known (nil Rules) is an error: what it requires is not known, which differs from a ruleset
// with no rules.
func RulesetsFor(branch string, isDefault bool, rulesets []BranchRulesetSnapshot) (BranchRuleResult, error) {
	var rules []BranchRuleEvidence
	for _, s := range rulesets {
		enforced, err := s.Enforces(branch, isDefault)
		if err != nil {
			return BranchRuleResult{}, fmt.Errorf("ruleset %d: its ref_name condition: %w", s.ID, err)
		}
		if !enforced {
			continue
		}
		if s.Rules == nil {
			return BranchRuleResult{}, fmt.Errorf("ruleset %d applies to %s, and its rules are not known", s.ID, branch)
		}
		rules = append(rules, s.Rules...)
	}
	return BranchRulesOf(rules)
}
