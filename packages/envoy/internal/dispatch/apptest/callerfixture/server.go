//go:build testhooks

package callerfixture

import (
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func watchQuietDocuments(atEnd func(func()), database *store.Store, served *api.ServerForTest, documents *docs.Service) {
	testserver.AddQuietServer(atEnd, database, &testserver.QuietServer{Served: served, Documents: documents})
}
