package routes

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// anonymousCensus is the status each route that answers before the route table's credential checks
// gives a request that carries no credential, on a router with header identity, no sign-in issuer
// configured (so sign-in's start and callback answer 503), no GitHub account linking configured
// (so a link's completion answers 503) and no dashboard build (so / answers 404): each
// routing.Mount row this binary registers, and each row of the table whose index names it public.
// A row a method-less mount serves is asked with GET, and a wildcard is filled with x. The GitHub
// link's callback reads no credential and refuses a request with no code or state 400, its relay
// document reads nothing of the request, and its start refuses a request that signs no person in.
// E8's anonymous-census.sh asks the same paths of a deployment.
var anonymousCensus = map[string]int{
	"GET /auth/start":                    http.StatusServiceUnavailable,
	"GET /auth/callback":                 http.StatusServiceUnavailable,
	"POST /auth/logout":                  http.StatusUnauthorized,
	"GET /auth/whoami":                   http.StatusUnauthorized,
	"POST /auth/passkey/register/begin":  http.StatusServiceUnavailable,
	"POST /auth/passkey/register/finish": http.StatusServiceUnavailable,
	"POST /auth/passkey/login/begin":     http.StatusServiceUnavailable,
	"POST /auth/passkey/login/finish":    http.StatusServiceUnavailable,
	"POST /auth/github/start":            http.StatusUnauthorized,
	"GET /auth/github/callback":          http.StatusBadRequest,
	"GET /auth/github/complete":          http.StatusOK,
	"POST /auth/github/complete":         http.StatusServiceUnavailable,
	"POST /api/csp-reports":              http.StatusUnsupportedMediaType,
	"POST /api/v2/rum/forward":           http.StatusUnauthorized,
	"GET /api/github/rest/":              http.StatusUnauthorized,
	"GET /":                              http.StatusNotFound,
	"GET /auth/_dev/signin":              http.StatusNotFound,
	"GET /ws/doc/x":                      http.StatusUnauthorized,
	"GET /ws/live":                       http.StatusUnauthorized,
	"GET /api/v1":                        http.StatusOK,
	"GET /api/v1/schema/blocks":          http.StatusOK,
	"GET /api/v2":                        http.StatusOK,
	"GET /api/v2/block-schema":           http.StatusOK,
	"GET /api/v2/lens-kinds":             http.StatusOK,
	"GET /api/v2/openapi":                http.StatusOK,
}

// TestEveryMountOutsideTheTableSaysWhatItAnswersWithoutACredential asks each route anonymousCensus
// names, with no credential, and holds its status to the census. A mount or a public row the census
// does not name fails, as does a census entry no route answers for.
func TestEveryMountOutsideTheTableSaysWhatItAnswersWithoutACredential(t *testing.T) {
	t.Parallel()
	handler := storeRouter(t, storetest.Open(t))
	asked := map[string]bool{}
	for _, row := range routing.All() {
		if row.Mux != routing.RouterMux {
			continue
		}
		method := row.Method
		if method == "" {
			method = http.MethodGet
		}
		asked[method+" "+strings.ReplaceAll(strings.ReplaceAll(row.Pattern, "{room}", "x"), "{id}", "x")] = true
	}
	type indexEntry struct {
		Method string `json:"method"`
		Path   string `json:"path"`
		Auth   string `json:"auth"`
	}
	for _, index := range []string{"/api/v1", "/api/v2"} {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "http://dispatch.test"+index, nil))
		var read struct {
			Routes []indexEntry `json:"routes"`
			Items  []indexEntry `json:"items"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &read); err != nil || len(read.Routes)+len(read.Items) == 0 {
			t.Fatalf("GET %s answered %d %s (%v), want the table's index", index, response.Code, response.Body.String(), err)
		}
		for _, entry := range append(read.Routes, read.Items...) {
			if entry.Auth == "public" {
				asked[entry.Method+" "+entry.Path] = true
			}
		}
	}
	var faults []string
	for route := range asked {
		method, path, _ := strings.Cut(route, " ")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(method, "http://dispatch.test"+path, nil))
		want, named := anonymousCensus[route]
		switch {
		case !named:
			faults = append(faults, fmt.Sprintf("%s answered %d and the census names no status for it", route, response.Code))
		case response.Code != want:
			faults = append(faults, fmt.Sprintf("%s answered %d, the census names %d", route, response.Code, want))
		}
	}
	for route := range anonymousCensus {
		if !asked[route] {
			faults = append(faults, route+" is in the census and no mount or public row serves it")
		}
	}
	sort.Strings(faults)
	if len(faults) > 0 {
		t.Fatalf("anonymous census faults:\n%s", strings.Join(faults, "\n"))
	}
	if len(asked) == 0 {
		t.Fatal("no route was asked: an empty census proves nothing")
	}
	t.Logf("asked %d routes with no credential", len(asked))
}

func TestEachPackageMountsOnTheRouterExactlyItsRows(t *testing.T) {
	t.Parallel()
	devPattern := devSignInPath.Pattern()
	compare := func(t *testing.T, mux *routing.RecordingMux, devSignIn bool) []string {
		t.Helper()
		table := servedRoutePatterns(t, mux)
		var recorded []routing.RecordedMount
		for _, mount := range mux.Mounts {
			if mount.Row.Package != "" || !table[mount.Pattern] {
				recorded = append(recorded, mount)
			}
		}
		var declared []routing.Row
		for _, row := range routing.All() {
			if !devSignIn && row.Package == "internal/dispatch/routes" && row.Method == http.MethodGet && row.Pattern == devPattern {
				continue
			}
			declared = append(declared, row)
		}
		return routing.CompareMounts(recorded, declared, routing.RouterMux)
	}

	t.Run("default", func(t *testing.T) {
		if faults := compare(t, mounted(t, false), false); len(faults) != 0 {
			t.Fatalf("router mount faults: %q", faults)
		}
	})
	t.Run("with dev sign-in", func(t *testing.T) {
		mux := mounted(t, true)
		if faults := compare(t, mux, true); len(faults) != 0 {
			t.Fatalf("router mount faults with dev sign-in: %q", faults)
		}
	})

	t.Run("control", func(t *testing.T) {
		mux := mounted(t, false)
		const planted = "GET /planted-beside-the-rows"
		mux.HandleFunc(planted, func(http.ResponseWriter, *http.Request) {})
		if faults := compare(t, mux, false); len(faults) != 1 || !strings.Contains(faults[0], planted) {
			t.Fatalf("router mount faults = %q, want only the undeclared %s", faults, planted)
		}
	})
}
