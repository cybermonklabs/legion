//go:build testhooks

package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const buildTags = "testhooks"

func hookV2Pattern(pattern string) string { return testHookV2Pattern(pattern) }

func applyTestServerHooks(input *DepsInput, options testServerOptions, safeDelete *safedeletehooks.Switches) {
	input.TestHooks = TestHooks{Enabled: options.testHooks, Models: options.testModels, SafeDelete: safeDelete}
	if input.AgentPublisher == nil && !options.noAgentPublisher {
		input.AgentPublisher = NewAgentPublishRecorder()
	}
}

func testDocumentHooks(options testServerOptions) docs.TestHooks {
	return docs.TestHooks{Enabled: options.documentTestHooks}
}

func quiesceDocumentRooms(t *testing.T, handler http.Handler) {
	t.Helper()
	if quiesced := dispatchRequest(t, handler, http.MethodPost, "/api/v1/artifacts/_test/quiesce", nil, "alice"); quiesced.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/artifacts/_test/quiesce as alice: status=%d body=%s, want 200", quiesced.Code, quiesced.Body.String())
	}
}

func documentsIdle(_ testing.TB, ctx context.Context, documents *docs.Service) error {
	return documents.IdleForTest(ctx)
}

func newTestHandlerWithTestHooks(t *testing.T) (http.Handler, *store.Store) {
	t.Helper()
	handler, database, _ := newTestServer(t, testServerOptions{testHooks: true})
	return handler, database
}
