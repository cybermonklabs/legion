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

// SplitGitHubRepo splits full, an `owner/name` as a GitHub path is built from it, into the two
// halves that path takes, each held to the names GitHub allows: the owner to gitHubOwner, and the
// name to gitHubName twice, as it is and once one trailing `.git` is trimmed. The bound is the
// name's as it goes into the path, so `acme/<96 characters>.git` is taken and
// `acme/<100 characters>.git`, whose name would reach GitHub as 104 characters, is refused. The
// trimmed name is held to the rule as well because GitHub strips a trailing `.git` from a name at
// creation, and a name Dispatch stores can end in one (ExternalRepo trims one `.git` and no
// more): `acme/.git.git` and `acme/...git.git` written are `acme/.git` and `acme/...git` stored,
// which are empty and `..` once that `.git` is trimmed, so no repository GitHub holds is called
// by them, and this refuses them. A route that takes a name from a person canonicalises it first
// and puts the form it stores to this (ParseGitHubRepo), so a name written with the suffix is
// bounded as it is stored: `acme/<100 characters>.git` written is the 100 characters. The halves
// come back as full spells them, so a caller keeps its own case and its own suffix; the refusal
// is ErrNotGitHubRepo, naming full.
//
// It is the rule the routes and these readers read. The API routes that take a repository from a
// person put the canonical form they store to it and refuse a name it refuses, each through
// ParseGitHubRepo (api's parseSourceRepo, and parseIssueRepo, which an issue's own repository
// and a project's default repository are read by). Delivery, wherever it turns a stored name into a
// GitHub path, cireconcile's splitRepo, the architecture importer's resolve and api's readCIRuns
// each refuse one there, so a name stored before the routes held it to the rule, or by direct
// SQL, reaches GitHub through none of them. Delivery's linked pull requests
// (linkedPullRequestTerms) read a link's owner and name in SQL by the same patterns
// (GitHubOwnerPattern, GitHubNamePattern), and refuse a name of `.` or `..` there; a read that
// puts such a repository into a GitHub path splits it here.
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
