// Package routefiles holds the rule that each route of the Dispatch server's package api is
// declared in the file that internal/dispatch/routefile.Name names for its method and pattern,
// and that file declares that route alone: a routeDecl at its /api/v1 pattern, and a routeRow at
// /api/v2 and its version-free pattern (internal/dispatch/api/routes_table.go, routeDecl).
//
// The name is what makes two branches that add one route meet as one file added twice, which git
// refuses to merge, rather than as two files that merge cleanly and leave the route declared
// twice. The server's registries hold every declaration of the package's non-test files, so a
// declaration outside a route file, and each declaration of a route file that holds more than
// one, is reported too: either is a route of the registries that no file of its own declares. A
// route declared a second time in a file of another route's name, where the file its own name
// names declares it alone, is TestNoRouteIsDeclaredTwice's to refuse.
//
// The rule reads the declarations as package routes reads them, from the package's non-test
// files; a declaration whose method or pattern it cannot read is reported, never passed over.
package routefiles

import (
	"go/token"
	"path/filepath"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/dispatch/routefile"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

// Analyzer reports each route of package api that is not declared alone in the file its name
// names.
var Analyzer = &analysis.Analyzer{
	Name:     "routefiles",
	Doc:      "reports a route declared in a non-test file of internal/dispatch/api that is not declared alone in the route file internal/dispatch/routefile.Name names for its method and pattern, and a declaration whose method or pattern the rule cannot read",
	Requires: []*analysis.Analyzer{routes.Analyzer},
	Run:      run,
}

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() != routes.APIPackage {
		return nil, nil
	}
	read := pass.ResultOf[routes.Analyzer].(*routes.Result)
	for unknown := range read.Table.Unread(routes.FieldMethod, routes.FieldPattern) {
		report.Absence(pass, unknown.Pos(), "a route declaration whose route the rule cannot read: %s", unknown.Why)
	}
	// Each route a declaration the rule can read declares, and the routes each route file
	// declares. A routeRow's route is its /api/v2 mount, at /api/v2 and its version-free pattern.
	type declaredRoute struct {
		method, pattern, name, file string
		at                          token.Pos
	}
	var declared []declaredRoute
	declaredIn := map[string][]string{}
	for _, each := range read.Declared {
		declaration := each.Declaration
		if declaration.Unknown(routes.FieldMethod) || declaration.Unknown(routes.FieldPattern) {
			continue
		}
		route := declaredRoute{method: declaration.Method, pattern: declaration.Pattern, file: filepath.Base(each.File), at: each.Fields[routes.FieldPattern].Pos()}
		if declaration.Row {
			route.pattern = "/api/v2" + route.pattern
		}
		route.name = route.method + " " + route.pattern
		declared = append(declared, route)
		if routefile.Is(route.file) {
			declaredIn[route.file] = append(declaredIn[route.file], route.name)
		}
	}
	for _, route := range declared {
		want, err := routefile.Name(route.method, route.pattern)
		switch {
		case err != nil:
			report.Reportf(pass, route.at, "%s names no route file: %v", route.name, err)
		case !routefile.Is(route.file):
			report.Reportf(pass, route.at, "%s is declared in %s, which is no route file, so the registries hold a route no route file declares: declare it in %s alone",
				route.name, route.file, want)
		case len(declaredIn[route.file]) > 1:
			report.Reportf(pass, route.at, "%s is declared in %s, which declares %d routes (%s), and a route file declares one route alone: declare it in %s alone",
				route.name, route.file, len(declaredIn[route.file]), strings.Join(declaredIn[route.file], ", "), want)
		case len(declaredIn[want]) != 1 || declaredIn[want][0] != route.name:
			holds := "no route"
			if len(declaredIn[want]) > 0 {
				holds = strings.Join(declaredIn[want], ", ")
			}
			report.Reportf(pass, route.at, "%s is declared in %s, and %s, the file its name names, declares %s: declare it in %s alone",
				route.name, route.file, want, holds, want)
		}
	}
	return nil, nil
}
