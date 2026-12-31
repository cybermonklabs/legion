//go:build testhooks

package documents_test

import (
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

func browserDocumentServiceOn(t *testing.T, settles *clocktest.Fake) (*docs.Service, http.Handler, *store.Store) {
	t.Helper()
	var documentService *docs.Service
	handler, database := testserver.NewInteractionHandler(t, func(database *store.Store) docs.API {
		documentService = docs.New(docs.Deps{
			Store: database, Settle: time.Hour, MarkWait: 50 * time.Millisecond,
			Identity: apitest.HeaderIdentity(database), Clock: settles,
		})
		testcleanup.Add(t, func() { _ = docstest.Shutdown(t, testwait.Context(t), documentService) })
		return documentService
	})
	return documentService, handler, database
}
