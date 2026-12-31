//go:build testhooks

package rerankcopy

import (
	"context"
	"net/http"
	"os"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/embed"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestMain(m *testing.M) {
	storetest.SetDefaultDecorators(asof.Decorate)
	if os.Getenv("RERANK_COPY_PROOF") == "1" {
		os.Exit(cmdtest.Run(func() int { return testserver.RunTests(m) }))
	}
	os.Exit(m.Run())
}

type noVisits struct{ auth.PeopleStore }

func (noVisits) Record(context.Context, string) error        { return nil }
func (noVisits) RecordRequest(context.Context, string) error { return nil }

func comparedServer(t *testing.T, database *store.Store, embedder embed.Embedder) (http.Handler, *api.ServerForTest) {
	options := testserver.TestServerOptions{Store: database}
	options.Embedder = embedder
	options.SearchItemsWorkerRuns = true
	options.Identity = identity.HeaderIdentity{People: noVisits{}}
	handler, _, _, served := testserver.NewRegisteredTestServer(t, options)
	return handler, served
}
