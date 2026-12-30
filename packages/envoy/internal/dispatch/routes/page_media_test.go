package routes

import (
	"net/http"
	"net/http/httptest"
	"net/url"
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
	media := url.URL{Scheme: "blob", Opaque: "http://dispatch.test/clip"}
	for _, path := range []string{"/", "/issues/CORE-1"} {
		t.Run(path, func(t *testing.T) {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "http://dispatch.test"+path, nil))
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s: status %d, want 200", path, response.Code)
			}
			policy := response.Header().Get("Content-Security-Policy")
			sources := strings.Fields(policyDirective(policy, "media-src"))
			if !slices.Contains(sources, media.Scheme+":") {
				t.Errorf("GET %s: media policy %q does not allow %s", path, sources, &media)
			}
		})
	}
}
