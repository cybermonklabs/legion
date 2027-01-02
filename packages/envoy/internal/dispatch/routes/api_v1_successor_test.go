package routes

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

type muxWithout struct {
	api.RouteMux
	gone []string
}

func (m muxWithout) Handle(pattern string, handler http.Handler) {
	if !slices.Contains(m.gone, pattern) {
		m.RouteMux.Handle(pattern, handler)
	}
}

func TestAnEndedAPIV1AddressNamesWhatTookItsPlace(t *testing.T) {
	t.Parallel()
	gone := []string{"GET /api/v1/issues/resolve", "GET /api/v1/issues/{key}", "GET /api/v1/asks/open", "GET /api/v1/asks/{id}", "GET /api/v1/projects"}
	handler, ctx := newTestRouterOn(t, func(mux api.RouteMux, lifetime context.Context, deps core.Deps) api.Background {
		return api.Register(muxWithout{RouteMux: mux, gone: gone}, lifetime, deps)
	}, func(*AppContextOptions) {})
	ctx.endedV1 = newEndedRoutes(map[string]string{
		"POST /api/v1/paints/{id}/revoke": "DELETE /api/v2/tokens/{id}",
		"GET /api/v1/users":               "GET /api/v2/snippets",
		"GET /api/v1/paints":              "GET /api/v2/routes-to-come",
	})
	ctx.endedV2 = newEndedRoutes(map[string]string{
		"GET /api/v2/source-maps/{file}":                                   "GET /assets/{chunk}.js.map",
		"POST /api/v2/me/capability-checks":                                NoSuccessor,
		"POST /api/v2/issues/{key}/runs/{run}/launches/{number}/task-text": ForPrograms + "GET /api/internal/agents/{session_id}/task",
	})
	ctx.goingV2 = newEndedRoutes(map[string]string{
		"GET /api/v2/comments/{id}/body":             "GET /api/v2/artifacts/{id}/versions?limit=1",
		"GET /api/v2/asks/{id}":                      "GET /api/v2/artifacts/{id}/versions" + SuccessorJoin + "GET /api/v2/routes-to-come",
		"GET /api/v2/issues/{key}":                   ForPrograms + "GET /api/internal/routes-to-come",
		"GET /api/v2/projects":                       ForPrograms + "GET /api/internal/openapi",
		"GET /api/v2/projects/{key}/legion/anything": NoSuccessor,
	})
	const document, ask = "0b6c1e52-7a43-4d1e-9f5b-2c8d7e6a9b10", "5a660655-04ad-4ce0-8a9b-93dd03c412b7"
	const list = "its /api/v2 route: "
	for _, tc := range []struct{ what, method, sent, use string }{
		{"a route that /api/v2 serves", http.MethodGet, "/artifacts/" + document + "/versions?limit=1", "GET /api/v2/artifacts/" + document + "/versions in its place. "},
		{"an id that is sent escaped", http.MethodGet, "/artifacts/%30b6c1e52/versions", "GET /api/v2/artifacts/%30b6c1e52/versions in its place. "},
		{"a path that takes another method alone", http.MethodPut, "/artifacts/" + document + "/versions", list},
		{"a path that no route ever had", http.MethodGet, "/no-such-route", list},
		{"an old route whose file names another path", http.MethodPost, "/paints/7/revoke", "DELETE /api/v2/tokens/{id} in its place. "},
		{"an old route with a file, whose path /api/v2 serves too", http.MethodGet, "/users", "GET /api/v2/snippets in its place. "},
		{"an old route whose file names a route that is not served", http.MethodGet, "/paints", list},
		{"an ended route with a successor", http.MethodGet, "/source-maps/index.js", "GET /assets/{chunk}.js.map in its place. "},
		{"an ended route with none", http.MethodPost, "/me/capability-checks", list},
		{"an ended route for programs", http.MethodPost, "/issues/CORE-1/runs/7/launches/1/task-text", list},
		{"a route on its way out whose successor is served", http.MethodGet, "/comments/" + ask + "/body", "GET /api/v2/artifacts/{id}/versions?limit=1 in its place. "},
		{"a route on its way out, one of whose successors is not served", http.MethodGet, "/asks/" + ask, "GET /api/v2/asks/" + ask + " in its place. "},
		{"a route on its way out, whose successor for programs is not served", http.MethodGet, "/issues/CORE-1", "GET /api/v2/issues/CORE-1 in its place. "},
		{"a route on its way out that programs alone call", http.MethodGet, "/projects", list},
		{"a route on its way out with no successor", http.MethodGet, "/projects/CORE/legion/anything", list},
		{"a word in place of an issue's key", http.MethodGet, "/issues/search", list},
		{"a word of an old route in place of an issue's key", http.MethodGet, "/issues/resolve", list},
		{"a word in place of an ask's id", http.MethodGet, "/asks/open", list},
	} {
		body := requireCodedRefusal(t, tc.what, serveAt(handler, tc.method, "/api/v1"+tc.sent), http.StatusGone, "API_V1_ENDED")
		want := "If you typed this path or a script holds it, use " + tc.use + "GET /api/v2 lists every route. " +
			"If a dispatch command chose it, or if dispatch api refuses /api/v2, your dispatch command is old. " + storedNothing + " " + getTheNewestCommand
		if _, said, _ := strings.Cut(body.Error, ". "); said != want || body.Hint != "GET /api/v2" {
			t.Errorf("%s: %s /api/v1%s said %q with the hint %q, want %q and GET /api/v2", tc.what, tc.method, tc.sent, said, body.Hint, want)
		}
	}
}

func TestAnEndedAPIV1AddressIsJudgedByTheServersOwnFiles(t *testing.T) {
	t.Parallel()
	handler, _ := newTestRouter(t)
	for path, use := range map[string]string{
		"/projects/CORE/legion/observations": "use its /api/v2 route: GET /api/v2 lists",
		"/source-maps/index.js":              "use GET /assets/{chunk}.js.map in its place.",
		"/request-keys/upload-3/received":    "use GET /api/v2/request-keys/upload-3/received in its place.",
	} {
		body := requireCodedRefusal(t, path, serveAt(handler, http.MethodGet, "/api/v1"+path), http.StatusGone, "API_V1_ENDED")
		if !strings.Contains(body.Error, use) {
			t.Errorf("GET /api/v1%s answered %q, want %q in it", path, body.Error, use)
		}
	}
}

func TestEachFileOfAnEndedAPIV1RouteIsTold(t *testing.T) {
	t.Parallel()
	handler, _ := newTestRouter(t)
	for route, successor := range endedV1Routes {
		method, pattern, _ := strings.Cut(route, " ")
		body := requireCodedRefusal(t, route, serveAt(handler, method, pattern), http.StatusGone, "API_V1_ENDED")
		if use := "use " + successor + " in its place. "; !strings.Contains(body.Error, use) {
			t.Errorf("%s answered %q, want %q in it: v1/ended/ names a route that Dispatch serves", route, body.Error, use)
		}
	}
}
