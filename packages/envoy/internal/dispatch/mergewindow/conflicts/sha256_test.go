package conflicts

import (
	"strings"
	"testing"
)

// TestTheWorkerTakesACommitOfEitherObjectForm: a question names its commits in its repository's
// object format, 40 hex digits in a SHA-1 repository and 64 in a SHA-256 one, and the worker takes
// either, reading the clone's format off the first whole commit id it fetches (objectFormatOf);
// any other length, and upper case, it refuses naming the field.
func TestTheWorkerTakesACommitOfEitherObjectForm(t *testing.T) {
	t.Parallel()
	for sha, format := range map[string]string{
		strings.Repeat("ab", 20): "sha1",
		strings.Repeat("c7", 32): "sha256",
		strings.Repeat("a", 63):  "",
		strings.Repeat("C7", 32): "",
	} {
		got, err := parseCommit("base", sha)
		if format != "" && (err != nil || got != sha) {
			t.Errorf("parseCommit(%q) = %q, %v; want it taken", sha, got, err)
		}
		if format == "" && (err == nil || !strings.Contains(err.Error(), "base")) {
			t.Errorf("parseCommit(%q) = %q, %v; want a refusal naming base", sha, got, err)
		}
		if objectFormatOf(sha) != format {
			t.Errorf("objectFormatOf(%q) = %q, want %q", sha, objectFormatOf(sha), format)
		}
	}
}
