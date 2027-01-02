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
	read := branchRulesRead{names: make(map[string]struct{}), apps: make(map[string][]int64)}
	for _, rule := range rules {
		var parameters ruleParameters
		if len(rule.Parameters) != 0 {
			if err := json.Unmarshal(rule.Parameters, &parameters); err != nil {
				return BranchRuleResult{}, fmt.Errorf("the parameters of a %s rule: %w", rule.Type, ShownErr(err))
			}
		}
		reader, reads := ruleReads[rule.Type]
		if !reads {
			continue
		}
		if reader.requires != "" {
			if err := requireParameter(rule, reader.requires); err != nil {
				return BranchRuleResult{}, err
			}
		}
		if err := reader.read(&read, parameters, rule.Type); err != nil {
			return BranchRuleResult{}, err
		}
	}
	result := read.result
	result.Required = make([]string, 0, len(read.names))
	for name := range read.names {
		result.Required = append(result.Required, name)
	}
	slices.Sort(result.Required)
	for _, ids := range read.apps {
		slices.Sort(ids)
	}
	result.CheckApps = read.apps
	version, err := branchRulesVersion(rules)
	if err != nil {
		return BranchRuleResult{}, err
	}
	result.Version = version
	return result, nil
}

type ruleParameters struct {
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

type branchRulesRead struct {
	result BranchRuleResult
	names  map[string]struct{}
	apps   map[string][]int64
}

var ruleReads = map[string]struct {
	requires string
	read     func(*branchRulesRead, ruleParameters, string) error
}{
	"pull_request":           {"required_approving_review_count", (*branchRulesRead).reviews},
	"required_status_checks": {"required_status_checks", (*branchRulesRead).checks},
	"code_scanning":          {"code_scanning_tools", (*branchRulesRead).tools},
	"merge_queue":            {"", (*branchRulesRead).mergeQueue},
}

func (r *branchRulesRead) reviews(p ruleParameters, _ string) error {
	reviews := &r.result.Reviews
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
			if (r.result.MergeMethods == nil || slices.Contains(r.result.MergeMethods, method)) && !slices.Contains(allowed, method) {
				allowed = append(allowed, method)
			}
		}
		slices.Sort(allowed)
		r.result.MergeMethods = allowed
	}
	return nil
}

func (r *branchRulesRead) checks(p ruleParameters, ruleType string) error {
	for _, check := range p.Checks {
		if check.Context == "" {
			return fmt.Errorf("a %s rule lists a check with no context", ruleType)
		}
		r.names[check.Context] = struct{}{}
		if check.IntegrationID > 0 && !slices.Contains(r.apps[check.Context], check.IntegrationID) {
			r.apps[check.Context] = append(r.apps[check.Context], check.IntegrationID)
		}
	}
	return nil
}

func (r *branchRulesRead) tools(p ruleParameters, ruleType string) error {
	for _, tool := range p.Tools {
		if tool.Tool == "" {
			return fmt.Errorf("a %s rule lists a tool with no name", ruleType)
		}
		r.names[tool.Tool] = struct{}{}
	}
	return nil
}

func (r *branchRulesRead) mergeQueue(ruleParameters, string) error {
	r.result.MergeQueue = true
	return nil
}

// branchRulesVersion is the hex sha256 of every rule of rules, each its type and its parameters in
// one canonical encoding, in sorted order: any change GitHub makes to a rule that applies changes
// it, a parameter the window does not use too (a required reviewer's team, the strict status check
// policy), and two reads that found the same rules give the same version whichever token read them.
// The lists GitHub gives as sets, a rule's required status checks and its allowed merge methods
// (unorderedRuleLists), are sorted first, so the order GitHub lists them in changes no version.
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
		if err := sortRuleSets(parameters); err != nil {
			return "", fmt.Errorf("encode the parameters of a %s rule for the rules' version: %w", rule.Type, err)
		}
		canonical, err := json.Marshal(parameters)
		if err != nil {
			return "", fmt.Errorf("encode the parameters of a %s rule for the rules' version: %w", rule.Type, err)
		}
		values = append(values, rule.Type+"\x00"+string(canonical))
	}
	slices.Sort(values)
	sum := sha256.New()
	for _, value := range values {
		sum.Write([]byte(value))
		sum.Write([]byte{0xff})
	}
	return hex.EncodeToString(sum.Sum(nil)), nil
}

// unorderedRuleLists are the parameters of a rule that hold a set in a JSON list: the order in which
// GitHub lists the required status checks of a required_status_checks rule, or the merge methods a
// pull_request rule allows, means nothing.
var unorderedRuleLists = []string{"required_status_checks", "allowed_merge_methods"}

func requireParameter(rule BranchRuleEvidence, key string) error {
	var given map[string]json.RawMessage
	if err := json.Unmarshal(rule.Parameters, &given); err != nil || given[key] == nil || string(given[key]) == "null" {
		return fmt.Errorf("a %s rule without %s", rule.Type, key)
	}
	return nil
}

// sortRuleSets sorts each list of parameters that unorderedRuleLists names by the JSON encoding of
// its elements, in place.
func sortRuleSets(parameters any) error {
	object, ok := parameters.(map[string]any)
	if !ok {
		return nil
	}
	type element struct {
		value   any
		encoded string
	}
	for _, key := range unorderedRuleLists {
		list, ok := object[key].([]any)
		if !ok {
			continue
		}
		elements := make([]element, len(list))
		for i, value := range list {
			encoded, err := json.Marshal(value)
			if err != nil {
				return err
			}
			elements[i] = element{value: value, encoded: string(encoded)}
		}
		slices.SortStableFunc(elements, func(a, b element) int { return strings.Compare(a.encoded, b.encoded) })
		for i, e := range elements {
			list[i] = e.value
		}
	}
	return nil
}
