package main

//ci:reads packages/envoy/cmd/dispatch/mounted_paths.go TestEveryMountedRouteHasOneFamily parses the process's routing.Mount declarations for the probes and /metrics

import (
	"cmp"
	"go/ast"
	"go/token"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/githubapi"
	_ "github.com/sjawhar/envoy/internal/dispatch/routes"
	"github.com/sjawhar/envoy/internal/gosource"
)

// Every route the server mounts is in one family: each workload route in exactly one row of the
// table, each other mount in none of them, and each row a workload route the server mounts, so the
// mounts mix-fetch and route-census read (workloadMounts) are the server's workload mounts in its
// order. The example routes of the baseline's family table are each in their family, the two
// websockets among them, with GET and POST of one pattern told apart by their kind.
func TestEveryMountedRouteHasOneFamily(t *testing.T) {
	t.Parallel()
	rows := map[string][]routeFamily{}
	for _, group := range familyTable {
		for _, route := range group.routes {
			rows[route] = append(rows[route], group.family)
		}
	}
	mounted := map[string]bool{}
	var workloadRoutes []mountedRoute
	for _, declared := range serverMounts(t) {
		route := mountedRoute{Method: declared.Method, Pattern: declared.Pattern}
		name := mountPattern(route)
		workload := isWorkload(declared)
		if workload {
			workloadRoutes = append(workloadRoutes, route)
		}
		mounted[name] = workload
		families := rows[name]
		switch {
		case workload && len(families) == 0:
			t.Errorf("%s is mounted and is in no family of familyTable", name)
		case workload && len(families) > 1:
			t.Errorf("%s is in %d families of familyTable: %v", name, len(families), families)
		case !workload && len(families) > 0:
			t.Errorf("%s is no workload route, so it is of family none, and familyTable puts it in %v", name, families)
		}
		if !workload && route.Method != "" {
			if got := classifyRoute(route.Method, route.Pattern).Family; got != familyNone {
				t.Errorf("classifyRoute(%s) = %s, want none", name, got)
			}
		}
	}
	for name := range rows {
		if workload, ok := mounted[name]; !ok || !workload {
			t.Errorf("familyTable holds %s, which the server does not mount as a workload route", name)
		}
	}
	for name := range routeForms {
		if workload, ok := mounted[name]; !ok || !workload {
			t.Errorf("routeForms holds %s, which the server does not mount as a workload route", name)
		}
	}
	if got := workloadMounts(); !slices.Equal(got, workloadRoutes) {
		t.Errorf("workloadMounts is %v, want the server's workload mounts in their order, %v", got, workloadRoutes)
	}
	for _, example := range []struct {
		method, pattern string
		want            routeClass
	}{
		{"GET", "/api/v1/references/questions", routeClass{familyQuestionMap, kindRead}},
		{"GET", "/api/v1/agents/{session_id}/answers", routeClass{familyAnswersPoll, kindRead}},
		{"GET", "/api/v2/agents/{session_id}/answers", routeClass{familyAnswersPoll, kindRead}},
		{"GET", "/api/v1/issues/{key}/comments", routeClass{familyComments, kindRead}},
		{"POST", "/api/v1/issues/{key}/comments", routeClass{familyComments, kindWrite}},
		{"GET", "/api/v2/issues/{key}/comments", routeClass{familyComments, kindRead}},
		{"GET", "/api/v1/comments/{id}", routeClass{familyComments, kindRead}},
		{"GET", "/api/v1/artifacts/{id}/versions/{number}", routeClass{familyDocuments, kindRead}},
		{"GET", "/api/v1/artifacts/{id}/text", routeClass{familyDocuments, kindRead}},
		{"POST", "/api/v1/artifacts/{id}/edits", routeClass{familyDocuments, kindWrite}},
		{"POST", "/api/v1/issues/{key}/artifacts", routeClass{familyDocuments, kindWrite}},
		{"GET", "/api/v1/issues/{key}", routeClass{familyIssueRead, kindRead}},
		{"GET", "/api/v2/issues/{key}", routeClass{familyIssueRead, kindRead}},
		{"GET", "/api/v1/references", routeClass{familyReferences, kindRead}},
		{"GET", "/api/v1/issues/{key}/references", routeClass{familyReferences, kindRead}},
		{"GET", "/api/v1/issues/{key}/events", routeClass{familyEvents, kindRead}},
		{"GET", "/api/v1/events/log", routeClass{familyEvents, kindRead}},
		{"GET", "/api/v1/asks/{id}", routeClass{familyAsks, kindRead}},
		{"GET", "/api/v1/issues/{key}/asks", routeClass{familyAsks, kindRead}},
		{"GET", "/api/v1/me/replies", routeClass{familyAsks, kindRead}},
		{"GET", "/api/v1/asks/open", routeClass{familyAsks, kindRead}},
		{"POST", "/api/v1/asks/{id}/answer", routeClass{familyAsks, kindWrite}},
		{"GET", "/api/v1/search", routeClass{familySearch, kindRead}},
		{"GET", "/api/v1/search/results", routeClass{familySearch, kindRead}},
		{"POST", "/api/v1/projects/{key}/related", routeClass{familySearch, kindWrite}},
		{"GET", "/api/v1/issues/{key}/summary", routeClass{familyOther, kindRead}},
		{"GET", "/api/v1/issues/{key}/steps", routeClass{familyOther, kindRead}},
		{"GET", "/api/v1/whoami", routeClass{familyOther, kindRead}},
		{"GET", "/auth/whoami", routeClass{familyOther, kindRead}},
		{"GET", "/api/v1/issues/{key}/coverage", routeClass{familyOther, kindRead}},
		{"GET", "/api/v1/agents", routeClass{familyOther, kindRead}},
		{"POST", "/api/v1/issues", routeClass{familyOther, kindWrite}},
		{"POST", githubapi.Prefix, routeClass{familyOther, kindWrite}},
		{"GET", "/ws/live", routeClass{familyWebsockets, kindRead}},
		{"GET", "/ws/doc/{room}", routeClass{familyWebsockets, kindRead}},
		{"GET", "/healthz", routeClass{familyNone, kindRead}},
		{"GET", "/metrics", routeClass{familyNone, kindRead}},
		{"GET", "/", routeClass{familyNone, kindRead}},
		{"GET", "unmatched", routeClass{familyNone, kindRead}},
		{"other", "/api/v1/issues/{key}", routeClass{familyNone, kindWrite}},
	} {
		if got := classifyRoute(example.method, example.pattern); got != example.want {
			t.Errorf("classifyRoute(%s %s) = %+v, want %+v", example.method, example.pattern, got, example.want)
		}
	}
}

