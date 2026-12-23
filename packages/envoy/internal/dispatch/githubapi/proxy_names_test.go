package githubapi

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/githubtest"
)

func proxyNameCases(t *testing.T) []githubtest.NameCase {
	t.Helper()
	cases := githubtest.NameCases(t)
	for _, row := range githubtest.RepositoryNames(t, "../refs/testdata/github-repository-names.json") {
		cases = append(cases, githubtest.NameCase{Raw: row.Value, Refused: row.Repository == nil})
	}
	return cases
}

func pullPath(raw string) string {
	pieces := strings.Split(raw, "/")
	for i, piece := range pieces {
		pieces[i] = url.PathEscape(piece)
	}
	return "repos/" + strings.Join(pieces, "/") + "/pulls/7"
}

func TestTheProxyRefusesEveryNameTheSharedRuleRefusesBeforeAnyTokenLookup(t *testing.T) {
	for _, name := range proxyNameCases(t) {
		if !name.Refused {
			continue
		}
		t.Run(name.Raw, func(t *testing.T) {
			client, fake := newProxyRig(t)
			got := cacheRequest(client, newResponseCache(), pullPath(name.Raw))
			if got.Code != http.StatusNotFound || errorCode(t, got) != "GITHUB_PATH_REFUSED" {
				t.Errorf("status %d body %s, want 404 GITHUB_PATH_REFUSED", got.Code, got.Body.String())
			}
			if lookups := fake.lookedUp(); lookups != 0 {
				t.Errorf("made %d token lookups, want 0", lookups)
			}
			if reads := fake.seen(); len(reads) != 0 {
				t.Errorf("GitHub saw %q, want no request", reads)
			}
		})
	}
}

// Each name the shared rule accepts passes the proxy as it was asked: its installation is looked
// up and GitHub is read at that name, not refused or answered with another error.
func TestEachAcceptedNameOfTheSharedTablePassesTheProxy(t *testing.T) {
	for _, name := range proxyNameCases(t) {
		if name.Refused {
			continue
		}
		t.Run(name.Raw, func(t *testing.T) {
			client, fake := newProxyRig(t)
			fake.installations[name.Raw] = 11
			got := cacheRequest(client, newResponseCache(), pullPath(name.Raw))
			if got.Code != http.StatusOK || got.Body.String() != `{"state":"open","title":"Ship it"}` {
				t.Errorf("status %d body %s, want GitHub's 200 answer", got.Code, got.Body.String())
			}
			if lookups := fake.lookedUp(); lookups != 1 {
				t.Errorf("made %d installation lookups, want 1", lookups)
			}
			want := "GET /repos/" + name.Raw + "/pulls/7 "
			if reads := fake.seen(); len(reads) != 1 || !strings.HasPrefix(reads[0], want) {
				t.Errorf("GitHub reads %q, want one starting %q", reads, want)
			}
		})
	}
}
