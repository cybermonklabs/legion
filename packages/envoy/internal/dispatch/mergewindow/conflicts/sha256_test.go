package conflicts

import (
	"strings"
	"testing"
)

// TestTheWorkerTakesACommitOfEitherObjectForm: a question names its commits in its repository's
// object format, 40 hex digits in a SHA-1 repository and 64 in a SHA-256 one, and the worker takes
// either; any other length, and upper case, it refuses naming the field.
func TestTheWorkerTakesACommitOfEitherObjectForm(t *testing.T) {
	t.Parallel()
	for sha, taken := range map[string]bool{
		strings.Repeat("ab", 20): true,
		strings.Repeat("c7", 32): true,
		strings.Repeat("a", 63):  false,
		strings.Repeat("C7", 32): false,
	} {
		got, err := parseCommit("base", sha)
		if taken && (err != nil || got != sha) {
			t.Errorf("parseCommit(%q) = %q, %v; want it taken", sha, got, err)
		}
		if !taken && (err == nil || !strings.Contains(err.Error(), "base")) {
			t.Errorf("parseCommit(%q) = %q, %v; want a refusal naming base", sha, got, err)
		}
	}
}
