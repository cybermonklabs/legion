package main

//ci:reads packages/envoy/internal/dispatch/routes/router.go TestEveryMountBesideTheRouteTableIsDeclared parses routes.mount for the mounts beside the API's table
//ci:reads packages/envoy/cmd/dispatch/main.go TestEveryMountBesideTheRouteTableIsDeclared parses dispatchHandler for the probes and /metrics

import (
	"go/ast"
	"go/parser"
	"go/token"
	"net/http"
	"strconv"
	"testing"

	dispatchapi "github.com/sjawhar/envoy/internal/dispatch/api"
	"github.com/sjawhar/envoy/internal/dispatch/githubapi"
)

// mountPattern is a mounted route as its mux pattern and familyTable spell it: "<method> <path>",
// or the path alone for a mount that takes every method.
func mountPattern(route dispatchapi.MountedRoute) string {
	if route.Method == "" {
		return route.Pattern
	}
	return route.Method + " " + route.Pattern
}

// Every route the server mounts is in one family: each workload route in exactly one row of the
// table, each other mount in none of them, and each row a workload route the server mounts. The
// example routes of the baseline's family table are each in their family, the two websockets
// among them, with GET and POST of one pattern told apart by their kind.
func TestEveryMountedRouteHasOneFamily(t *testing.T) {
	rows := map[string][]routeFamily{}
	for _, group := range familyTable {
		for _, route := range group.routes {
			rows[route] = append(rows[route], group.family)
		}
	}
	mounted := map[string]bool{}
	for _, route := range dispatchapi.DeclaredRoutes() {
		name := mountPattern(route)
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

// Every mount the router and the process make beside the API's table, as their source writes it,
// is a member of api.DeclaredRoutes, which lists those mounts by hand: the sign-in routes and the
// GitHub proxy of routes.mount, and the probes and the metrics of cmd/dispatch's dispatchHandler.
func TestEveryMountBesideTheRouteTableIsDeclared(t *testing.T) {
	declared := map[string]bool{}
	for _, route := range dispatchapi.DeclaredRoutes() {
		declared[mountPattern(route)] = true
	}
	for _, source := range []struct{ file, function string }{
		{"../internal/dispatch/routes/router.go", "mount"},
		{"../cmd/dispatch/main.go", "dispatchHandler"},
	} {
		fset := token.NewFileSet()
		file, err := parser.ParseFile(fset, source.file, nil, parser.SkipObjectResolution)
		if err != nil {
			t.Fatalf("parse %s: %v", source.file, err)
		}
		found := 0
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Name.Name != source.function {
				continue
			}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok || len(call.Args) != 2 {
					return true
				}
				selector, ok := call.Fun.(*ast.SelectorExpr)
				if !ok || (selector.Sel.Name != "Handle" && selector.Sel.Name != "HandleFunc") {
					return true
				}
				var pattern string
				switch arg := call.Args[0].(type) {
				case *ast.BasicLit:
					pattern, err = strconv.Unquote(arg.Value)
					if err != nil {
						t.Fatalf("%s: %v", fset.Position(arg.Pos()), err)
					}
				case *ast.SelectorExpr:
					if arg.Sel.Name != "Prefix" {
						t.Fatalf("%s: a mount whose pattern this test cannot read", fset.Position(arg.Pos()))
					}
					pattern = githubapi.Prefix
				default:
					t.Fatalf("%s: a mount whose pattern this test cannot read", fset.Position(call.Pos()))
				}
				found++
				if !declared[pattern] {
					t.Errorf("%s mounts %q, which api.DeclaredRoutes does not list", fset.Position(call.Pos()), pattern)
				}
				return true
			})
		}
		if found == 0 {
			t.Fatalf("UNKNOWN: %s's %s mounts nothing this test reads", source.file, source.function)
		}
	}
	if !declared[http.MethodGet+" /ws/live"] || !declared[http.MethodGet+" /ws/doc/{room}"] {
		t.Errorf("api.DeclaredRoutes lists no GET /ws/live or no GET /ws/doc/{room}")
	}
}
