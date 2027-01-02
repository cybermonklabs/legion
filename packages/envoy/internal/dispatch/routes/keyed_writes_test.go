//go:build testhooks

package routes

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/requestkit"
	"github.com/sjawhar/envoy/internal/dispatch/githubapi"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
)

func mounted(t *testing.T, devSignIn bool) *routing.RecordingMux {
	t.Helper()
	mux := &routing.RecordingMux{}
	_, background := mountOn(newKeyedCensusContext(t, devSignIn), mux, api.Register, roles.All)
	cleanupRouterBackground(t, background)
	return mux
}

func TestTheGitHubProxyRefusesAWrite(t *testing.T) {
	t.Parallel()
	response := httptest.NewRecorder()
	post := httptest.NewRequest(http.MethodPost, "http://dispatch.test"+githubapi.Prefix+"repos/o/r", strings.NewReader("{}"))
	post.Header.Set("X-Dispatch-User", "alice@d.example")
	mounted(t, false).ServeHTTP(response, post)
	if response.Code != http.StatusMethodNotAllowed {
		t.Fatalf("a signed-in POST to the GitHub proxy answered %d %s, want 405", response.Code, response.Body.String())
	}
}

func newKeyedCensusContext(t *testing.T, devSignIn bool) *AppContext {
	t.Helper()
	people := newMemoryPeople()
	options := AppContextOptions{
		SigningKey: testSigningKey,
		People:     people,
		Identity:   identity.HeaderIdentity{People: people},
		Lifetime:   t.Context(),
		TestHooks:  everyRouteHooks(),
	}
	if devSignIn {
		options.Sessions = &memorySessionStore{}
		options.ServerURL = devSignInOrigin
		options.DevSignIn = true
	}
	ctx, err := BuildAppContext(withDocuments(t, options))
	if err != nil {
		t.Fatalf("build context: %v", err)
	}
	standInEventLog(ctx, 0)
	return ctx
}

func servedRoutePatterns(t *testing.T, mux *routing.RecordingMux) map[string]bool {
	t.Helper()
	type indexEntry struct {
		Method string `json:"method"`
		Path   string `json:"path"`
	}
	table := map[string]bool{}
	for _, read := range []struct {
		path string
		list func([]byte) ([]indexEntry, error)
	}{
		{"/api/v1", func(body []byte) ([]indexEntry, error) {
			var index struct {
				Routes []indexEntry `json:"routes"`
			}
			err := json.Unmarshal(body, &index)
			return index.Routes, err
		}},
		{"/api/v2", func(body []byte) ([]indexEntry, error) {
			var index struct {
				Items []indexEntry `json:"items"`
			}
			err := json.Unmarshal(body, &index)
			return index.Items, err
		}},
	} {
		response := httptest.NewRecorder()
		mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "http://dispatch.test"+read.path, nil))
		routes, err := read.list(response.Body.Bytes())
		if err != nil || len(routes) == 0 {
			t.Fatalf("GET %s answered %d %s (%v), want the table's index", read.path, response.Code, response.Body.String(), err)
		}
		for _, route := range routes {
			table[route.Method+" "+route.Path] = true
		}
	}
	for call := range internalRows(t, mux) {
		table[call] = true
	}
	for route := range endedRows() {
		table[route] = true
	}
	return table
}

// endedRows is what the rule of each ended route names as its auth. No index names such a route, and
// the build for tests mounts it.
func endedRows() map[string]string {
	ended := map[string]string{}
	for _, declared := range slices.Concat(api.Bindings(core.Deps{}), api.V1LegacyBindings(core.Deps{})) {
		if route := declared.Route; route.HasEnded() {
			ended[route.Method+" "+route.Pattern] = requestkit.CallerRuleAuth(route.Caller)
		}
	}
	return ended
}

func internalRows(t *testing.T, mux http.Handler) map[string]string {
	t.Helper()
	response := httptest.NewRecorder()
	mux.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "http://dispatch.test"+requestkit.OpenAPIInternalPath, nil))
	var document struct {
		Paths map[string]map[string]struct {
			Auth string `json:"x-auth"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &document); err != nil || len(document.Paths) == 0 {
		t.Fatalf("GET %s answered %d %.512s (%v), want the document of the internal calls", requestkit.OpenAPIInternalPath, response.Code, response.Body.String(), err)
	}
	calls := map[string]string{}
	for path, operations := range document.Paths {
		for method, operation := range operations {
			calls[strings.ToUpper(method)+" "+path] = operation.Auth
		}
	}
	return calls
}
