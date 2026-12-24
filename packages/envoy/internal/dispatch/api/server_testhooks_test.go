//go:build testhooks

package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const buildTags = "testhooks"

func hookV2Pattern(pattern string) string { return testHookV2Pattern(pattern) }

func applyTestServerHooks(input *DepsInput, options testServerOptions) {
	input.TestHooks = TestHooks{Enabled: options.testHooks, Models: options.testModels}
	if input.AgentPublisher == nil && !options.noAgentPublisher {
		input.AgentPublisher = NewAgentPublishRecorder()
	}
}

func newTestHandlerWithTestHooks(t *testing.T) (http.Handler, *store.Store) {
	t.Helper()
	handler, database, _ := newTestServer(t, testServerOptions{testHooks: true})
	return handler, database
}

func quiesceDocumentRooms(t *testing.T, handler http.Handler) {
	t.Helper()
	asOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/_test/quiesce", nil, "alice")
}

func documentsIdle(_ testing.TB, ctx context.Context, documents *docs.Service) error {
	return documents.IdleForTest(ctx)
}
