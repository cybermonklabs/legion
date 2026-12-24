//go:build !testhooks

package api

import (
	"context"
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/safedeletehooks"
)

const buildTags = ""

func hookV2Pattern(string) string { return "" }

func applyTestServerHooks(*DepsInput, testServerOptions, *safedeletehooks.Switches) {}

func testDocumentHooks(testServerOptions) docs.TestHooks { return docs.TestHooks{} }

func quiesceDocumentRooms(t *testing.T, _ http.Handler) {
	t.Helper()
	t.Skip("closing the document rooms needs the testhooks build (POST /api/v1/artifacts/_test/quiesce)")
}

func documentsIdle(t testing.TB, _ context.Context, _ *docs.Service) error {
	t.Helper()
	t.Skip("waiting out a document service's work needs the testhooks build (docs.Service.IdleForTest)")
	return nil
}
