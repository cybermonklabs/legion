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

func init() {
	applyTestServerHooks = func(input *DepsInput, options testServerOptions, safeDelete *safedeletehooks.Switches) {
		input.TestHooks = TestHooks{Enabled: options.testHooks, Models: options.testModels, SafeDelete: safeDelete}
		if input.AgentPublisher == nil && !options.noAgentPublisher {
			input.AgentPublisher = NewAgentPublishRecorder()
		}
	}
	documentHooksOn = true
	documentsIdle = func(_ testing.TB, ctx context.Context, documents *docs.Service) error {
		return documents.IdleForTest(ctx)
	}
}

func newTestHandlerWithTestHooks(t *testing.T) (http.Handler, *store.Store) {
	t.Helper()
	handler, database, _ := newTestServer(t, testServerOptions{testHooks: true})
	return handler, database
}

func databaseServing(t *testing.T, handler http.Handler) *store.Store {
	t.Helper()
	database, ok := storeServing(handler)
	if !ok {
		t.Fatalf("no registered test server answers through handler %T: a test that wraps its server's mux sets testServerOptions.relay on it", handler)
	}
	return database
}
