package prtext

import (
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestCitedIssuesCreditsTheURLsOwnPath(t *testing.T) {
	t.Parallel()
	const cited = "https://github.com/acme/widgets/issues/7"
	const citedAB = "https://github.com/a/b/issues/7"
	const citedCD = "https://github.com/c/d/issues/9"
	const cited12 = "https://github.com/acme/widgets/issues/12"
	for _, row := range []struct {
		name string
		body string
		want []string
	}{
		{"a blob URL deep in a repository", "See https://github.com/acme/widgets/blob/main/docs/issues/12 here.", nil},
		{"a tree URL", "See https://github.com/acme/widgets/tree/fix/issues/123 here.", nil},
		{"a wiki URL", "See https://github.com/acme/widgets/wiki/issues/3 here.", nil},
		{"an issue path repeated inside a longer path", "See https://github.com/acme/widgets/issues/7/x/y/issues/8 here.", []string{cited}},
		{"in parentheses", "See (github.com/acme/widgets/issues/7) here.", []string{cited}},
		{"in backticks", "See `github.com/acme/widgets/issues/7` here.", []string{cited}},
		{"in a Markdown link", "See [the issue](github.com/acme/widgets/issues/7) here.", []string{cited}},
		{"between bold markers", "See **github.com/acme/widgets/issues/7** here.", []string{cited}},
		{"after a non-breaking space", "See\u00a0github.com/acme/widgets/issues/7 here.", []string{cited}},
		{"after a line separator", "See\u2028github.com/acme/widgets/issues/7 here.", []string{cited}},
		{"in text with no spaces at all", "参照github.com/acme/widgets/issues/7です", []string{cited}},
		{"after a key and a colon", "Refs:github.com/acme/widgets/issues/7", []string{cited}},
		{"two citations joined by a comma", "github.com/a/b/issues/7,github.com/c/d/issues/9", []string{citedAB, citedCD}},
		{"two citations joined by a semicolon", "github.com/a/b/issues/7;github.com/c/d/issues/9", []string{citedAB, citedCD}},
		{"two citations joined by an ampersand", "github.com/a/b/issues/7&github.com/c/d/issues/9", []string{citedAB, citedCD}},
		{"two citations joined by a plus", "github.com/a/b/issues/7+github.com/c/d/issues/9", []string{citedAB, citedCD}},
		{"a schemed citation before a bare one", "https://github.com/a/b/issues/7,github.com/c/d/issues/9", []string{citedAB, citedCD}},
		{"two citations each in parentheses", "(github.com/a/b/issues/7)(github.com/c/d/issues/9)", []string{citedAB, citedCD}},
		{"after a bare reference and a comma", "#12,github.com/acme/widgets/issues/7", []string{cited12, cited}},
		{"after a bare reference and a colon", "#12:github.com/acme/widgets/issues/7", []string{cited12, cited}},
		{"after a bracketed bare reference", "Fixes (#12)github.com/acme/widgets/issues/7", []string{cited12, cited}},
		{"in a Markdown link whose text names the issue", "See [acme/widgets#7](github.com/acme/widgets/issues/7)", []string{cited}},
		{"in a Markdown link whose text is a bare reference", "See [#7](github.com/acme/widgets/issues/7)", []string{cited}},
		{"after bold markers and a colon", "**#7**:github.com/acme/widgets/issues/7", []string{cited}},
		{"after a word of prose carrying a slash", "Related issues/PRs:github.com/acme/widgets/issues/7", []string{cited}},
		{"a scheme-relative URL in parentheses", "(//github.com/acme/widgets/issues/7)", []string{cited}},
		{"a scheme-relative URL in brackets", "[//github.com/acme/widgets/issues/7]", []string{cited}},
		{"inside another host's query", "See https://example.test/r?u=github.com/acme/widgets/issues/7 here.", []string{cited}},
		{"inside another host's fragment", "See https://example.test/r#github.com/acme/widgets/issues/7 here.", []string{cited}},
		{"inside another host's path behind a tilde", "See https://example.test/~github.com/acme/widgets/issues/7 here.", []string{cited}},
		{"inside another host's path behind a bracket", "See https://example.test/(github.com/acme/widgets/issues/7) here.", []string{cited}},
		{"userinfo carrying another host's name", "See https://example.test/x@github.com/acme/widgets/issues/7 here.", []string{cited}},
		{"a port no URL may carry", "See https://github.com:99999/acme/widgets/issues/7 here.", []string{cited}},
		{"digits where a port should be", "See https://github.com:443443443/acme/widgets/issues/7 here.", []string{cited}},
		{"more digits than a host name is long", "See https://github.com:" + strings.Repeat("4", 300) + "/acme/widgets/issues/7 here.", nil},
		{"a citation after a long run of bytes no host holds", strings.Repeat("~", 2100) + "github.com/acme/widgets/issues/7", []string{cited}},
		{"a host-byte run longer than a host name", strings.Repeat("a", 300) + ".github.com/acme/widgets/issues/7", nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			if got := CitedIssues("acme/widgets", NewBody(row.body, nil)); !slices.Equal(got, row.want) {
				t.Errorf("CitedIssues(%q) = %v, want %v", row.body, got, row.want)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestCitedIssuesCostsNoMoreThanTheBodyIsLong(t *testing.T) {
	t.Parallel()
	const cited = "https://github.com/acme/widgets/issues/7"
	body := citationBigBody()
	reading := citationBigBodyReading()
	got, reads := reading.urls, reading.reads
	t.Logf("a body of %d bytes: %+v", len(body), reads)
	for _, problem := range holdToTheReader("a body of "+strconv.Itoa(len(body))+" bytes", body, reads) {
		t.Error(problem)
	}
	if !slices.Equal(got, []string{cited}) {
		t.Fatalf("a body of %d bytes cites %v, want %s and nothing else", len(body), got, cited)
	}
	whole := "https://github.com/acme/widgets/issues/7" + strings.Repeat("x", 4096)
	if got := CitedIssues("acme/widgets", NewBody(whole, nil)); len(got) != 0 {
		t.Fatalf("a path running past the issue number cites %v, want nothing", got)
	}
}
