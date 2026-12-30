package routes

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestThePagePolicyLetsMediaPlayFromBlob(t *testing.T) {
	t.Parallel()
	fixture, err := os.ReadFile("testdata/media-page.html")
	if err != nil {
		t.Fatal(err)
	}
	dist := t.TempDir()
	if err := os.WriteFile(filepath.Join(dist, "index.html"), fixture, 0o600); err != nil {
		t.Fatal(err)
	}
	handler, state := newTestRouter(t)
	state.WebDistDir = dist
	for _, path := range []string{"/", "/issues/CORE-1"} {
		t.Run(path, func(t *testing.T) {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "http://dispatch.test"+path, nil))
			if response.Code != http.StatusOK || response.Body.String() != string(fixture) {
				t.Fatalf("GET %s: want 200 and the fixture page, got %d %s", path, response.Code, response.Body.String())
			}
			policies := response.Header().Values("Content-Security-Policy")
			if len(policies) != 1 {
				t.Fatalf("GET %s: want one enforced policy, got %q", path, policies)
			}
			requireMediaSources(t, path, policies[0])
		})
	}
}

func requireMediaSources(t *testing.T, what, policy string) {
	t.Helper()
	inherited := strings.Fields(strings.TrimPrefix(policyDirective(policy, "default-src"), "default-src"))
	if len(inherited) == 0 {
		t.Errorf("%s: the page lacks a default source policy", what)
	}
	media := strings.Fields(strings.TrimPrefix(policyDirective(policy, "media-src"), "media-src"))
	index := slices.Index(media, "blob:")
	if index < 0 {
		t.Errorf("%s: media cannot play an object URL: %q", what, media)
		return
	}
	if effective := slices.Delete(media, index, index+1); !slices.Equal(effective, inherited) {
		t.Errorf("%s: apart from object URLs, media can use %q, want the page's ordinary sources %q", what, effective, inherited)
	}
}
