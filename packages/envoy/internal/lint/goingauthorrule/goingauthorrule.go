// Package goingauthorrule keeps the going routes and caller gate from copying the store's author
// rule.
//
// Whether a credential proves an author is decided by graphstore.ProvesAuthor, which lives beside
// the store that records an author, and whether a run's record names a credential by
// graphstore.NamesCredential. A copy of either in the going routes or the caller gate drifts from
// it unnoticed: the routes would then answer a run to a credential the store's rule says names
// nobody, or refuse one it says names its author.
//
// A call is read as it is written: a call of a selector whose left side is the name graphstore,
// anywhere in the file. A call named in a comment is no call. The rule is judged in api's own pass.
package goingauthorrule

import (
	"go/ast"
	"go/token"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

// Analyzer reports a copy of the author rule in api's going routes, a call there of the author
// rule their caller rule asks, and a test of graphstore's that the going routes or the caller
// rules call other than once.
var Analyzer = &analysis.Analyzer{
	Name: "goingauthorrule",
	Doc:  "reports a func goingActorNamesSomebody in internal/dispatch/api/going_routes.go, each call there of graphstore.ProvesAuthor, which the caller rule callerAuthor asks, a count other than one of its calls of graphstore.NamesCredential (goingRunIsTheCallers), and a count other than one of route_callers.go's calls of graphstore.ProvesAuthor (callerKind.facts)",
	Run:  run,
}

const apiPackage = routes.APIPackage

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() != apiPackage {
		return nil, nil
	}
	if file := astread.FileNamed(pass, "going_routes.go"); file == nil {
		report.Absence(pass, token.NoPos, "package api holds no going_routes.go, whose going routes ask graphstore's test of a run's owner (graphstore.NamesCredential)")
	} else {
		for _, declaration := range file.Decls {
			if function, ok := declaration.(*ast.FuncDecl); ok && function.Recv == nil && function.Name.Name == "goingActorNamesSomebody" {
				report.Reportf(pass, function.Pos(), "the going routes keep a copy of the author rule (func goingActorNamesSomebody): ask graphstore.NamesCredential for a run's owner and leave the asker to the caller rule callerAuthor, which asks graphstore.ProvesAuthor, so no second copy exists to drift from the store's rule")
			}
		}
		calls := graphstoreCalls(file)
		for _, call := range calls["ProvesAuthor"] {
			report.Reportf(pass, call.Pos(), "the going routes call graphstore.ProvesAuthor, want no call: their caller rule, callerAuthor, asks it (callerKind.facts, route_callers.go), and a call here is a second place the rule is asked, where one decides it")
		}
		exactlyOnce(pass, file, calls["NamesCredential"], "going routes", "NamesCredential", "goingRunIsTheCallers", "the run's owner test alone")
	}
	if file := astread.FileNamed(pass, "route_callers.go"); file == nil {
		report.Absence(pass, token.NoPos, "package api holds no route_callers.go, whose caller rules ask graphstore's author rule for callerAuthor (graphstore.ProvesAuthor)")
	} else {
		calls := graphstoreCalls(file)
		exactlyOnce(pass, file, calls["ProvesAuthor"], "caller rules", "ProvesAuthor", "callerKind.facts", "callerAuthor's test alone")
	}
	return nil, nil
}

func graphstoreCalls(file *ast.File) map[string][]*ast.CallExpr {
	calls := map[string][]*ast.CallExpr{}
	ast.Inspect(file, func(node ast.Node) bool {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			return true
		}
		if selector, ok := call.Fun.(*ast.SelectorExpr); ok {
			if qualifier, ok := selector.X.(*ast.Ident); ok && qualifier.Name == "graphstore" {
				calls[selector.Sel.Name] = append(calls[selector.Sel.Name], call)
			}
		}
		return true
	})
	return calls
}

func exactlyOnce(pass *analysis.Pass, file *ast.File, made []*ast.CallExpr, code, name, holder, why string) {
	if len(made) == 0 {
		function := holder
		if dot := strings.LastIndex(holder, "."); dot >= 0 {
			function = holder[dot+1:]
		}
		report.Absence(pass, astread.DeclarationOf(file, function), "the %s call graphstore.%s 0 times, want %s (%s): %s that do not ask it keep a rule of their own", code, name, why, holder, code)
		return
	}
	for _, extra := range made[1:] {
		report.Reportf(pass, extra.Pos(), "the %s call graphstore.%s %d times, want %s (%s): a second call is a second place the rule is asked, where one decides it", code, name, len(made), why, holder)
	}
}
