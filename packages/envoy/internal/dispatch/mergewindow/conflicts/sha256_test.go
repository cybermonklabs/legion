package conflicts

import (
	"strings"
	"testing"
)

// TestTheWorkerTakesASHA256RepositorysCommits: a question about a SHA-256 repository names its
// commits in 64 hex digits, which the worker takes as it takes 40; any other length, and upper
// case, it refuses naming the field. It fails at main, which takes 40 digits alone.
func TestTheWorkerTakesASHA256RepositorysCommits(t *testing.T) {
	t.Parallel()
	for sha, want := range map[string]bool{
		strings.Repeat("c7", 32): true,
		strings.Repeat("ab", 20): true,
		strings.Repeat("a", 63):  false,
		strings.Repeat("C7", 32): false,
	} {
		got, err := parseCommit("base", sha)
		if want && (err != nil || got != sha) {
			t.Errorf("parseCommit(%q) = %q, %v; want it taken", sha, got, err)
		}
		if !want && (err == nil || !strings.Contains(err.Error(), "base")) {
			t.Errorf("parseCommit(%q) = %q, %v; want a refusal naming base", sha, got, err)
		}
	}
}
