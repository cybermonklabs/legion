//go:build testhooks

package issues_test

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
)

func seedStoredVersionThroughHook(t *testing.T, handler http.Handler, document string, body map[string]any) int {
	t.Helper()
	answer := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document+"/_test/stored-version", body, "alice")
	if answer.Code != http.StatusOK {
		t.Fatalf("the stored-version hook answered %d %s, want 200", answer.Code, answer.Body.String())
	}
	return apitest.DecodeBody[api.StoredVersionAnswerForTest](t, answer).Version.Number
}
