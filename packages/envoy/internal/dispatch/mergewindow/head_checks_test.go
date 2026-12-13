package mergewindow_test

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/mergewindow"
)

func TestRequiredHeadChecksUnionsOnlyApplicableChecks(t *testing.T) {
	for _, tc := range []struct {
		name, repo, base string
		rules, want      []string
	}{
		{"default", "cybermonklabs/legion", "main", []string{"pr-title", "merge-bot", "custom", "merge-window", "custom"}, []string{"ci-ok", "pr-title", "private-names", "custom"}},
		{"stacked", "cybermonklabs/legion", "lower", []string{"private-names", "custom"}, []string{"ci-ok", "pr-title", "custom"}},
		{"other", "theorem-labs/agent-infra", "main", []string{"custom", "merge-window"}, []string{"ci-ok", "custom"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := mergewindow.RequiredHeadChecks(tc.repo, "main", tc.base, tc.rules)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("checks = %v, want %v", got, tc.want)
			}
		})
	}
}
