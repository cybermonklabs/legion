package routes

import (
	"encoding/json"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/githubapi"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

// browserWrites is every route the server mounts beside the API's table that serves a write, and
// why it takes no Idempotency-Key: each is the browser's, and no agent client calls it.
var browserWrites = map[string]string{
	"POST /auth/logout":                  "the sign-out resolves its caller and refuses one it cannot, and a second run revokes nothing more",
	"POST /auth/github/start":            "the GitHub link start refuses a machine credential, sets the browser's signed flow cookie and records a pending flow under a fresh nonce; a repeat starts another flow and replaces none",
	"POST /auth/github/complete":         "the GitHub link completion refuses a machine credential and takes its flow's pending row once, so a repeat of the same POST finds it taken and links nothing",
	"POST /auth/passkey/register/begin":  "enrollment begin writes no rows and sends a challenge cookie",
	"POST /auth/passkey/register/finish": "an enrollment finish spends its challenge; a replay is refused",
	"POST /auth/passkey/login/begin":     "sign-in begin writes no rows and sends a challenge cookie",
	"POST /auth/passkey/login/finish":    "a sign-in finish spends its challenge; a replay is refused",
	"POST /api/csp-reports":              "a browser's CSP violation report writes nothing as anyone, only a log line and a count",
	"POST /api/v2/rum/forward":           "the browser posts RUM batches to a fixed intake; it changes no Dispatch state",
	githubapi.Prefix:                     "the GitHub proxy answers every method but GET 405 and writes nothing",
	"/":                                  "the dashboard's files are read and never written",
}

// mounted records the routes that the server mounts.
func mounted(t *testing.T, devSignIn bool) *routing.RecordingMux {
	t.Helper()
	mux := &routing.RecordingMux{}
	_, background := mount(newKeyedCensusContext(t, devSignIn), mux)
	cleanupRouterBackground(t, background)
	return mux
}

// Every route the server serves is mounted by one function (mount), the API's table among them,
// so the census reads the routes from that mounting rather than from a list kept beside it. Each
// that serves a write - a POST or PATCH pattern, a PUT or DELETE one under /api/v2,
// or one that names
// no method and so serves every method - is a row of the API's table, which the API wraps in its
// keyed layer where keyedMethod keys it and walks row by row (the api package's
// TestAKeyedWriteNeverRunsUnkeyed), or one of browserWrites. A write mounted later beside them
// fails here, as the control's does.
func TestAKeyedWriteNeverRunsUnkeyed(t *testing.T) {
	t.Parallel()
	t.Run("control", func(t *testing.T) {
		mux := mounted(t, false)
		const planted = "POST /api/v1/planted-outside-the-table"
		mux.HandleFunc(planted, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusNoContent) })
		want := append(slices.Collect(maps.Keys(browserWrites)), planted)
		slices.Sort(want)
		if outside := writesBesideTheTable(t, mux); !slices.Equal(outside, want) {
			t.Fatalf("the census named %q, want the browser's writes and the planted one, %q", outside, want)
		}
	})

	mux := mounted(t, false)
	if outside, want := writesBesideTheTable(t, mux), slices.Sorted(maps.Keys(browserWrites)); !slices.Equal(outside, want) {
		t.Fatalf("the server mounts these writes beside the API's table: %q, want exactly the browser's %q", outside, want)
	}
	response := httptest.NewRecorder()
	post := httptest.NewRequest(http.MethodPost, "http://dispatch.test"+githubapi.Prefix+"repos/o/r", strings.NewReader("{}"))
	post.Header.Set("X-Dispatch-User", "alice@d.example")
	mux.ServeHTTP(response, post)
	if response.Code != http.StatusMethodNotAllowed {
		t.Fatalf("a signed-in POST to the GitHub proxy answered %d %s, want 405", response.Code, response.Body.String())
	}
}

// newKeyedCensusContext enables test hooks so the census covers their routes too.
func newKeyedCensusContext(t *testing.T, devSignIn bool) *AppContext {
	t.Helper()
	people := newMemoryPeople()
	options := AppContextOptions{
		SigningKey:       testSigningKey,
		People:           people,
		Identity:         identity.HeaderIdentity{People: people},
		Lifetime:         t.Context(),
		TestHooksEnabled: true,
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

// servedRoutePatterns reads the route table's patterns from the two served indexes.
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
	return table
}

// writesBesideTheTable returns the sorted patterns that can serve a write and have no API row.
func writesBesideTheTable(t *testing.T, mux *routing.RecordingMux) []string {
	t.Helper()
	table := servedRoutePatterns(t, mux)
	var outside []string
	for _, mount := range mux.Mounts {
		pattern := mount.Pattern
		method, path, named := strings.Cut(pattern, " ")
		write := method == http.MethodPost || method == http.MethodPatch ||
			((method == http.MethodPut || method == http.MethodDelete) && strings.HasPrefix(path, "/api/v2/"))
		if (!named || write) && !table[pattern] {
			outside = append(outside, pattern)
		}
	}
	slices.Sort(outside)
	return outside
}
