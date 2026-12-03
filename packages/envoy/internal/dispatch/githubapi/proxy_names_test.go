package githubapi

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/githubtest"
)

func TestTheProxyRefusesEveryNameTheSharedRuleRefusesBeforeAnyTokenLookup(t *testing.T) {
	var names []struct {
		Raw     string `json:"raw"`
		Refused bool   `json:"refused"`
	}
	if err := json.Unmarshal(githubtest.ReadFixture(t, "github-names.json"), &names); err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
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
