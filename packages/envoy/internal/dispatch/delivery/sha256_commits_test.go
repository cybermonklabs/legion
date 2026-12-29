package delivery

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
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

func TestAPushRunOfASHA256RepositoryNamesTheCommitItCalledMainsAt(t *testing.T) {
	t.Parallel()
	const repository = "example-org/example-repo"
	run := FetchedRun{Repository: repository, ReferencedWorkflows: []ReferencedWorkflow{{
		Path: repository + "/" + contracts.CIResultsPath + "@" + ciResultsRef, Ref: ciResultsRef, SHA: sha256Commit,
	}}}
	if commit, why := calledMains(run); commit != sha256Commit || why != "" {
		t.Fatalf("calledMains answered %q, %q; want %s and no refusal", commit, why, sha256Commit)
	}
}
