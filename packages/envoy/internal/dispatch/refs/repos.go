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

func RepoKey(repo string) string {
	if parsed, ok := ParseExternalRepo(repo); ok {
		return parsed
	}
	return strings.ToLower(repo)
}
