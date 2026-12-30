package githubapp

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func ruleEvidence(t *testing.T, kind string, parameters any) BranchRuleEvidence {
	t.Helper()
	rule := BranchRuleEvidence{Type: kind}
	if parameters != nil {
		raw, err := json.Marshal(parameters)
		if err != nil {
			t.Fatal(err)
		}
		rule.Parameters = raw
	}
	return rule
}

// Fails if the aggregate drops a check's App, a code-scanning tool, a review flag or the merge
// methods that every pull_request rule allows.
func TestBranchRulesOfAggregatesEveryRule(t *testing.T) {
	t.Parallel()
	got, err := BranchRulesOf([]BranchRuleEvidence{
		ruleEvidence(t, "required_status_checks", map[string]any{"required_status_checks": []any{
			map[string]any{"context": "ci", "integration_id": 15368}, map[string]any{"context": "merge-bot", "integration_id": 99},
			map[string]any{"context": "lint"}}}),
		ruleEvidence(t, "code_scanning", map[string]any{"code_scanning_tools": []any{map[string]any{"tool": "CodeQL"}}}),
		ruleEvidence(t, "pull_request", map[string]any{"required_approving_review_count": 1, "require_code_owner_review": true,
			"allowed_merge_methods": []string{"squash", "merge"}}),
		ruleEvidence(t, "pull_request", map[string]any{"required_approving_review_count": 2, "required_review_thread_resolution": true,
			"allowed_merge_methods": []string{"rebase", "squash"}}),
		ruleEvidence(t, "required_linear_history", nil),
	})
	if err != nil {
		t.Fatal(err)
	}
	want := BranchRuleResult{
		Required:     []string{"CodeQL", "ci", "lint", "merge-bot"},
		CheckApps:    map[string][]int64{"ci": {15368}, "merge-bot": {99}},
		Reviews:      ReviewRule{Approvals: 2, CodeOwners: true, ThreadResolution: true},
		MergeMethods: []string{"squash"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("BranchRulesOf = %+v, want %+v", got, want)
	}
	none, err := BranchRulesOf([]BranchRuleEvidence{ruleEvidence(t, "merge_queue", map[string]any{"merge_method": "SQUASH"})})
	if err != nil || none.MergeMethods != nil || !none.MergeQueue || len(none.Required) != 0 {
		t.Fatalf("a merge_queue rule alone = %+v, %v; want a merge queue, no required check and no merge method rule", none, err)
	}
}

// Fails if a ruleset GitHub does not enforce on the branch counts, if one it enforces is left out,
// or if a ruleset whose rules are not known reads as one with no rules.
func TestRulesetsForTakesTheRulesetsGitHubEnforcesOnTheBranch(t *testing.T) {
	t.Parallel()
	checks := func(name string) []BranchRuleEvidence {
		return []BranchRuleEvidence{ruleEvidence(t, "required_status_checks", map[string]any{
			"required_status_checks": []any{map[string]any{"context": name}}})}
	}
	ruleset := func(id int64, enforcement string, include []string, rules []BranchRuleEvidence) BranchRulesetSnapshot {
		s := BranchRulesetSnapshot{ID: id, Target: "branch", Enforcement: enforcement, Rules: rules}
		if include != nil {
			s.Conditions.RefName = &RulesetRefNameCondition{Include: include}
		}
		return s
	}
	noInclude := ruleset(1, "active", nil, checks("ci"))
	noInclude.Conditions.RefName = &RulesetRefNameCondition{Exclude: []string{"refs/heads/release"}}
	for _, tc := range []struct {
		name      string
		branch    string
		isDefault bool
		rulesets  []BranchRulesetSnapshot
		want      []string
		wrong     string
	}{
		{name: "active_default_branch", branch: "main", isDefault: true,
			rulesets: []BranchRulesetSnapshot{ruleset(1, "active", []string{"~DEFAULT_BRANCH"}, checks("ci"))}, want: []string{"ci"}},
		{name: "default_condition_on_another_branch", branch: "release",
			rulesets: []BranchRulesetSnapshot{ruleset(1, "active", []string{"~DEFAULT_BRANCH"}, checks("ci"))}, want: []string{}},
		{name: "named_ref", branch: "main",
			rulesets: []BranchRulesetSnapshot{ruleset(1, "active", []string{"refs/heads/main"}, checks("ci")),
				ruleset(2, "active", []string{"refs/heads/release"}, checks("release-only"))}, want: []string{"ci"}},
		{name: "no_ref_condition_applies", branch: "main", isDefault: true,
			rulesets: []BranchRulesetSnapshot{ruleset(1, "active", nil, checks("ci"))}, want: []string{"ci"}},
		{name: "disabled_and_evaluate_left_out", branch: "main", isDefault: true,
			rulesets: []BranchRulesetSnapshot{ruleset(1, "disabled", []string{"~ALL"}, checks("off")),
				ruleset(2, "evaluate", []string{"~ALL"}, checks("trial")), ruleset(3, "active", []string{"~ALL"}, checks("ci"))}, want: []string{"ci"}},
		{name: "tag_target_left_out", branch: "main", isDefault: true,
			rulesets: []BranchRulesetSnapshot{{ID: 1, Target: "tag", Enforcement: "active", Rules: checks("tags")}}, want: []string{}},
		{name: "no_ruleset", branch: "main", isDefault: true, want: []string{}},
		{name: "unknown_rules", branch: "main", isDefault: true,
			rulesets: []BranchRulesetSnapshot{ruleset(7, "active", []string{"~ALL"}, nil)}, wrong: "ruleset 7"},
		{name: "unknown_rules_of_a_ruleset_elsewhere", branch: "main", isDefault: true,
			rulesets: []BranchRulesetSnapshot{ruleset(7, "active", []string{"refs/heads/release"}, nil)}, want: []string{}},
		{name: "unknown_pattern", branch: "main", isDefault: true,
			rulesets: []BranchRulesetSnapshot{ruleset(8, "active", []string{`refs/heads/\main`}, checks("ci"))}, wrong: "ruleset 8"},
		{name: "no_include_list_applies", branch: "main", isDefault: true,
			rulesets: []BranchRulesetSnapshot{noInclude}, want: []string{"ci"}},
		{name: "empty_include_list_left_out", branch: "main", isDefault: true,
			rulesets: []BranchRulesetSnapshot{ruleset(1, "active", []string{}, checks("ci"))}, want: []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := RulesetsFor(tc.branch, tc.isDefault, tc.rulesets)
			if tc.wrong != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wrong) {
					t.Fatalf("RulesetsFor = %+v, %v; want an error naming %s", got, err, tc.wrong)
				}
				return
			}
			if err != nil || !reflect.DeepEqual(got.Required, tc.want) {
				t.Fatalf("RulesetsFor required %v, %v; want %v", got.Required, err, tc.want)
			}
		})
	}
}
