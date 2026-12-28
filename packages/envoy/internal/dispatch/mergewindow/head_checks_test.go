package mergewindow_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/checknames"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

// RequiredHeadChecks keeps merge-bot, which the rules that judge a head's checks take only from an
// App other than the bot's own (TestOnlyTheBotsOwnMergeBotHoldsNoReadiness), and drops the
// window's check by either name.
func TestRequiredHeadChecksAreTheRulesetsChecks(t *testing.T) {
	priority := mergewindow.HeadCheckPriority{VerdictJob: "ci-ok", OwnCIJob: "ci"}
	for _, tc := range []struct {
		name        string
		rules, want []string
	}{
		{"ruleset", []string{"pr-title", "merge-bot", "ci-ok", "merge-window", "pr-title"}, []string{"ci-ok", "pr-title", "merge-bot"}},
		{"one-job ruleset", []string{"private-names", "merge-bot", "ci", "merge-window"}, []string{"ci", "private-names", "merge-bot"}},
		{"no ci-ok", []string{"custom", "merge-window"}, []string{"custom"}},
		{"the window's check by its other name", []string{"Legion merge order", "ci-ok"}, []string{"ci-ok"}},
		{"none", nil, []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := mergewindow.RequiredHeadChecks(tc.rules, priority)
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
			name, failed := mergewindow.FirstUnsuccessfulCheck(mergewindow.PullRequest{SuccessfulChecks: tc.successful, PassedChecks: required}, required, nil)
			if name != tc.want || failed != (tc.want != "") {
				t.Fatalf("first unsuccessful = %q %t, want %q", name, failed, tc.want)
			}
		})
	}
}

func TestFirstUnsuccessfulCheckUsesConfiguredPriority(t *testing.T) {
	t.Parallel()
	const ordinary, ownJob, verdictJob = "Source review", "Branch validation", "Group result"
	required := []string{ordinary, ownJob, verdictJob, "ci-ok", "ci"}
	rules := append(slices.Clone(required), checknames.MergeWindowCheck, checknames.MergeOrderCheck)
	priority := mergewindow.HeadCheckPriority{VerdictJob: verdictJob, OwnCIJob: ownJob}
	for _, tc := range []struct {
		name       string
		priority   mergewindow.HeadCheckPriority
		successful []string
		want       string
	}{
		{name: "aggregate verdict first", priority: priority, want: verdictJob},
		{name: "own pull request job next", priority: priority, successful: []string{verdictJob}, want: ownJob},
		{name: "ordinary check next", priority: priority, successful: []string{verdictJob, ownJob}, want: ordinary},
		{name: "ruleset order without names", want: ordinary},
		{name: "own pull request job without an aggregate verdict", priority: mergewindow.HeadCheckPriority{OwnCIJob: ownJob}, want: ownJob},
		{name: "window outputs are excluded even if configured", successful: required,
			priority: mergewindow.HeadCheckPriority{VerdictJob: checknames.MergeWindowCheck, OwnCIJob: checknames.MergeOrderCheck}},
		{name: "all required checks passed", priority: priority, successful: required},
	} {
		t.Run(tc.name, func(t *testing.T) {
			checks := mergewindow.RequiredHeadChecks(rules, tc.priority)
			pr := mergewindow.PullRequest{PassedChecks: rules, SuccessfulChecks: tc.successful}
			name, failed := mergewindow.FirstUnsuccessfulCheck(pr, checks, nil)
			if name != tc.want || failed != (tc.want != "") {
				t.Fatalf("first unsuccessful = %q, %t; want %q, %t", name, failed, tc.want, tc.want != "")
			}
		})
	}
}
