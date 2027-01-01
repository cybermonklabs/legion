//go:build testhooks

package routes_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/documentkit"
)

func TestV2AgentFileListNeedsThePersonScopeAndItsSlugReadDoesNot(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.SeedListedFile(t, database)
	path := "/api/v2/agents/" + apitest.ListedSession + "/artifacts"
	shared := func(query url.Values) *httptest.ResponseRecorder {
		target := path
		if len(query) > 0 {
			target += "?" + query.Encode()
		}
		request := httptest.NewRequest(http.MethodGet, target, nil)
		request.Header.Set("Authorization", "Bearer agent-token")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		return response
	}

	for name, query := range map[string]url.Values{"no slug": nil, "an empty slug": {"slug": {""}}} {
		refused := shared(query)
		if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusForbidden || code != apicode.OAuthScopeRequired.Name() {
			t.Fatalf("the shared token's list with %s: status=%d body=%s, want 403 %s",
				name, refused.Code, refused.Body.String(), apicode.OAuthScopeRequired.Name())
		}
		if strings.Contains(refused.Body.String(), apitest.ListedFile) {
			t.Fatalf("the shared token's list with %s was refused and named the file: %s", name, refused.Body.String())
		}
	}

	one := shared(url.Values{"slug": {"photo-png"}})
	if one.Code != http.StatusOK {
		t.Fatalf("the shared token's read of one file by its slug: status=%d body=%s, want 200", one.Code, one.Body.String())
	}
	if got := apitest.DecodeBody[core.PageForTest[documentkit.ArtifactV2ForTest]](t, one).Items; len(got) != 1 || got[0].Name != apitest.ListedFile {
		t.Fatalf("the shared token's read of one file by its slug answers %+v, want %s alone", got, apitest.ListedFile)
	}
	if v1 := apitest.DispatchRequestBearer(t, handler, "/api/v1/agents/"+apitest.ListedSession+"/artifacts/photo-png"); v1.Code != http.StatusOK {
		t.Fatalf("the shared token's /api/v1 read of the file: status=%d body=%s, want 200", v1.Code, v1.Body.String())
	}

	for _, target := range []string{path, path + "?slug=photo-png"} {
		admitted := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if got := apitest.DecodeBody[core.PageForTest[documentkit.ArtifactV2ForTest]](t, admitted).Items; admitted.Code != http.StatusOK || len(got) != 1 || got[0].Name != apitest.ListedFile {
			t.Fatalf("the person's browser reads %s: status=%d body=%s, want 200 with %s alone",
				target, admitted.Code, admitted.Body.String(), apitest.ListedFile)
		}
	}
}

// If this test fails because it is brittle, delete it.
func TestV2KnownSessionsAnswersWhatTheV1RouteAnswers(t *testing.T) {
	t.Parallel()
	handler, database := testserver.NewTestHandlerWithStore(t)
	apitest.SeedListedFile(t, database)
	ids := url.Values{"id": {"s-nobody-recorded", apitest.ListedSession}}

	v1 := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v1/agents/known?"+ids.Encode(), nil, "alice")
	if v1.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/agents/known: status=%d body=%s", v1.Code, v1.Body.String())
	}
	v2 := apitest.DispatchRequest(t, handler, http.MethodGet, "/api/v2/known-sessions?"+ids.Encode(), nil, "alice")
	if v2.Code != http.StatusOK {
		t.Fatalf("GET /api/v2/known-sessions: status=%d body=%s", v2.Code, v2.Body.String())
	}
	want, got := apitest.DecodeBody[access.KnownSessionsForTest](t, v1).Sessions, apitest.DecodeBody[core.PageForTest[access.KnownSessionForTest]](t, v2)
	if len(want) != 1 || want[0].SessionID != apitest.ListedSession {
		t.Fatalf("GET /api/v1/agents/known answers %+v, want %s alone", want, apitest.ListedSession)
	}
	if len(got.Items) != len(want) || got.Items[0].SessionID != want[0].SessionID || got.Total != len(want) {
		t.Fatalf("GET /api/v2/known-sessions answers %+v, want the rows /api/v1 answers, %+v", got, want)
	}

	for _, target := range []string{"/api/v1/agents/known?id=no%20session", "/api/v2/known-sessions?id=no%20session"} {
		refused := apitest.DispatchRequest(t, handler, http.MethodGet, target, nil, "alice")
		if code, _ := testserver.RefusalOf(t, refused); refused.Code != http.StatusBadRequest || code != apicode.InvalidQuery.Name() {
			t.Fatalf("GET %s: status=%d body=%s, want 400 INVALID_QUERY", target, refused.Code, refused.Body.String())
		}
	}
}
