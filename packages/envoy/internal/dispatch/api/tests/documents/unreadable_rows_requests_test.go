//go:build testhooks

package documents_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

const unreadableRowRestrictedProject = "RMEM"

func mintListingToken(t *testing.T, handler http.Handler, login, name string, projects []string) string {
	t.Helper()
	minted := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/me/agent-tokens", map[string]any{"name": name, "projects": projects}, login)
	if minted.Code != http.StatusCreated {
		t.Fatalf("mint %s's %q token listing %v: status=%d body=%s", login, name, projects, minted.Code, minted.Body.String())
	}
	return apitest.DecodeBody[apitest.AgentTokenResponse](t, minted).Token
}

func unreadableStateBearer(token string) func(*testing.T, string, string, any) *http.Request {
	return func(t *testing.T, method, path string, body any) *http.Request {
		return apitest.BrokerRequest(t, method, path, body, "Bearer "+token, "")
	}
}

func unreadableStateAtABrowser(login string) func(*testing.T, string, string, any) *http.Request {
	return func(t *testing.T, method, path string, body any) *http.Request {
		return apitest.WithPerson(apitest.BrokerRequest(t, method, path, body, "", ""), login)
	}
}
