// Package goingauthorrule holds the rule that the going routes ask the one author rule rather than
// keeping a copy of it: internal/dispatch/api/going_routes.go declares no function
// goingActorNamesSomebody, calls graphstore.ProvesAuthor nowhere, since the routes' caller rule
// callerAuthor asks it, and calls graphstore.NamesCredential once (the run's owner test,
// goingRunIsTheCallers); internal/dispatch/api/route_callers.go calls graphstore.ProvesAuthor once
// (callerAuthor's test, in callerKind.facts).
//
// Whether a credential proves an author is decided by graphstore.ProvesAuthor, which lives beside
// the store that records an author, and whether a run's record names a credential by
// graphstore.NamesCredential. A copy of either in the going routes or the caller gate drifts from
// it unnoticed: the routes would then answer a run to a credential the store's rule says names
// nobody, or refuse one it says names its author. The author rule's runtime half (the shared agent
// bearer proves no author, a write that asks to reserve a node for its author on that bearer is
// refused, and each going route that asks for a run states callerAuthor) is held by
// TestNoReadAnswersANodeTheActingPersonMayNotSee (internal/dispatch/api/node_visibility_test.go).
//
// A call is read as it is written: a call of a selector whose left side is the name graphstore,
// anywhere in the file. A call named in a comment is no call. The rule is judged in api's own pass.
// The copy's declaration is reported where it is, each call a file should not make at the call,
// and a missing call at the declaration of the function that held it, or at the file's package
// clause where that function is gone; a file that is gone is reported at the package clause of
// api's first file.
package goingauthorrule

import (
	"go/ast"
	"go/token"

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

const (
	// apiPackage is the package of the going routes and the caller rules.
	apiPackage = routes.APIPackage
	// graphstore is the name the files call the store's tests through.
	graphstore = "graphstore"
)

// counted is a file of package api whose calls of graphstore's tests the rule counts.
type counted struct {
	// name is the file's base name, and code what the messages call the code it holds.
	name, code string
	// asks is what the file asks of graphstore, which a package without it leaves unasked.
	asks string
	// copyOfTheRule is the function a copy of the author rule in the file is declared as; "" for
	// none.
	copyOfTheRule string
	tests         []test
}

// test is one of graphstore's tests and the calls a file makes of it: once, from holder, or none,
// since another file asks it.
type test struct {
	name   string
	once   bool
	holder string
	why    string
}

// files are the two files whose calls the rule counts.
var files = []counted{
	{
		name: "going_routes.go", code: "going routes", asks: "graphstore's test of a run's owner (graphstore.NamesCredential)",
		copyOfTheRule: "goingActorNamesSomebody",
		tests: []test{
			{name: "ProvesAuthor", why: "their caller rule, callerAuthor, asks it (callerKind.facts, route_callers.go)"},
			{name: "NamesCredential", once: true, holder: "goingRunIsTheCallers", why: "the run's owner test alone"},
		},
	},
	{
		name: "route_callers.go", code: "caller rules", asks: "graphstore's author rule for callerAuthor (graphstore.ProvesAuthor)",
		tests: []test{
			{name: "ProvesAuthor", once: true, holder: "callerKind.facts", why: "callerAuthor's test alone"},
		},
	},
}

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() != apiPackage {
		return nil, nil
	}
	for _, source := range files {
		file := astread.FileNamed(pass, source.name)
		if file == nil {
			report.Absence(pass, token.NoPos, "package api holds no %s, whose %s ask %s", source.name, source.code, source.asks)
			continue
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
			if function, ok := declaration.(*ast.FuncDecl); ok && source.copyOfTheRule != "" && function.Recv == nil && function.Name.Name == source.copyOfTheRule {
				report.Reportf(pass, function.Pos(), "the %s keep a copy of the author rule (func %s): ask graphstore.NamesCredential for a run's owner and leave the asker to the caller rule callerAuthor, which asks graphstore.ProvesAuthor, so no second copy exists to drift from the store's rule",
					source.code, source.copyOfTheRule)
			}
		}
		for _, test := range source.tests {
			made := calls[test.name]
			switch {
			case !test.once:
				for _, call := range made {
					report.Reportf(pass, call.Pos(), "the %s call graphstore.%s, want no call: %s, and a call here is a second place the rule is asked, where one decides it", source.code, test.name, test.why)
				}
			case len(made) == 0:
				report.Absence(pass, holding(file, test.holder), "the %s call graphstore.%s 0 times, want %s (%s): a route that does not ask it keeps a rule of its own", source.code, test.name, test.why, test.holder)
			default:
				for _, extra := range made[1:] {
					report.Reportf(pass, extra.Pos(), "the %s call graphstore.%s %d times, want %s (%s): a second call is a second place the rule is asked, where one decides it", source.code, test.name, len(made), test.why, test.holder)
				}
			}
		}
	}
	return nil, nil
}

// holding is where a missing call of a test is reported: the declaration of the function that
// held it, holder as astread.FuncName names a function, else the file's package clause.
func holding(file *ast.File, holder string) token.Pos {
	for _, declaration := range file.Decls {
		if function, ok := declaration.(*ast.FuncDecl); ok && astread.FuncName(function) == holder {
			return function.Pos()
		}
	}
	return file.Package
}
