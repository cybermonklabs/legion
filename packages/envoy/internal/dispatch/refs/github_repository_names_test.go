package refs

import (
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/githubtest"
)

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
