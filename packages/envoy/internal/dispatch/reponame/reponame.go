// Package reponame holds the rule for the repository names Dispatch reads: the form it stores one in,
// and the names GitHub allows. It reads no table and imports no package of the server, so every
// subject may use it.
package reponame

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
	repoOwnerPattern    = regexp.MustCompile(`^` + GitHubOwnerPattern + `$`)
	repoNamePattern     = regexp.MustCompile(`^` + GitHubNamePattern + `$`)
	externalRepoPattern = regexp.MustCompile(`^([^/\s]+)/([^/\s#]+)$`)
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

func ParseExternalRepo(raw string) (repo string, ok bool) {
	match := externalRepoPattern.FindStringSubmatch(raw)
	if match == nil {
		return "", false
	}
	return ExternalRepo(match[1], match[2]), true
}

func ParseGitHubRepo(raw string) (owner, name string, err error) {
	repo, ok := ParseExternalRepo(raw)
	if !ok {
		return "", "", fmt.Errorf("repository %q is not an owner/name: two halves joined by one /, with no space, tab or line break, and no # in the name", raw)
	}
	return SplitGitHubRepo(repo)
}

func ExternalRepo(owner, repo string) string {
	owner = strings.ToLower(strings.TrimSpace(owner))
	repo = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(repo)), ".git")
	return owner + "/" + repo
}

// Path is the repository that a route's {owner} and {repo} name. A space around the pair is no part
// of its name, and the error names the pair as it came.
func Path(owner, repo string) (string, string, error) {
	raw := owner + "/" + repo
	owner, name, err := ParseGitHubRepo(strings.TrimSpace(raw))
	if err != nil {
		return "", "", fmt.Errorf(`the path must name a repository "owner/name" (got %q)`, raw)
	}
	return owner, name, nil
}

// Key is the repository that a request's repo key names. A space around the value is no part of the
// name, and the error names the value as it came.
func Key(raw string) (owner, name string, err error) {
	owner, name, err = ParseGitHubRepo(strings.TrimSpace(raw))
	if err != nil {
		return "", "", fmt.Errorf(`repo must name a repository "owner/name" (got %q)`, raw)
	}
	return owner, name, nil
}
