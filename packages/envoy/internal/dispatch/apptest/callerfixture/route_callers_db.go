//go:build testhooks

package callerfixture

import (
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/documents"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"net/http"
	"net/http/httptest"
	"slices"
	"testing"
)

func (mount CallerMount) CodeName(code apicode.Code) string {
	name, _, _ := apirefusal.VersionPair(core.ApiRouteRefusalFormForTest(mount.Route), code)
	return name
}

func (w *CallerWorld) Probe(t *testing.T, mount CallerMount, request *http.Request) (CallerReply, int) {
	t.Helper()
	ran := 0
	counter := func(rw http.ResponseWriter, _ *http.Request) {
		ran++
		rw.WriteHeader(http.StatusNoContent)
	}
	mux := http.NewServeMux()
	switch {
	case !mount.Socket:
		route := mount.Route
		route.Handler = counter
		if route.AuthorizeRequestKey != nil {
			route.AuthorizeRequestKey = w.servedRoute(t, mount).AuthorizeRequestKey
		}
		mux.HandleFunc(mount.Name(), api.ServerRouteHandlerForTest(w.Served, route))
	case mount.Pattern == core.LiveSocketPatternForTest:
		mux.Handle(mount.Name(), api.ServerLiveSocketHandlerForTest(w.Served, counter))
	default:
		mux.Handle(mount.Name(), api.ServerDocumentSocketHandlerForTest(w.Served, callerProbedDocuments{DocumentSocketForTest: w.Deps.Docs.(documents.DocumentSocketForTest), serve: counter}))
	}
	sent, key := request.Method+" "+request.URL.RequestURI(), request.Header.Get(contracts.IdempotencyKeyHeader)
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, request)
	return callerReplyOf(t, sent, response.Code, response.Result().Header, response.Body, key), ran
}

func (w *CallerWorld) servedRoute(t *testing.T, mount CallerMount) core.ApiRouteForTest {
	t.Helper()
	routes := api.ServerRoutesForTest(w.Served)
	at := slices.IndexFunc(routes, func(route core.ApiRouteForTest) bool {
		return route.Method == mount.Method && route.Pattern == mount.Pattern
	})
	if at < 0 {
		t.Fatalf("the served server mounts no %s", mount.Name())
	}
	return routes[at]
}

type callerProbedDocuments struct {
	documents.DocumentSocketForTest
	serve http.HandlerFunc
}

func (d callerProbedDocuments) ServeHTTP(w http.ResponseWriter, r *http.Request) { d.serve(w, r) }
