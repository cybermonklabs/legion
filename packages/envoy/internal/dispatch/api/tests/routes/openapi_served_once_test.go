//go:build testhooks

package routes_test

import (
	"bytes"
	"net/http"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/apitest/testserver"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// TestTwoServersOfTheSameRoutesServeOneRenderOfTheirDocument: the test build renders each /api/v2
// document once for its process. Two servers of the same routes, whose handlers are closures of
// each server, take one key and serve one render; a server that declares invocations, or routes
// that differ in one description, take another. A cache that any two servers share, or none, fails
// here. TestInvocationDeclarationChangesOnlyTheServedDocument holds each served document to the
// bytes of the static document.
func TestTwoServersOfTheSameRoutesServeOneRenderOfTheirDocument(t *testing.T) {
	t.Parallel()
	type server struct {
		name     string
		declared bool
		mux      *http.ServeMux
		served   *api.ServerForTest
		routes   []core.ApiRoute
		held     []byte
	}
	first, same, declared := &server{name: "a server"}, &server{name: "another of the same routes"},
		&server{name: "a server that declares invocations", declared: true}
	servers := []*server{first, same, declared}
	for _, each := range servers {
		each.mux = http.NewServeMux()
		each.served = api.RegisterForTest(each.mux, t.Context(), core.Deps{TestHooks: core.TestHooks{Enabled: true}, InvocationsDeclared: each.declared})
		if each.routes = api.ServerOpenAPIRoutesForTest(each.served); len(each.routes) == 0 {
			t.Fatalf("%s holds no route to render its document from", each.name)
		}
	}
	key := api.OpenAPIKeyForTest(first.routes, false)
	changed := slices.Clone(first.routes)
	changed[0].Description += " Changed."
	for _, row := range []struct {
		why   string
		key   [32]byte
		equal bool
	}{
		{"a copy of its routes", api.OpenAPIKeyForTest(slices.Clone(first.routes), false), true},
		{"the routes of " + same.name, api.OpenAPIKeyForTest(same.routes, false), true},
		{"its routes declaring invocations", api.OpenAPIKeyForTest(first.routes, true), false},
		{"the routes of " + declared.name, api.OpenAPIKeyForTest(declared.routes, true), false},
		{"its routes with one description changed", api.OpenAPIKeyForTest(changed, false), false},
	} {
		if (row.key == key) != row.equal {
			t.Errorf("the key of %s is the key of %s's routes: %t, want %t", row.why, first.name, row.key == key, row.equal)
		}
	}
	for _, each := range servers {
		held, err := api.ServerServedOpenAPIForTest(each.served)
		if err != nil || len(held) == 0 {
			t.Fatalf("%s holds %d bytes for its document (%v), want the document", each.name, len(held), err)
		}
		each.held = held
		if response := testserver.ReadServedOpenAPI(t, each.mux, "", ""); !bytes.Equal(response.Body.Bytes(), held) {
			t.Errorf("%s serves %d bytes at GET /api/v2/openapi, want the %d it holds", each.name, response.Body.Len(), len(held))
		}
	}
	if &first.held[0] != &same.held[0] {
		t.Errorf("%s and %s hold two renders of one document, want the process's one render", first.name, same.name)
	}
	if bytes.Equal(first.held, declared.held) || &first.held[0] == &declared.held[0] {
		t.Errorf("%s serves the document of %s, want its own", declared.name, first.name)
	}
}
