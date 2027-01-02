package main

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

// An older server logged the day that the load replays, so the table keeps the family of each route
// that has ended since.
var endedRoutes = []string{
	"DELETE /api/v1/artifacts/{id}/subscribers/{session_id}",
	"POST /api/v1/asks/{id}/instructed-rewrites",
	"POST /api/v1/asks/{id}/rewrites",
	"GET /api/v1/asks/{id}/rewrites/stream",
	"GET /api/v1/broadcasts",
	"POST /api/v1/broadcasts",
	"GET /api/v1/broadcasts/{id}",
	"GET /api/v1/ci-reconcile/passes",
	"GET /api/v1/ci-verification",
	"GET /api/v1/covered-repositories",
	"POST /api/v1/definitions",
	"GET /api/v1/definitions/{id}",
	"GET /api/v1/definitions/{id}/stream",
	"POST /api/v1/deploys",
	"GET /api/v1/going/catalogue",
	"GET /api/v1/issues/{key}/attestations",
	"GET /api/v1/issues/{key}/legion",
	"POST /api/v1/issues/{key}/lenses",
	"PUT /api/v1/issues/{key}/pull-request-attestations/{generation}/{task}/{attester}/{place}/{owner}/{repo}/{number}",
	"PUT /api/v1/issues/{key}/role-holders",
	"POST /api/v1/issues/{key}/status-writes",
	"DELETE /api/v1/issues/{key}/subscribers/{session_id}",
	"GET /api/v1/machine-logins",
	"POST /api/v1/machine-logins/{id}/revoke",
	"GET /api/v1/me/asks/waiting-count",
	"DELETE /api/v1/me/asks/{id}/snooze",
	"PUT /api/v1/me/asks/{id}/snooze",
	"GET /api/v1/me/definitions",
	"DELETE /api/v1/me/github-account",
	"GET /api/v1/me/push",
	"POST /api/v1/me/push-subscriptions",
	"DELETE /api/v1/me/push-subscriptions/{id}",
	"GET /api/v1/members",
	"PUT /api/v1/members/{email}",
	"GET /api/v1/near-copy-checks",
	"GET /api/v1/near-copy-checks/{id}",
	"POST /api/v1/priorities",
	"DELETE /api/v1/priorities/{id}",
	"GET /api/v1/projects/{key}/access",
	"PUT /api/v1/projects/{key}/access",
	"DELETE /api/v1/projects/{key}/access/persons/{email}",
	"PUT /api/v1/projects/{key}/access/persons/{email}",
	"GET /api/v1/projects/{key}/controller",
	"GET /api/v1/projects/{key}/legion/fence",
	"PUT /api/v1/projects/{key}/legion/fence",
	"GET /api/v1/projects/{key}/legion/observations",
	"GET /api/v1/projects/{key}/privacy-state",
	"PUT /api/v1/projects/{key}/privacy-state/acks/{store}",
	"GET /api/v1/projects/{key}/related",
	"GET /api/v1/reference-row-count",
	"GET /api/v1/reference-rows",
	"GET /api/v1/schema/blocks",
	"GET /api/v1/search-records",
	"POST /api/v1/search-records/{id}/opened-hits",
	"GET /api/v1/search/coverage",
	"GET /api/v1/server-processes",
	"PUT /api/v1/settings/delivery",
	"DELETE /api/v1/settings/new-issue",
	"PUT /api/v1/settings/new-issue",
	"GET /api/v1/signins",
	"POST /api/v1/signins/{id}/revoke",
	"GET /api/v1/words",
	"POST /api/v2/issues/{key}/runs/{run}/launches/{number}/task-text",
	"POST /api/v2/me/capability-checks",
	"GET /api/v2/merge-bot/tree-checks",
	"GET /api/v2/source-maps/{file}",
}

// Every route the server mounts is in one family: each workload route in exactly one row of the
// table, each other mount in none of them, and each row a workload route the server mounts or one
// of endedRoutes. So the mounts that mix-fetch and route-census read (workloadMounts) are, without
// the ended ones, the server's workload mounts in its order. The example routes of the baseline's family table are each in their family, the two
// websockets among them, with GET and POST of one pattern told apart by their kind.
func TestEveryMountedRouteHasOneFamily(t *testing.T) {
	t.Parallel()
	ended := map[string]bool{}
	for _, name := range endedRoutes {
		ended[name] = true
	}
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
		if workload, ok := mounted[name]; (!ok || !workload) && !ended[name] {
			t.Errorf("familyTable holds %s, which the server does not mount as a workload route", name)
		}
	}
	for name := range routeForms {
		if workload, ok := mounted[name]; !ok || !workload {
			t.Errorf("routeForms holds %s, which the server does not mount as a workload route", name)
		}
	}
	for _, name := range endedRoutes {
		if _, ok := mounted[name]; ok || len(rows[name]) != 1 {
			t.Errorf("endedRoutes holds %s: the server mounts it: %t, and it is in %d families of familyTable; want an ended route in one family", name, ok, len(rows[name]))
		}
	}
	got := slices.DeleteFunc(slices.Clone(workloadMounts()), func(route mountedRoute) bool { return ended[mountPattern(route)] })
	if !slices.Equal(got, workloadRoutes) {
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

var notWorkload = map[string]bool{
	"/":                     true,
	"GET /auth/_dev/signin": true,
	"GET /healthz":          true,
	"GET /livez":            true,
	"GET /readyz":           true,
	"GET /metrics":          true,
}

func isWorkload(route dispatchapi.MountedRoute) bool {
	return !testHookMounts()[route] && !notWorkload[mountPattern(mountedRoute{Method: route.Method, Pattern: route.Pattern})]
}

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
		if selector, ok := call.Fun.(*ast.SelectorExpr); !ok || selector.Sel.Name != "Mount" {
			return true
		}
		if len(call.Args) != 5 {
			t.Fatalf("UNKNOWN: %s: a mount of %d arguments, where this test reads a module, a mux, a method, a pattern and what it serves", fset.Position(call.Pos()), len(call.Args))
		}
		var method string
		switch arg := call.Args[2].(type) {
		case *ast.SelectorExpr:
			method = strings.ToUpper(strings.TrimPrefix(arg.Sel.Name, "Method"))
		case *ast.BasicLit:
			if method, err = strconv.Unquote(arg.Value); err != nil {
				t.Fatalf("%s: %v", fset.Position(arg.Pos()), err)
			}
		default:
			t.Fatalf("%s: a mount whose method this test cannot read", fset.Position(call.Pos()))
		}
		literal, ok := call.Args[3].(*ast.BasicLit)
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
