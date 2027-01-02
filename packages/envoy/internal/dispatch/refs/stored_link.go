package refs

import (
	"net/url"
	"path"
	"regexp"
	"strings"
)

var (
	countedLink = regexp.MustCompile(`(?is)^\s*https?://(?:[^/?#]*@)?(?:www\.)?github\.com(?::[0-9]*)?/([^/?#]+/[^/?#]+/(?:issues|pull)/[1-9][0-9]*)(?:[/?#\s].*)?$`)

	gitHubPagePath  = gitHubItemPath("", "pull", `(?:\.diff|\.patch)?`)
	gitHubItemPaths = map[string]*regexp.Regexp{
		"github.com": gitHubPagePath, "www.github.com": gitHubPagePath, "redirect.github.com": gitHubPagePath, "github.dev": gitHubPagePath,
		"api.github.com":                   gitHubItemPath("/repos", "pulls", ""),
		"patch-diff.githubusercontent.com": gitHubItemPath("(?:/raw)?", "pull", `(?:\.diff|\.patch)?`),
		"vscode.dev":                       gitHubItemPath("/github", "pull", ""),
	}
	encodedDot = strings.NewReplacer("%2e", ".", "%2E", ".")
	gitSuffix  = regexp.MustCompile(`(?i)\.git$`)
)

func gitHubItemPath(prefix, pull, suffix string) *regexp.Regexp {
	return regexp.MustCompile(`(?i)^` + prefix + `/(` + GitHubOwnerPattern + `)/(` + GitHubNamePattern + `)/(?:(issues)|` + pull + `)/0*([1-9][0-9]*)` + suffix + `(?:/|$)`)
}

// StoredLink is the address that Dispatch stores for typed, a link of an issue: typed itself, unless it
// names a pull request or an issue of GitHub's in another form than the one that the search for that item
// reads (sightkit's gitHubItemOfLink, which countedLink repeats), such as .../pull/12.diff, the address that
// GitHub sends it on to, an address of GitHub's API or an encoded number. Such a link is stored as the usual
// address with typed, encoded, as its fragment. So the one search finds it, two issues can hold two forms of
// one address, and what reads the usual address alone, such as a project's list of repositories, passes it
// over. A stored link stays as it is.
func StoredLink(typed string) string {
	address, err := url.Parse(strings.TrimSpace(typed))
	if err != nil || address.Scheme != "https" && address.Scheme != "http" {
		return typed
	}
	itemPath := gitHubItemPaths[strings.ToLower(strings.TrimRight(address.Hostname(), "."))]
	opened, err := url.PathUnescape(path.Clean("/" + encodedDot.Replace(address.EscapedPath())))
	if itemPath == nil || err != nil {
		return typed
	}
	named := itemPath.FindStringSubmatch(opened)
	if named == nil {
		return typed
	}
	owner, name, kind, number := named[1], gitSuffix.ReplaceAllString(named[2], ""), "pull", named[4]
	if named[3] != "" {
		kind = "issues"
	}
	if name == "" {
		return typed
	}
	item := strings.Join([]string{owner, name, kind, number}, "/")
	if counted := countedLink.FindStringSubmatch(typed); counted != nil && strings.Replace(strings.ToLower(counted[1]), ".git/", "/", 1) == strings.ToLower(item) {
		return typed
	}
	return "https://github.com/" + item + "#" + (&url.URL{Fragment: typed}).EscapedFragment()
}

// StoredLinkBeside is the address of a link that StoredLink stores as stored, where another issue has that
// address already: the same one with a slash behind the number.
func StoredLinkBeside(stored string) string { return strings.Replace(stored, "#", "/#", 1) }
