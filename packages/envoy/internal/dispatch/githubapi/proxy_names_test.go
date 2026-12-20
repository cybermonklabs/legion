package githubapi

import (
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/githubtest"
)

func TestTheProxyRefusesEveryNameTheSharedRuleRefusesBeforeAnyTokenLookup(t *testing.T) {
	for _, name := range githubtest.NameCases(t) {
		if !name.Refused {
			continue
		}
		t.Run(name.Raw, func(t *testing.T) {
			client, fake := newProxyRig(t)
			got := cacheRequest(client, newResponseCache(), "repos/"+name.Raw+"/pulls/7")
			if got.Code != http.StatusNotFound || errorCode(t, got) != "GITHUB_PATH_REFUSED" {
				t.Errorf("status %d body %s, want 404 GITHUB_PATH_REFUSED", got.Code, got.Body.String())
			}
			if lookups := fake.lookedUp(); lookups != 0 {
				t.Errorf("made %d token lookups, want 0", lookups)
			}
		})
	}
}

// Each name the shared rule accepts passes the proxy as it was asked: its installation is looked
// up and GitHub is read at that name, not refused or answered with another error.
func TestEachAcceptedNameOfTheSharedTablePassesTheProxy(t *testing.T) {
	accepted := 0
	for _, name := range githubtest.NameCases(t) {
		if name.Refused {
			continue
		}
		accepted++
		t.Run(name.Raw, func(t *testing.T) {
			client, fake := newProxyRig(t)
			fake.installations[name.Raw] = 11
			got := cacheRequest(client, newResponseCache(), "repos/"+name.Raw+"/pulls/7")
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
	if accepted == 0 {
		t.Fatal("github-names.json holds no accepted name")
	}
}
