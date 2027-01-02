package model

import (
	"regexp"
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/reponame"
)

// The kinds of an external link: a pull request of GitHub, an issue of GitHub, and any other address.
const (
	ExternalLinkPullRequest = "github_pr"
	ExternalLinkGitHubIssue = "github_issue"
	ExternalLinkOther       = "url"
)

var gitHubNumberAddress = regexp.MustCompile(`(?s)^(?i:(https?)://github\.com)/((?:` + reponame.GitHubOwnerPattern +
	`)/(` + reponame.GitHubNamePattern + `))/(?i:(issues|pull))/([1-9][0-9]*)(/?(?:[?#].*)?)$`)

// GitHubNumberAddress is the parts of an address that names one issue or pull request of a GitHub
// repository. End is what follows the number: a slash, a query and a fragment, each where the address has it.
type GitHubNumberAddress struct {
	Scheme      string `json:"-" dispatch:"private"`
	Repo        string `json:"-" dispatch:"private"`
	PullRequest bool   `json:"-" dispatch:"private"`
	Number      string `json:"-" dispatch:"private"`
	End         string `json:"-" dispatch:"private"`
}

// ParseGitHubNumberAddress reads the parts in the spelling of the address. It is false for an address
// that names anything else, a page below an issue or a pull request included.
func ParseGitHubNumberAddress(address string) (GitHubNumberAddress, bool) {
	match := gitHubNumberAddress.FindStringSubmatch(address)
	if match == nil || match[3] == "." || match[3] == ".." {
		return GitHubNumberAddress{}, false
	}
	return GitHubNumberAddress{
		Scheme: match[1], Repo: match[2], PullRequest: strings.EqualFold(match[4], "pull"), Number: match[5], End: match[6],
	}, true
}

// ExternalLinkAt is the external link that an address makes: the address alone decides its kind.
func ExternalLinkAt(address string) ExternalLink {
	kind := ExternalLinkOther
	if named, ok := ParseGitHubNumberAddress(address); ok {
		kind = ExternalLinkGitHubIssue
		if named.PullRequest {
			kind = ExternalLinkPullRequest
		}
	}
	return ExternalLink{URL: address, Kind: kind}
}

// ExternalLinksAt is the external links of an issue that has these addresses, in their order. It is a
// list and never nil.
func ExternalLinksAt(addresses []string) []ExternalLink {
	links := make([]ExternalLink, len(addresses))
	for index, address := range addresses {
		links[index] = ExternalLinkAt(address)
	}
	return links
}
