package refs

import (
	"net/url"
	"strings"
	"testing"
)

// TestALinkInAnUnusualFormIsStoredBehindItsUsualAddress: the usual address of the pull request or the issue
// comes first, and the typed link stands whole behind it. Stored again, it stays as it is.
func TestALinkInAnUnusualFormIsStoredBehindItsUsualAddress(t *testing.T) {
	t.Parallel()
	for typed, item := range map[string]string{
		"https://github.com/acme/web/pull/12.diff":                            "acme/web/pull/12",
		"https://github.com/acme/web/pull/12.patch?full_index=1":              "acme/web/pull/12",
		"https://api.github.com/repos/acme/web/pulls/12":                      "acme/web/pull/12",
		"https://api.github.com/repos/acme/web/issues/12/comments":            "acme/web/issues/12",
		"https://patch-diff.githubusercontent.com/raw/acme/web/pull/12.diff":  "acme/web/pull/12",
		"https://patch-diff.githubusercontent.com/raw/acme/web/pull/12.patch": "acme/web/pull/12",
		"https://patch-diff.githubusercontent.com/acme/web/pull/12.diff":      "acme/web/pull/12",
		"https://github.dev/acme/web/pull/12":                                 "acme/web/pull/12",
		"https://vscode.dev/github/acme/web/pull/12":                          "acme/web/pull/12",
		"https://github.com/acme/web/pull/13/%2E%2e/12":                       "acme/web/pull/12",
		"https://redirect.github.com/Acme/Web/pull/12":                        "Acme/Web/pull/12",
		"https://redirect.github.com/acme/web/issues/12#issuecomment-4":       "acme/web/issues/12",
		"https://github.com//acme/web/pull/12":                                "acme/web/pull/12",
		"https://github.com/acme/web//pull/12/files":                          "acme/web/pull/12",
		"https://github.com/acme/web/pull/0012":                               "acme/web/pull/12",
		"https://github.com./acme/web/pull/12":                                "acme/web/pull/12",
		"http://www.github.com.:443/acme/web/pull/12":                         "acme/web/pull/12",
		"https://github.com/acme/web/pull/%39%31%38":                          "acme/web/pull/918",
		"https://github.com/acme/w%65b/pull/12":                               "acme/web/pull/12",
		"https://github.com/acme/web.git/pull/12.diff":                        "acme/web/pull/12",
		"https://github.com/acme/other/../web/pull/12":                        "acme/web/pull/12",
		"https://github.com/acme/web/pull/12//../../34":                       "acme/web/pull/34",
		"https://github.com/acme/web/pull/12/../../issues/12":                 "acme/web/issues/12",
		"https://\uff27ithub.com/acme/web/pull/12":                            "acme/web/pull/12",
		"  https://github.com/acme/web/pull/12.diff ":                         "acme/web/pull/12",
	} {
		stored := StoredLink(typed)
		usual, behind, _ := strings.Cut(stored, "#")
		if kept, err := url.PathUnescape(behind); usual != "https://github.com/"+item || err != nil || kept != typed {
			t.Errorf("%q is stored as %q, want https://github.com/%s with the typed link behind it", typed, stored, item)
		}
		if strings.ContainsAny(stored, " \t") {
			t.Errorf("%q is stored as %q, with a space in it", typed, stored)
		}
		if again := StoredLink(stored); again != stored {
			t.Errorf("%q, stored again, is %q", stored, again)
		}
	}
}

// TestAnyOtherLinkIsStoredAsTyped: a link that the searches for its pull request or its issue find already, and one
// that is no link to either.
func TestAnyOtherLinkIsStoredAsTyped(t *testing.T) {
	t.Parallel()
	for _, typed := range []string{
		"https://github.com/acme/web/pull/12",
		"HTTP://user@www.GitHub.com:443/Acme/Web/pull/12/",
		"https://github.com/acme/web/pull/12/files",
		"https://github.com/acme/web/issues/12?x=1",
		"https://github.com/acme/web/pull/12#issuecomment-4001",
		"https://github.com/acme/web.git/pull/12",
		" https://github.com/acme/web/pull/12 ",
		"https://github.com/acme/web/pull/12\u00e9",
		"https://github.com/acme/web/pull/12/..%2F13",
		"https://vscode.dev/acme/web/pull/12",
		"https://g\u0130thub.dev/acme/web/pull/12",
		"https://raw.githubusercontent.com/acme/web/pull/12.diff",
		"https://github.com/acme/web/pull/0",
		"https://github.com/acme/web/pull/12.5",
		"https://github.com/acme/web/pulls/12",
		"https://github.com/acme/web/pull/new/12",
		"https://github.com/acme/../pull/12.diff",
		"https://github.com/acme/web/commit/12.diff",
		"https://github.com/acme/web",
		"https://api.github.com/repos/acme/web/commits/12",
		"https://api.github.com/acme/web/pull/12",
		"https://gist.github.com/acme/web/pull/12.diff",
		"https://github.com.evil.test/acme/web/pull/12.diff",
		"https://example.com/?to=https://github.com/acme/web/pull/12.diff",
		"ftp://github.com/acme/web/pull/12.diff",
		"https://github.com/%zz/web/pull/12.diff",
		"not a url",
		"",
	} {
		if stored := StoredLink(typed); stored != typed {
			t.Errorf("%q is stored as %q, want it as it is typed", typed, stored)
		}
	}
}
