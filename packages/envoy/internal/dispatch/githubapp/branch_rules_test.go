package githubapp

import (
	"encoding/json"
	"testing"
)

// The rules' Version changes with any change GitHub makes to a rule that applies, a parameter the
// window does not read and a rule type it does not read among them, and does not change with the
// order of the rules or the encoding of their parameters, so two reads of the same rules give one
// version whichever token read them.
//
// Fails where the version hashes only the parts BranchRulesOf reads (the strict status check policy,
// a required reviewer's team or a new rule type would not change it), or where it hashes GitHub's
// bytes as sent (a reordered answer would change it).
func TestTheRulesVersionCountsEveryRuleAndNoOrder(t *testing.T) {
	t.Parallel()
	rule := func(kind, parameters string) BranchRuleEvidence {
		return BranchRuleEvidence{Type: kind, Parameters: json.RawMessage(parameters)}
	}
	checks := rule("required_status_checks", `{"strict_required_status_checks_policy":false,"required_status_checks":[{"context":"ci-ok","integration_id":15368}]}`)
	reviews := rule("pull_request", `{"required_approving_review_count":1,"required_reviewers":[{"minimum_approvals":1,"reviewer":{"id":7,"type":"Team"}}]}`)
	version := func(rules ...BranchRuleEvidence) string {
		t.Helper()
		result, err := BranchRulesOf(rules)
		if err != nil || result.Version == "" {
			t.Fatalf("the rules %+v: version %q, %v", rules, result.Version, err)
		}
		return result.Version
	}
	base := version(checks, reviews)
	for _, row := range []struct {
		name  string
		rules []BranchRuleEvidence
		same  bool
	}{
		{"the rules in another order", []BranchRuleEvidence{reviews, checks}, true},
		{"the parameters in another order and spacing", []BranchRuleEvidence{
			rule("required_status_checks", `{ "required_status_checks": [ {"integration_id": 15368, "context": "ci-ok"} ], "strict_required_status_checks_policy": false }`),
			reviews}, true},
		{"the strict status check policy turned on", []BranchRuleEvidence{
			rule("required_status_checks", `{"strict_required_status_checks_policy":true,"required_status_checks":[{"context":"ci-ok","integration_id":15368}]}`),
			reviews}, false},
		{"another team as the required reviewer", []BranchRuleEvidence{checks,
			rule("pull_request", `{"required_approving_review_count":1,"required_reviewers":[{"minimum_approvals":1,"reviewer":{"id":8,"type":"Team"}}]}`)}, false},
		{"a rule type the window does not read", []BranchRuleEvidence{checks, reviews, rule("non_fast_forward", "")}, false},
	} {
		if got := version(row.rules...); (got == base) != row.same {
			t.Errorf("%s: version %q against %q; want the same: %t", row.name, got, base, row.same)
		}
	}
}

// The rules' Version does not change with the order in which GitHub lists the required status
// checks of a rule or the merge methods it allows: each is a set, so two reads of the same rules
// that list them in another order give one version. A rule whose checks or methods differ gives
// another (the control).
//
// Fails where the version hashes those lists in the order GitHub sent them, so a reordered answer
// reads as changed rules and the merge bot waits for a judgment no change asked for.
func TestTheRulesVersionCountsNoOrderOfChecksOrMergeMethods(t *testing.T) {
	t.Parallel()
	rule := func(kind, parameters string) BranchRuleEvidence {
		return BranchRuleEvidence{Type: kind, Parameters: json.RawMessage(parameters)}
	}
	version := func(rules ...BranchRuleEvidence) string {
		t.Helper()
		result, err := BranchRulesOf(rules)
		if err != nil || result.Version == "" {
			t.Fatalf("the rules %+v: version %q, %v", rules, result.Version, err)
		}
		return result.Version
	}
	checks := func(list string) BranchRuleEvidence {
		return rule("required_status_checks", `{"strict_required_status_checks_policy":false,"required_status_checks":[`+list+`]}`)
	}
	methods := func(list string) BranchRuleEvidence {
		return rule("pull_request", `{"required_approving_review_count":1,"allowed_merge_methods":[`+list+`]}`)
	}
	ciOK, mergeBot := `{"context":"ci-ok","integration_id":15368}`, `{"context":"merge-bot","integration_id":5341240}`
	base := version(checks(ciOK+","+mergeBot), methods(`"squash","merge"`))
	for _, row := range []struct {
		name  string
		rules []BranchRuleEvidence
		same  bool
	}{
		{"the required checks in another order", []BranchRuleEvidence{checks(mergeBot + "," + ciOK), methods(`"squash","merge"`)}, true},
		{"the merge methods in another order", []BranchRuleEvidence{checks(ciOK + "," + mergeBot), methods(`"merge","squash"`)}, true},
		{"both in another order", []BranchRuleEvidence{methods(`"merge","squash"`), checks(mergeBot + "," + ciOK)}, true},
		{"control: a required check fewer", []BranchRuleEvidence{checks(ciOK), methods(`"squash","merge"`)}, false},
		{"control: a merge method fewer", []BranchRuleEvidence{checks(ciOK + "," + mergeBot), methods(`"merge"`)}, false},
	} {
		if got := version(row.rules...); (got == base) != row.same {
			t.Errorf("%s: version %q against %q; want the same: %t", row.name, got, base, row.same)
		}
	}
}

