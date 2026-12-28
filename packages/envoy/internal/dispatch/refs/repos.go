package refs

import (
	"errors"
	"fmt"
	"regexp"
	"strings"
)

const (
	GitHubOwnerPattern = `[A-Za-z0-9][A-Za-z0-9_-]{0,38}`
	GitHubNamePattern  = `[A-Za-z0-9._-]+`
)

var (
	repoOwnerPattern = regexp.MustCompile(`^` + GitHubOwnerPattern + `$`)
	repoNamePattern  = regexp.MustCompile(`^` + GitHubNamePattern + `$`)
)

const repoNameMax = 100

func gitHubOwner(owner string) bool {
	return repoOwnerPattern.MatchString(owner)
}

func gitHubName(name string) bool {
	return name != "." && name != ".." && len(name) <= repoNameMax && repoNamePattern.MatchString(name)
}

var ErrNotGitHubRepo = errors.New("not an owner/name GitHub allows")

func SplitGitHubRepo(full string) (owner, name string, err error) {
	owner, name, found := strings.Cut(full, "/")
	if !found || !gitHubOwner(owner) || !gitHubName(name) || !gitHubName(strings.TrimSuffix(strings.ToLower(name), ".git")) {
		return "", "", fmt.Errorf("repository %q is %w: an owner of letters, digits, - and _, and a name of 1 to 100 letters, digits, ., - and _ that is not . or .., nor empty, . or .. once a trailing .git is trimmed", full, ErrNotGitHubRepo)
	}
	return owner, name, nil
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
