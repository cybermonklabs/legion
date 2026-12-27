package routes

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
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
			if response.Code != http.StatusOK {
				t.Fatalf("GET %s: status %d, want 200", path, response.Code)
			}
			policy := response.Header().Get("Content-Security-Policy-Report-Only")
			if got := policyDirective(policy, "media-src"); got != "media-src 'self' blob:" {
				t.Errorf("GET %s: media-src = %q, want media-src 'self' blob:", path, got)
			}
		})
	}
}
