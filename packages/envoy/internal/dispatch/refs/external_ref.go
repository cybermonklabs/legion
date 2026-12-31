package refs

import (
	"regexp"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/reponame"
)

var externalRefPattern = regexp.MustCompile(`^(\S*)#([1-9][0-9]*)$`)

//go:fix inline
func ParseExternalRepo(raw string) (repo string, ok bool) {
	return reponame.ParseExternalRepo(raw)
}

//go:fix inline
func ParseGitHubRepo(raw string) (owner, name string, err error) {
	return reponame.ParseGitHubRepo(raw)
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

//go:fix inline
func ExternalRepo(owner, repo string) string {
	return reponame.ExternalRepo(owner, repo)
}
