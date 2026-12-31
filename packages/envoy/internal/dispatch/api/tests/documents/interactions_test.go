//go:build testhooks

package documents_test

import (
	"fmt"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func newInteractionDeps(t *testing.T, makeDocs func(*store.Store) docs.API) (http.Handler, *store.Store, core.Deps) {
	t.Helper()
	handler, database, deps, _ := testserver.NewInteractionServer(t, makeDocs)
	return handler, database, deps
}

func awaitMarkProjection(t *testing.T, database *store.Store, artifactID, markID string) map[string]any {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("mark %q's durable record in document %s", markID, artifactID), func() (map[string]any, bool) {
		return apitest.FindMarkProjection(t, database, artifactID, markID)
	})
}
