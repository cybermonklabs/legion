// Package goingauthorrule holds the rule that the going routes ask the one author rule rather than
// keeping a copy of it: internal/dispatch/api/going_routes.go declares no function
// goingActorNamesSomebody, calls graphstore.ProvesAuthor once (the asker's test, goingAsker), and
// calls graphstore.NamesCredential once (the run's owner test, goingRunIsTheCallers).
//
// Whether a credential proves an author is decided by graphstore.ProvesAuthor, which lives beside
// the store that records an author, and whether a run's record names a credential by
// graphstore.NamesCredential. A copy of either in the going routes drifts from it unnoticed: the
// routes would then answer a run to a credential the store's rule says names nobody, or refuse one
// it says names its author. The author rule's runtime half (the shared agent bearer proves no
// author, and a write that asks to reserve a node for its author on that bearer is refused) is
// held by TestNoReadAnswersANodeTheActingPersonMayNotSee
// (internal/dispatch/api/node_visibility_test.go).
//
// A call is read as it is written: a call of a selector whose left side is the name graphstore,
// anywhere in the file. A call named in a comment is no call. The rule is judged in api's own pass.
// The copy's declaration is reported where it is, each call beyond the one at the call, and a
// missing call at the declaration of the function that held it, or at the file's package clause
// where that function is gone; a file that is gone is reported at the package clause of api's
// first file.
package goingauthorrule

import (
	"go/ast"
	"go/token"
	"path/filepath"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// Analyzer reports a copy of the author rule in api's going routes, and a test of graphstore's
// that they call other than once.
var Analyzer = &analysis.Analyzer{
	Name: "goingauthorrule",
	Doc:  "reports a func goingActorNamesSomebody in internal/dispatch/api/going_routes.go, and a count other than one of its calls of graphstore.ProvesAuthor (goingAsker) and of graphstore.NamesCredential (goingRunIsTheCallers)",
	Run:  run,
}

const (
	// apiPackage is the package of the going routes, and routesFile their file.
	apiPackage = "github.com/sjawhar/envoy/internal/dispatch/api"
	routesFile = "going_routes.go"
	// copyOfTheRule is the function a copy of the author rule was once declared as.
	copyOfTheRule = "goingActorNamesSomebody"
	// graphstore is the name the routes call the store's tests through.
	graphstore = "graphstore"
)

// test is one of graphstore's tests the routes call exactly once, and the function that calls it.
type test struct {
	name   string
	holder string
	why    string
}

// tests are the two tests of graphstore the going routes ask, each once.
var tests = []test{
	{name: "ProvesAuthor", holder: "goingAsker", why: "the asker's test alone"},
	{name: "NamesCredential", holder: "goingRunIsTheCallers", why: "the run's owner test alone"},
}

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() != apiPackage {
		return nil, nil
	}
	var file *ast.File
	for _, candidate := range pass.Files {
		if filepath.Base(pass.Fset.File(candidate.Pos()).Name()) == routesFile {
			file = candidate
		}
	}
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
			report.Absence(pass, declarationOf(file, test.holder), "the going routes call graphstore.%s 0 times, want %s (%s): a route that does not ask it keeps a rule of its own", test.name, test.why, test.holder)
			continue
		}
		for _, extra := range made[1:] {
			report.Reportf(pass, extra.Pos(), "the going routes call graphstore.%s %d times, want %s (%s): a second call is a second place the rule is asked, where one decides it", test.name, len(made), test.why, test.holder)
		}
	}
	return nil, nil
}

// declarationOf is where a missing call is reported: the declaration of the function or method
// named function in file, else file's package clause.
func declarationOf(file *ast.File, function string) token.Pos {
	for _, declared := range file.Decls {
		if fn, ok := declared.(*ast.FuncDecl); ok && fn.Name.Name == function {
			return fn.Pos()
		}
	}
	return file.Package
}
