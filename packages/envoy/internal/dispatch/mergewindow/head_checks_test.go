package mergewindow_test

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/mergewindow"
)

// RequiredHeadChecks keeps merge-bot, which the rules that judge a head's checks take only from an
// App other than the bot's own (TestOnlyTheBotsOwnMergeBotHoldsNoReadiness), and drops the
// window's check by either name.
func TestRequiredHeadChecksAreTheRulesetsChecks(t *testing.T) {
	for _, tc := range []struct {
		name        string
		rules, want []string
	}{
		{"ruleset", []string{"pr-title", "merge-bot", "ci-ok", "merge-window", "pr-title"}, []string{"ci-ok", "pr-title", "merge-bot"}},
		{"one-job ruleset", []string{"Dispatch verification", "merge-bot", "ci", "merge-window"}, []string{"ci", "Dispatch verification", "merge-bot"}},
		{"no ci-ok", []string{"custom", "merge-window"}, []string{"custom"}},
		{"the window's check by its other name", []string{"Legion merge order", "ci-ok"}, []string{"ci-ok"}},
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
	required := []string{"ci-ok", "pr-title", "check-metadata"}
	for _, tc := range []struct {
		name       string
		successful []string
		want       string
	}{
		{"all", []string{"check-metadata", "pr-title", "ci-ok", "other"}, ""},
		{"first", []string{"pr-title", "check-metadata"}, "ci-ok"},
		{"later", []string{"ci-ok"}, "pr-title"},
		{"dynamic", []string{"ci-ok", "pr-title"}, "check-metadata"},
		{"none", nil, "ci-ok"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			name, failed := mergewindow.FirstUnsuccessfulCheck(mergewindow.PullRequest{SuccessfulChecks: tc.successful, PassedChecks: required}, required, nil)
			if name != tc.want || failed != (tc.want != "") {
				t.Fatalf("first unsuccessful = %q %t, want %q", name, failed, tc.want)
			}
		})
	}
}
