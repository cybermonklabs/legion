package githubapi

import (
	"strings"
	"testing"
)

// TestAWorkflowRunsReadOfASHA256CommitIsOneCommits: the web app reads the workflow runs of one
// commit by its whole id, which is 64 hex digits in a SHA-256 repository. The proxy forwards that
// read as it forwards one at 40 digits, and still refuses any other length. It fails at main,
// which takes 40 digits alone.
func TestAWorkflowRunsReadOfASHA256CommitIsOneCommits(t *testing.T) {
	t.Parallel()
	for query, want := range map[string]bool{
		"head_sha=" + strings.Repeat("c7", 32):                          true,
		"head_sha=" + strings.Repeat("C7", 32) + "&per_page=100&page=2": true,
		"head_sha=" + strings.Repeat("a", 40):                           true,
		"head_sha=" + strings.Repeat("a", 63):                           false,
		"head_sha=" + strings.Repeat("a", 65):                           false,
	} {
		if got := workflowRunsOfOneCommit(query); got != want {
			t.Errorf("workflowRunsOfOneCommit(%q) = %v, want %v", query, got, want)
		}
	}
}
