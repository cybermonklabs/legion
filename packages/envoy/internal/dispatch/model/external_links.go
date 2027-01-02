package model

import (
	"cmp"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"golang.org/x/net/idna"
)

// The kinds of an external link: a pull request of GitHub, an issue of GitHub, and any other address.
const (
	ExternalLinkPullRequest = "github_pr"
	ExternalLinkGitHubIssue = "github_issue"
	ExternalLinkOther       = "url"
)

const (
	gitHubPathName = `(?:\.{0,2}[A-Za-z0-9_-]|\.{3})[A-Za-z0-9_.-]*`

	portBits       = 16
	safeNumberBits = 53
)

var (
	gitHubNumberAddress = regexp.MustCompile(`(?s)^[hH][tT][tT][pP][sS]?:/*(?:[^/?#\\\t\r\n]*@)?([^/?#\\\t\r\n@:]+)(?::([0-9]+))?/` +
		gitHubPathName + `/` + gitHubPathName + `/(issues|pull)/([1-9][0-9]*)/?([?#].*)?$`)
	gitHubNamed        = regexp.MustCompile(`(?i)github\.com`)
	bareIssueReference = regexp.MustCompile(`[^\w&/#]#[1-9][0-9]{1,5}\b`)
)

// ExternalLinkAt is the external link that an address makes: the address alone decides its kind. It
// names an issue or a pull request of GitHub where parseGitHubAddress
// (packages/contracts/src/github-addresses.ts) reads one, because the issue page shows an address by
// that reading: a browser's reading of the host, and no second reference after the number.
func ExternalLinkAt(address string) ExternalLink {
	return ExternalLink{URL: address, Kind: externalLinkKind(address)}
}

func externalLinkKind(address string) string {
	written := strings.TrimFunc(address, func(r rune) bool { return r <= ' ' })
	match := gitHubNumberAddress.FindStringSubmatch(written)
	if match == nil {
		return ExternalLinkOther
	}
	host, port, page, number, end := match[1], match[2], match[3], match[4], match[5]
	if !isGitHubHost(host) || !fits(cmp.Or(port, "0"), portBits) || !fits(number, safeNumberBits) ||
		gitHubNamed.MatchString(end) || bareIssueReference.MatchString(written) {
		return ExternalLinkOther
	}
	if page == "pull" {
		return ExternalLinkPullRequest
	}
	return ExternalLinkGitHubIssue
}

func isGitHubHost(written string) bool {
	host, err := url.PathUnescape(written)
	if err != nil {
		return false
	}
	host, err = idna.Lookup.ToASCII(host)
	return err == nil && host == "github.com"
}

func fits(digits string, bits int) bool {
	_, err := strconv.ParseUint(digits, 10, bits)
	return err == nil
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
