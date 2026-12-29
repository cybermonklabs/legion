package refs

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/reponame"
)

//go:fix inline
const (
	GitHubOwnerPattern = reponame.GitHubOwnerPattern
	GitHubNamePattern  = reponame.GitHubNamePattern
)

var ErrNotGitHubRepo = reponame.ErrNotGitHubRepo

//go:fix inline
func SplitGitHubRepo(full string) (owner, name string, err error) {
	return reponame.SplitGitHubRepo(full)
}

// RepoKey is the key a repository's rows are compared by without case: repo in the form Dispatch
// stores one it reads (ParseExternalRepo, which lower-cases it and trims one trailing `.git` off
// its name), where repo has that shape, and else repo lower-cased. The results read keys each head
// of a check CI proves by it, and the architecture importer each version of a repository's CI
// checks map (ci_check_maps.repo) and the row that names the version in force
// (ci_check_map_heads.repo), so the read finds the rows the import stored.
func RepoKey(repo string) string {
	if parsed, ok := ParseExternalRepo(repo); ok {
		return parsed
	}
	return strings.ToLower(repo)
}

// NamesEither reports whether name is repo or headRepo, compared without case: the one test of "a
// repository names this head", for a result's commit_repo, a ci_repo and a scope (INFRA-3663 PR B).
// An empty name names nothing.
func NamesEither(repo, headRepo, name string) bool {
	return name != "" && (strings.EqualFold(name, repo) || strings.EqualFold(name, headRepo))
}
