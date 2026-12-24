package refs

import (
	"fmt"
	"regexp"
	"strings"
)

var (
	externalRepoPattern = regexp.MustCompile(`^([^/\s]+)/([^/\s#]+)$`)
	externalRefPattern  = regexp.MustCompile(`^(\S*)#([1-9][0-9]*)$`)
)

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

func ParseExternalRef(ref string) (repo, number string, ok bool) {
	match := externalRefPattern.FindStringSubmatch(strings.TrimSpace(ref))
	if match == nil {
		return "", "", false
	}
	if repo, ok = ParseExternalRepo(match[1]); !ok {
		return "", "", false
	}
	return repo, match[2], true
}

func ExternalRepo(owner, repo string) string {
	owner = strings.ToLower(strings.TrimSpace(owner))
	repo = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(repo)), ".git")
	return owner + "/" + repo
}
