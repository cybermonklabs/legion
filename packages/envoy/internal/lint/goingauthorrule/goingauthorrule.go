package goingauthorrule

import (
	"go/ast"
	"go/token"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

var Analyzer = &analysis.Analyzer{
	Name: "goingauthorrule",
	Doc:  "reports a func goingActorNamesSomebody in internal/dispatch/api/going_routes.go, and a count other than one of its calls of graphstore.ProvesAuthor (goingAsker) and of graphstore.NamesCredential (goingRunIsTheCallers)",
	Run:  run,
}

const (
	apiPackage    = routes.APIPackage
	routesFile    = "going_routes.go"
	copyOfTheRule = "goingActorNamesSomebody"
	graphstore    = "graphstore"
)

type test struct {
	name   string
	holder string
	why    string
}

var tests = []test{
	{name: "ProvesAuthor", holder: "goingAsker", why: "the asker's test alone"},
	{name: "NamesCredential", holder: "goingRunIsTheCallers", why: "the run's owner test alone"},
}

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() != apiPackage {
		return nil, nil
	}
	file := astread.FileNamed(pass, routesFile)
	if file == nil {
		report.Absence(pass, token.NoPos, "package api holds no %s, whose going routes ask graphstore's author rule (graphstore.ProvesAuthor) and its test of a run's owner (graphstore.NamesCredential)", routesFile)
		return nil, nil
	}
	calls := map[string][]*ast.CallExpr{}
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		if selector, ok := call.Fun.(*ast.SelectorExpr); ok {
			if qualifier, ok := selector.X.(*ast.Ident); ok && qualifier.Name == graphstore {
				calls[selector.Sel.Name] = append(calls[selector.Sel.Name], call)
			}
		}
		return true
	})
	for _, declaration := range file.Decls {
		if function, ok := declaration.(*ast.FuncDecl); ok && function.Recv == nil && function.Name.Name == copyOfTheRule {
			report.Reportf(pass, function.Pos(), "the going routes keep a copy of the author rule (func %s): ask graphstore.ProvesAuthor for the asker and graphstore.NamesCredential for a run's owner, so no second copy exists to drift from the store's rule", copyOfTheRule)
		}
	}
	for _, test := range tests {
		made := calls[test.name]
		if len(made) == 0 {
			report.Absence(pass, astread.DeclarationOf(file, test.holder), "the going routes call graphstore.%s 0 times, want %s (%s): a route that does not ask it keeps a rule of its own", test.name, test.why, test.holder)
			continue
		}
		for _, extra := range made[1:] {
			report.Reportf(pass, extra.Pos(), "the going routes call graphstore.%s %d times, want %s (%s): a second call is a second place the rule is asked, where one decides it", test.name, len(made), test.why, test.holder)
		}
	}
	return nil, nil
}
