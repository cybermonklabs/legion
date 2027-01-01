//go:build testhooks

package issuelists_test

import (
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/documents"
)

func seedStoredVersionThroughHook(t *testing.T, handler http.Handler, document string, body map[string]any) int {
	t.Helper()
	answer := apitest.DispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/"+document+"/_test/stored-version", body, "alice")
	if answer.Code != http.StatusOK {
		t.Fatalf("the stored-version hook answered %d %s, want 200", answer.Code, answer.Body.String())
	}
	return apitest.DecodeBody[documents.StoredVersionAnswerForTest](t, answer).Version.Number
}
