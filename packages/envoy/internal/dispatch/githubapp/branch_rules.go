package githubapp

import (
	"bytes"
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
	version, err := branchRulesVersion(rules)
	if err != nil {
		return BranchRuleResult{}, err
	}
	result.Version = version
	return result, nil
}

// branchRulesVersion is the hex sha256 of every rule of rules, each its type and its parameters in
// one canonical encoding, in sorted order: any change GitHub makes to a rule that applies changes
// it, a parameter the window does not use too (a required reviewer's team, the strict status check
// policy), and two reads that found the same rules give the same version whichever token read them.
// GitHub's ETag of the same answer differs from one token to the next (its Vary names
// Authorization), so it can validate a conditional request but cannot tell whether the rules
// changed.
func branchRulesVersion(rules []BranchRuleEvidence) (string, error) {
	values := make([]string, 0, len(rules))
	for _, rule := range rules {
		var parameters any
		if len(rule.Parameters) != 0 {
			decoder := json.NewDecoder(bytes.NewReader(rule.Parameters))
			decoder.UseNumber()
			if err := decoder.Decode(&parameters); err != nil {
				return "", fmt.Errorf("the parameters of a %s rule: %w", rule.Type, ShownErr(err))
			}
		}
		canonical, err := json.Marshal(parameters)
		if err != nil {
			return "", fmt.Errorf("encode the parameters of a %s rule for the rules' version: %w", rule.Type, err)
		}
		values = append(values, rule.Type+"\x00"+string(rule.Parameters)+string(canonical[:0]))
	}
	slices.Sort(values)
	sum := sha256.New()
	for _, value := range values {
		sum.Write([]byte(value))
		sum.Write([]byte{0xff})
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}
