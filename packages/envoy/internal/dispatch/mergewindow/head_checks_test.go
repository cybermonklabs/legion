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
		{"default", "cybermonklabs/legion", "main", []string{"pr-title", "merge-bot", "custom", "merge-window", "custom"}, []string{"pr-title", "custom", "ci-ok", "private-names"}},
		{"stacked", "cybermonklabs/legion", "lower", []string{"private-names", "custom"}, []string{"custom", "ci-ok", "pr-title"}},
		{"other", "example-org/other-repo", "main", []string{"custom", "merge-window"}, []string{"custom", "ci-ok"}},
		{"other stacked", "example-org/other-repo", "lower", []string{"private-names", "custom"}, []string{"private-names", "custom", "ci-ok"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := mergewindow.RequiredHeadChecks(tc.repo, "main", tc.base, tc.rules)
			if !slices.Equal(got, tc.want) {
				t.Fatalf("checks = %v, want %v", got, tc.want)
			}
		})
	}
}
