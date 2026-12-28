//go:build testhooks

package api

import (
	"net/http"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func newTestHandlerWithTestHooks(t *testing.T) (http.Handler, *store.Store) {
	t.Helper()
	handler, database, _ := newTestServer(t, testServerOptions{testHooks: true})
	return handler, database
}
