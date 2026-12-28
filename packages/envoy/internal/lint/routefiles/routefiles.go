package routefiles

import (
	"go/token"
	"path/filepath"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/routefile"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/internal/report"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/internal/routes"
)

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
