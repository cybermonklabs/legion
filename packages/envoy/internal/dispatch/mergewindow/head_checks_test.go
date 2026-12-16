package mergewindow_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// The bot requires at a head exactly the ruleset's checks, ci-ok first, without the window's and
// its own: no repository adds a check of its own, and a stacked head is held to the same checks.
func TestRequiredHeadChecksAreTheRulesetsChecks(t *testing.T) {
	for _, tc := range []struct {
		name        string
		rules, want []string
	}{
		{"ruleset", []string{"pr-title", "merge-bot", "ci-ok", "merge-window", "pr-title"}, []string{"ci-ok", "pr-title"}},
		{"no ci-ok", []string{"custom", "merge-window"}, []string{"custom"}},
		{"none", nil, []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := mergewindow.RequiredHeadChecks(tc.rules)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("checks = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestFirstUnsuccessfulCheckNamesTheFirstRequiredCheckWithoutStrictSuccess(t *testing.T) {
	required := []string{"ci-ok", "pr-title", "private-names"}
	for _, tc := range []struct {
		name       string
		successful []string
		want       string
	}{
		{"all", []string{"private-names", "pr-title", "ci-ok", "other"}, ""},
		{"first", []string{"pr-title", "private-names"}, "ci-ok"},
		{"later", []string{"ci-ok"}, "pr-title"},
		{"none", nil, "ci-ok"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			name, failed := mergewindow.FirstUnsuccessfulCheck(mergewindow.PullRequest{SuccessfulChecks: tc.successful, PassedChecks: required}, required)
			if name != tc.want || failed != (tc.want != "") {
				t.Fatalf("first unsuccessful = %q %t, want %q", name, failed, tc.want)
			}
		})
	}
}
