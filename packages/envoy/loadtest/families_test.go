package main

//ci:reads packages/envoy/cmd/dispatch/mounted_paths.go TestEveryMountBesideTheRouteTableIsDeclared parses the process's routing.Mount declarations for the probes and /metrics

import (
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"

	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/githubapi"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	_ "github.com/sjawhar/envoy/internal/dispatch/routes"
)

// Every route the server mounts is in one family: each workload route in exactly one row of the
// table, each other mount in none of them, and each row a workload route the server mounts, so the
// mounts mix-fetch and route-census read (workloadMounts) are the server's workload mounts in its
// order. The example routes of the baseline's family table are each in their family, the two
// websockets among them, with GET and POST of one pattern told apart by their kind.
func TestEveryMountedRouteHasOneFamily(t *testing.T) {
	rows := map[string][]routeFamily{}
	for _, group := range familyTable {
		for _, route := range group.routes {
			rows[route] = append(rows[route], group.family)
		}
	}
	mounted := map[string]bool{}
	var workloadRoutes []mountedRoute
	for _, route := range dispatchapi.DeclaredRoutes() {
		name := mountPattern(mountedRoute{Method: route.Method, Pattern: route.Pattern})
		if route.Workload {
			workloadRoutes = append(workloadRoutes, mountedRoute{Method: route.Method, Pattern: route.Pattern})
		}
		mounted[name] = route.Workload
		families := rows[name]
		switch {
		case route.Workload && len(families) == 0:
			t.Errorf("%s is mounted and is in no family of familyTable", name)
		case route.Workload && len(families) > 1:
			t.Errorf("%s is in %d families of familyTable: %v", name, len(families), families)
		case !route.Workload && len(families) > 0:
			t.Errorf("%s is no workload route, so it is of family none, and familyTable puts it in %v", name, families)
		}
		if !route.Workload && route.Method != "" {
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

// Every mount the router and the process make beside the API's table is a member of
// api.DeclaredRoutes, which lists those mounts by hand. Each such mount is declared through
// routing.Mount: the router's (internal/dispatch/routes/mounted_paths.go) fill routing.All once the
// routes package is linked, and the process's (cmd/dispatch/mounted_paths.go), in a package main no
// test links, are read from their source.
func TestEveryMountBesideTheRouteTableIsDeclared(t *testing.T) {
	declared := map[string]bool{}
	for _, route := range dispatchapi.DeclaredRoutes() {
		declared[mountPattern(mountedRoute{Method: route.Method, Pattern: route.Pattern})] = true
	}
	mounts := map[string]string{}
	for _, row := range routing.All() {
		mounts[mountPattern(mountedRoute{Method: row.Method, Pattern: row.Pattern})] = row.Package
	}
	const process = "../cmd/dispatch/mounted_paths.go"
	fset := token.NewFileSet()
	file, err := parser.ParseFile(fset, process, nil, parser.SkipObjectResolution)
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
		mounts[mountPattern(mountedRoute{Method: method, Pattern: pattern})] = process
		return true
	})
	for _, want := range []string{"/", "GET /healthz", "GET /auth/start"} {
		if _, ok := mounts[want]; !ok {
			t.Fatalf("UNKNOWN: the mounts read hold no %q, so neither the router's nor the process's were all read: %v", want, mounts)
		}
	}
	for pattern, from := range mounts {
		if !declared[pattern] {
			t.Errorf("%s mounts %q, which api.DeclaredRoutes does not list", from, pattern)
		}
	}
	if !declared[http.MethodGet+" /ws/live"] || !declared[http.MethodGet+" /ws/doc/{room}"] {
		t.Errorf("api.DeclaredRoutes lists no GET /ws/live or no GET /ws/doc/{room}")
	}
}
