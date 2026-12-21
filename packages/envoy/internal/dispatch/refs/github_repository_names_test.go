package refs

import (
	"testing"

	"github.com/sjawhar/envoy/internal/githubtest"
)

// TestSharedRepositoryNameTable holds ParseGitHubRepo to the table the web app's repository
// boxes are held to. Dispatch's web app reads the repository a person types in an issue's
// repository box, a project's default repository, an architecture source and the deploy
// repository by the rule `@legion/contracts` exports
// (packages/contracts/src/github-repository-names.ts), so a box sends no name the routes
// refuse for its form. testdata/github-repository-names.json is the JSON copy of that
// module's GITHUB_REPOSITORY_NAMES, generated from it as the module says, and each row is a
// value passed to ParseGitHubRepo as it is, untrimmed, with the repository ParseGitHubRepo must
// answer, or null where it must refuse the value. So a change to this rule that the web's rule
// does not follow fails here, naming the row, where the table holds a row of the kind of value
// the change reads otherwise; no row holds a value the server reads more loosely than the web's
// rule (that module's comment names those). The table's one reader is githubtest.RepositoryNames,
// which the proxy's name tests share; a read with no accepted or no refused row fails there.
func TestSharedRepositoryNameTable(t *testing.T) {
	t.Parallel()
	for _, row := range githubtest.RepositoryNames(t, "testdata/github-repository-names.json") {
		owner, name, err := ParseGitHubRepo(row.Value)
		if row.Repository == nil {
			if err == nil {
				t.Errorf("ParseGitHubRepo(%q) = %q, %q, want a refusal", row.Value, owner, name)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseGitHubRepo(%q) refused it (%v), want %q, %q", row.Value, err, row.Repository.Owner, row.Repository.Name)
			continue
		}
		if owner != row.Repository.Owner || name != row.Repository.Name {
			t.Errorf("ParseGitHubRepo(%q) = %q, %q, want %q, %q", row.Value, owner, name, row.Repository.Owner, row.Repository.Name)
		}
	}
}
