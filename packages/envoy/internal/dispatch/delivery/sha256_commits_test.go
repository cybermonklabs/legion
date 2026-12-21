package delivery

import (
	"strings"
	"testing"
)

// sha256Commit is a commit of a SHA-256 repository: 64 lowercase hex digits.
var sha256Commit = strings.Repeat("c7", 32)

// TestASynchronizeOfASHA256RepositoryNamesTheHeadItReplaced: the `before` of a `synchronize` push
// in a SHA-256 repository is a 64-digit commit, the head the push replaced, which the head write
// keeps as a former head. Its zero commit, 64 zeros, names no head, as 40 zeros do in a SHA-1
// repository. It fails at main, which takes only 40 digits.
func TestASynchronizeOfASHA256RepositoryNamesTheHeadItReplaced(t *testing.T) {
	t.Parallel()
	for given, want := range map[string]string{
		sha256Commit:                  sha256Commit,
		strings.Repeat("ab", 20):      strings.Repeat("ab", 20),
		strings.Repeat("0", 64):       "",
		strings.Repeat("0", 40):       "",
		strings.Repeat("a", 63):       "",
		strings.ToUpper(sha256Commit): "",
	} {
		if before, reopened := envelopeHeadMove(map[string]string{"action": "synchronize", "before": given}); before != want || reopened {
			t.Errorf("a synchronize with before %q names %q (reopened %v), want %q", given, before, reopened, want)
		}
	}
}
