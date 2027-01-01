package delivery

import (
	"strings"
	"testing"
)

var sha256Commit = strings.Repeat("c7", 32)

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
