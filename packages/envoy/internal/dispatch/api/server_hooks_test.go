//go:build testhooks

package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// buildTags is the build tags this test binary was built with, for a test that reads the
// package's files from disk or lists packages with go list: it reads what this build compiles
// (goFilesOfThisPackage, buildCopyLockGraph).
const buildTags = "testhooks"

// everyRouteDeps is the Deps of a server whose table is every route this build declares, the test
// hooks included, for a test that walks the whole table (routes()). The production build's twin
// answers Deps{}, whose table is every route that build declares.
func everyRouteDeps() Deps { return Deps{TestHooks: TestHooks{Enabled: true}} }

// hookV2Pattern is the /api/v2/_test path of a test hook at pattern (testHookV2Pattern), for a
// test that reads a hook's declaration. The production build's twin answers "": that build
// declares no hook.
func hookV2Pattern(pattern string) string { return testHookV2Pattern(pattern) }

// applyTestServerHooks is the testhooks build's part of the server an API test drives
// (newRegisteredTestServer): the test hooks' switch and the test models a request's
// Dispatch-Test-Model header may name, as the options set them, and a recorder of the server's
// own where the options name no publisher, as a deployment with NATS queues every message for a
// session no store holds. The production build's twin does nothing.
func applyTestServerHooks(input *DepsInput, options testServerOptions) {
	input.TestHooks = TestHooks{Enabled: options.testHooks, Models: options.testModels}
	if input.AgentPublisher == nil && !options.noAgentPublisher {
		input.AgentPublisher = NewAgentPublishRecorder()
	}
}

// documentServiceHooks is the document service's test hooks as the options switch them
// (documentTestHooks), apart from the API's own. The production build's twin answers none.
func documentServiceHooks(options testServerOptions) docs.TestHooks {
	return docs.TestHooks{Enabled: options.documentTestHooks}
}

func newTestHandlerWithTestHooks(t *testing.T) (http.Handler, *store.Store) {
	t.Helper()
	handler, database, _ := newTestServer(t, testServerOptions{testHooks: true})
	return handler, database
}

// quiesceDocumentRooms closes every live document room of the server handler serves, flushing each
// through the store and waiting for its settlement (POST /api/v1/artifacts/_test/quiesce, as
// alice), for a test that reads what the settled documents hold. The production build's twin
// skips the test: that build serves no hook.
func quiesceDocumentRooms(t *testing.T, handler http.Handler) {
	t.Helper()
	asOfWrite(t, handler, http.MethodPost, "/api/v1/artifacts/_test/quiesce", nil, "alice")
}

// documentsIdle is the quiet wait's read of a document service (quietBusy):
// docs.Service.IdleForTest, which only this build holds. The production build's twin skips the
// test.
func documentsIdle(_ testing.TB, ctx context.Context, documents *docs.Service) error {
	return documents.IdleForTest(ctx)
}
