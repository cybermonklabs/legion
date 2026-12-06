package routes

import (
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

func TestPrivacyReadersCoverAuxiliaryAndUnknownRouterMounts(t *testing.T) {
	t.Parallel()
	const subject = "system:serviceaccount:legion-ownk-sessions:agent-session-watch"
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "router-reader")
	verifier, err := oidc.New(t.Context(), issuer.URL(), "dispatch")
	if err != nil {
		t.Fatal(err)
	}
	handler, _ := newTestRouterWith(t, func(options *AppContextOptions) {
		options.OIDC = verifier
		options.PrivacyReaders = map[string]string{subject: "OWNK"}
	})
	token := issuer.Mint(t, key, issuer.Claims(subject, "dispatch"))
	serve := func(method, path string) *httptest.ResponseRecorder {
		t.Helper()
		request := httptest.NewRequest(method, "http://dispatch.test"+path, nil)
		request.Header.Set("Authorization", "Bearer "+token)
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}
	for _, path := range []string{
		"/api/v1/projects/OWNK/privacy", "/api/v2/projects/OWNK/privacy", "/api/v1/access/projects/OWNK/admitted-repositories",
		"/api/v2/projects/%4fWNK/privacy",
	} {
		requireCodedRefusal(t, "an allowed own-key GET without a store", serve(http.MethodGet, path), http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE")
		for _, method := range []string{http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions, http.MethodTrace, "PROBE"} {
			requireCodedRefusal(t, method+" "+path, serve(method, path), http.StatusForbidden, "PRIVACY_READER_ROUTE")
		}
	}
	for _, path := range []string{
		"/api/v1/projects/PUBK/privacy", "/api/v2/projects/PRVK/privacy", "/api/v1/access/projects/PRVK/admitted-repositories",
	} {
		requireCodedRefusal(t, path, serve(http.MethodGet, path), http.StatusNotFound, "PROJECT_NOT_FOUND")
	}
	for _, path := range []string{
		"/", "/favicon.ico", "/missing-dashboard-page", "/api/v1", "/api/v2", "/api/v2/projects",
		"/api/v1/no-such-route", "/api/v2/no-such-route", "/auth/start", "/auth/callback", "/auth/logout", "/auth/whoami",
		"/api/github/rest/repos/example/private", "/ws/live", "/ws/doc/00000000-0000-0000-0000-000000000001",
		"/api/v1/access/projects/OWNK/repositories", "/api/v2/access-answers/OWNK/admitted-repositories",
		"/api/v2/projects/OWNK/privacy/confirmations/session-watch", "/api/v2/projects/OWNK/privacy/return-confirmations/store-fence",
		"/api/v2/projects/OWNK//privacy", "/api/v2/projects/OWNK/../OWNK/privacy", "/api/v2/projects/./OWNK/privacy",
		"//api/v2/projects/OWNK/privacy", "/api/v2/projects/OWNK/privacy/", "/api/v2/projects/OWNK%2fextra/privacy",
		"/api/v2/projects/OWNK%2Fprivacy", "/api/v1/access/projects/OWNK%2Fextra/admitted-repositories",
	} {
		for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost, "PROBE"} {
			requireCodedRefusal(t, method+" "+path, serve(method, path), http.StatusForbidden, "PRIVACY_READER_ROUTE")
		}
	}
	// An unlisted subject still reaches the router's ordinary no-route answer.
	request := httptest.NewRequest(http.MethodGet, "http://dispatch.test/api/v2/no-such-route", nil)
	request.Header.Set("Authorization", "Bearer "+issuer.Mint(t, key, issuer.Claims("system:serviceaccount:legion-ownk-sessions:unlisted", "dispatch")))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	requireCodedRefusal(t, "an unlisted subject", response, http.StatusNotFound, "NO_ROUTE")
}

func TestPrivacyReadersRetainTheGlobalV1Lifecycle(t *testing.T) {
	t.Parallel()
	const subject = "system:serviceaccount:legion-ownk-sessions:agent-session-watch"
	issuer := oidctest.New(t)
	key := issuer.PublishKey(t, "retired-reader")
	verifier, err := oidc.New(t.Context(), issuer.URL(), "dispatch")
	if err != nil {
		t.Fatal(err)
	}
	handler, _ := newTestRouterWith(t, func(options *AppContextOptions) {
		options.OIDC = verifier
		options.PrivacyReaders = map[string]string{subject: "OWNK"}
		options.APIV1End = time.Now().Add(-time.Hour)
	})
	for _, path := range []string{
		"/api/v1/projects/OWNK/privacy", "/api/v1/access/projects/OWNK/admitted-repositories", "/api/v1/no-such-route",
	} {
		for _, method := range []string{http.MethodGet, http.MethodHead, http.MethodPost, "PROBE"} {
			request := httptest.NewRequest(method, "http://dispatch.test"+path, nil)
			request.Header.Set("Authorization", "Bearer "+issuer.Mint(t, key, issuer.Claims(subject, "dispatch")))
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			requireCodedRefusal(t, method+" "+path, response, http.StatusGone, "API_V1_ENDED")
			if response.Header().Get("Deprecation") == "" || response.Header().Get("Sunset") == "" || response.Header().Get("Link") == "" {
				t.Errorf("%s %s lost lifecycle headers: %v", method, path, response.Header())
			}
		}
	}
	request := httptest.NewRequest(http.MethodGet, "http://dispatch.test/api/v2/projects/OWNK/privacy", nil)
	request.Header.Set("Authorization", "Bearer "+issuer.Mint(t, key, issuer.Claims(subject, "dispatch")))
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	requireCodedRefusal(t, "v2 after v1 retirement", response, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE")
	for _, header := range []string{"Deprecation", "Sunset", "Link"} {
		if response.Header().Get(header) != "" {
			t.Errorf("v2 acquired v1's %s header", header)
		}
	}
}