// A rule that requires checks, reviews or code scanning tools, whose answer lacks the parameter
// that says which, or lists a check or tool with no name, cannot tell what it requires:
// BranchRulesOf refuses the rules, so the window leaves them unread and judges no pull request
// ready by them. A rule that lists no checks, and a rule type the window does not read, still read.
//
// Fails where a required_status_checks rule with no parameters, or with a check of no context,
// decodes as one that requires no check, so the window judges a pull request ready while that
// rule's checks have not passed and the merge bot's staging list leaves them out.
func TestARuleWithoutItsRequirementIsUnread(t *testing.T) {
	t.Parallel()
	rule := func(kind, parameters string) BranchRuleEvidence {
		return BranchRuleEvidence{Type: kind, Parameters: json.RawMessage(parameters)}
	}
	for _, row := range []struct {
		name string
		rule BranchRuleEvidence
		read bool
	}{
		{"required checks with no parameters", rule("required_status_checks", ""), false},
		{"required checks with null parameters", rule("required_status_checks", "null"), false},
		{"required checks with no list", rule("required_status_checks", `{"strict_required_status_checks_policy":false}`), false},
		{"required checks with a null list", rule("required_status_checks", `{"required_status_checks":null}`), false},
		{"reviews with no parameters", rule("pull_request", ""), false},
		{"reviews with no approval count", rule("pull_request", `{"require_code_owner_review":true}`), false},
		{"code scanning with no tools", rule("code_scanning", `{}`), false},
		{"required checks with a check of no context", rule("required_status_checks", `{"required_status_checks":[{}]}`), false},
		{"code scanning with a null tool", rule("code_scanning", `{"code_scanning_tools":[null]}`), false},
		{"code scanning with a tool of no name", rule("code_scanning", `{"code_scanning_tools":[{"tool":""}]}`), false},
		{"control: required checks with an empty list", rule("required_status_checks", `{"required_status_checks":[]}`), true},
		{"control: reviews with no approvals", rule("pull_request", `{"required_approving_review_count":0}`), true},
		{"control: code scanning with a tool", rule("code_scanning", `{"code_scanning_tools":[{"tool":"CodeQL"}]}`), true},
		{"control: a rule type the window does not read", rule("non_fast_forward", ""), true},
	} {
		checks := rule("required_status_checks", `{"required_status_checks":[{"context":"ci-ok","integration_id":15368}]}`)
		result, err := BranchRulesOf([]BranchRuleEvidence{checks, row.rule})
		if read := err == nil; read != row.read {
			t.Errorf("%s: read %t (%v, required %v), want %t", row.name, read, err, result.Required, row.read)
		}
	}
}

// Each rule type BranchRulesOf reads is one entry of ruleReads, beside the parameter that says what
// it requires, so a rule type is added in one place and its requirement is added with it: an entry
// that names a parameter refuses a bare rule of its type, and an entry that names none, as
// merge_queue, reads one.
//
// Fails where the rule types are named twice, once in the switch that reads them and once in the
// map of the parameters they require: there is no ruleReads, so the test does not build.
func TestEachRuleTypeBranchRulesOfReadsNamesItsRequirement(t *testing.T) {
	t.Parallel()
	if len(ruleReads) == 0 {
		t.Fatal("ruleReads names no rule type, so this test checks nothing")
	}
	for ruleType, reader := range ruleReads {
		_, err := BranchRulesOf([]BranchRuleEvidence{{Type: ruleType}})
		if refused := err != nil; refused != (reader.requires != "") {
			t.Errorf("a bare %s rule: %v; want refused: %t (it requires %q)", ruleType, err, reader.requires != "", reader.requires)
		}
	}
	for _, ruleType := range []string{"pull_request", "required_status_checks", "code_scanning"} {
		if ruleReads[ruleType].requires == "" {
			t.Errorf("ruleReads names no parameter that a %s rule requires", ruleType)
		}
	}
	if result, err := BranchRulesOf([]BranchRuleEvidence{{Type: "merge_queue"}}); err != nil || !result.MergeQueue {
		t.Errorf("a bare merge_queue rule: merge queue %t, %v; want read", result.MergeQueue, err)
	}
}
