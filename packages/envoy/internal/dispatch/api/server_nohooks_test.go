//go:build !testhooks

package api

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
)

// buildTags is the build tags this test binary was built with: none, the production build.
const buildTags = ""

// everyRouteDeps answers Deps{}: the production build's table is every route it declares, with no
// test hook to turn on.
func everyRouteDeps() Deps { return Deps{} }

// hookV2Pattern answers "": the production build declares no test hook, so no declaration it reads
// has a /api/v2/_test path.
func hookV2Pattern(string) string { return "" }

// applyTestServerHooks does nothing: the production build has no test hooks to switch on and no
// recorder to queue a message in.
func applyTestServerHooks(*DepsInput, testServerOptions) {}

// quiesceDocumentRooms skips the test: closing every live document room is the quiesce test
// hook's (POST /api/v1/artifacts/_test/quiesce), which the production build does not serve.
func quiesceDocumentRooms(t *testing.T, _ http.Handler) {
	t.Helper()
	t.Skip("closing the document rooms needs the testhooks build (POST /api/v1/artifacts/_test/quiesce)")
}

// documentsIdle refuses: the quiet wait reads a document service's work through
// docs.Service.IdleForTest, which only the testhooks build holds. awaitQuiet skips the test
// before it reads (requireDocumentsIdle), so no wait reaches this.
func documentsIdle(context.Context, *docs.Service) error {
	return errors.New("waiting out a document service's work needs the testhooks build (docs.Service.IdleForTest)")
}

// requireDocumentsIdle skips the test on its own goroutine: a skip from the quiet wait's read,
// which runs off it, would end that read alone and leave the test waiting.
func requireDocumentsIdle(t testing.TB) {
	t.Helper()
	t.Skip("waiting out a document service's work needs the testhooks build (docs.Service.IdleForTest)")
}
