package pullrequestissue_test

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/pullrequestissue"
)

func TestImportURLUsesTheCanonicalGitHubIssuePath(t *testing.T) {
	if got := pullrequestissue.ImportURL("Acme/Widgets.v2", 41); got != "https://github.com/acme/widgets.v2/issues/41" {
		t.Fatalf("ImportURL = %q, want the lowercase repository's issue URL", got)
	}
}

func TestParseImportURLReadsOnlyTheImportShape(t *testing.T) {
	for _, tc := range []struct {
		url    string
		repo   string
		number int64
	}{
		{"https://github.com/acme/widgets/issues/1", "acme/widgets", 1},
		{"HTTPS://GITHUB.COM/Acme-Team/Widgets.v2/ISSUES/999999999", "acme-team/widgets.v2", 999999999},
		{url: "http://github.com/acme/widgets/issues/41"},
		{url: "https://github.com.example/acme/widgets/issues/41"},
		{url: "https://github.com:443/acme/widgets/issues/41"},
		{url: "https://github.com/acme/widgets/pull/41"},
		{url: "https://github.com/acme/widgets/issues/41/"},
		{url: "https://github.com/acme/widgets/issues/41?q=1"},
		{url: "https://github.com/acme/widgets/issues/41#read"},
		{url: "https://github.com/acme/widgets/issues/41\n"},
		{url: "https://github.com/acme/widgets/issues/+41"},
		{url: "https://github.com/acme/widgets/issues/0"},
		{url: "https://github.com/acme/widgets/issues/041"},
		{url: "https://github.com/acme/widgets/issues/1000000000"},
		{url: "https://github.com/acme/widgets/issues/%34%31"},
		{url: "https://github.com/acme//issues/41"},
		{url: "https://github.com/acme/../issues/41"},
		{url: "https://github.com/acme/widgets.git/issues/41"},
		{url: "https://github.com/acme/" + strings.Repeat("a", 101) + "/issues/41"},
	} {
		repo, number, ok := pullrequestissue.ParseImportURL(tc.url)
		if repo != tc.repo || number != tc.number || ok != (tc.number != 0) {
			t.Errorf("ParseImportURL(%q) = %q, %d, %t; want %q, %d, %t", tc.url, repo, number, ok, tc.repo, tc.number, tc.number != 0)
		}
	}
}
