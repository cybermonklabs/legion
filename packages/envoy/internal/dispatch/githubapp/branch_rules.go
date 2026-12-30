package githubapp

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
)

// BranchRulesOf is what rules, the rules GitHub applies to one branch, require: the names of the
// required status checks and code-scanning tools (Required, sorted); by required status check, the
// integration_id of each App a rule takes it from alone (CheckApps, ascending, a check no rule pins
// to an App absent); whether a merge_queue rule applies (MergeQueue); what the pull_request rules
// require of reviews (Reviews); the merge methods every pull_request rule that names any allows
// (MergeMethods, lower case and sorted, nil where none names any); and Version. GitHub holds a pull
// request to every rule that applies to its base, so each part takes the strictest of the rules.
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
	version, err := branchRulesVersion(result)
	if err != nil {
		return BranchRuleResult{}, err
	}
	result.Version = version
	return result, nil
}

// branchRulesVersion is the hex sha256 of what result requires, in one fixed encoding. Two reads
// that found the same requirements give the same version whichever token read them. GitHub's ETag
// of the same answer differs from one token to the next (its Vary names Authorization), so it can
// validate a conditional request but cannot tell whether the rules changed.
func branchRulesVersion(result BranchRuleResult) (string, error) {
	encoded, err := json.Marshal(struct {
		Required     []string           `json:"required"`
		CheckApps    map[string][]int64 `json:"check_apps"`
		MergeQueue   bool               `json:"merge_queue"`
		MergeMethods []string           `json:"merge_methods"`
		Reviews      ReviewRule         `json:"reviews"`
	}{result.Required, result.CheckApps, result.MergeQueue, result.MergeMethods, result.Reviews})
	if err != nil {
		return "", fmt.Errorf("encode the branch rules for their version: %w", err)
	}
	sum := sha256.Sum256(encoded)
	return hex.EncodeToString(sum[:]), nil
}