// notWorkload are the mounts that serve no work of Dispatch's clients, beside the test hooks: the
// web app's files, dev sign-in mode's route, and the process's probes and /metrics.
var notWorkload = map[string]bool{
	"/":                     true,
	"GET /auth/_dev/signin": true,
	"GET /healthz":          true,
	"GET /livez":            true,
	"GET /readyz":           true,
	"GET /metrics":          true,
}

// isWorkload is whether a mount serves the work of Dispatch's clients: a route of the API at
// either version, a websocket, a sign-in route or the GitHub proxy. A test hook, which the server
// declares one (api.MountedRoute.TestHook), and a mount notWorkload holds are no workload.
func isWorkload(route dispatchapi.MountedRoute) bool {
	return !route.TestHook() && !notWorkload[mountPattern(mountedRoute{Method: route.Method, Pattern: route.Pattern})]
}

// A mount is a test hook where the server declares it one, whatever its path: each mount the
// server declares a hook is no workload, and a mount whose path holds /_test that the server
// declares no hook is one.
func TestATestHookIsTheServersDeclarationNotItsPath(t *testing.T) {
	t.Parallel()
	hooks := 0
	for _, route := range dispatchapi.DeclaredRoutes() {
		if !route.TestHook() {
			continue
		}
		hooks++
		if isWorkload(route) {
			t.Errorf("%s %s is a test hook the server declares, and isWorkload takes it for a workload route", route.Method, route.Pattern)
		}
	}
	if hooks == 0 {
		t.Fatal("UNKNOWN: the server declares no test hook")
	}
	unhooked := dispatchapi.MountedRoute{Method: http.MethodGet, Pattern: "/api/v2/projects/{key}/_test-plans"}
	if unhooked.TestHook() {
		t.Fatalf("UNKNOWN: the server declares %s a test hook", unhooked.Pattern)
	}
	if !isWorkload(unhooked) {
		t.Errorf("isWorkload(GET %s) is false, and the server declares no hook of it", unhooked.Pattern)
	}
}

// serverMounts is every mount of a Dispatch process, each once, sorted by pattern and then
// method: api.DeclaredRoutes, which reads the route table and the routing declarations of the
// packages this test links, the router's (internal/dispatch/routes/mounted_paths.go) among them,
// and the process's own declarations (cmd/dispatch/mounted_paths.go), read from their source,
// since no test links a package main.
func serverMounts(t *testing.T) []dispatchapi.MountedRoute {
	t.Helper()
	mounts := dispatchapi.DeclaredRoutes()
	const process = "../cmd/dispatch/mounted_paths.go"
	fset := token.NewFileSet()
	file, err := gosource.ParseFile(fset, process, nil)
	if err != nil {
		t.Fatalf("parse %s: %v", process, err)
	}
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		if selector, ok := call.Fun.(*ast.SelectorExpr); !ok || selector.Sel.Name != "Mount" || len(call.Args) != 4 {
			return true
		}
		var method string
		switch arg := call.Args[1].(type) {
		case *ast.SelectorExpr:
			method = strings.ToUpper(strings.TrimPrefix(arg.Sel.Name, "Method"))
		case *ast.BasicLit:
			if method, err = strconv.Unquote(arg.Value); err != nil {
				t.Fatalf("%s: %v", fset.Position(arg.Pos()), err)
			}
		default:
			t.Fatalf("%s: a mount whose method this test cannot read", fset.Position(call.Pos()))
		}
		literal, ok := call.Args[2].(*ast.BasicLit)
		if !ok {
			t.Fatalf("%s: a mount whose pattern this test cannot read", fset.Position(call.Pos()))
		}
		pattern, err := strconv.Unquote(literal.Value)
		if err != nil {
			t.Fatalf("%s: %v", fset.Position(literal.Pos()), err)
		}
		if mount := (dispatchapi.MountedRoute{Method: method, Pattern: pattern}); !slices.Contains(mounts, mount) {
			mounts = append(mounts, mount)
		}
		return true
	})
	for _, want := range []dispatchapi.MountedRoute{
		{Method: http.MethodGet, Pattern: "/healthz"},
		{Method: http.MethodGet, Pattern: "/auth/start"},
		{Method: http.MethodGet, Pattern: "/ws/live"},
		{Method: http.MethodGet, Pattern: "/ws/doc/{room}"},
		{Pattern: "/"},
	} {
		if !slices.Contains(mounts, want) {
			t.Fatalf("UNKNOWN: the mounts read hold no %q, so the process's, the router's and the API's were not all read: %v", mountPattern(mountedRoute{Method: want.Method, Pattern: want.Pattern}), mounts)
		}
	}
	slices.SortFunc(mounts, func(left, right dispatchapi.MountedRoute) int {
		return cmp.Or(cmp.Compare(left.Pattern, right.Pattern), cmp.Compare(left.Method, right.Method))
	})
	return mounts
}
