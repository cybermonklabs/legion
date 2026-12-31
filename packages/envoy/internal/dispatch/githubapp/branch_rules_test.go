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
