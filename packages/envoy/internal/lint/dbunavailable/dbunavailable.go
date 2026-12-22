// Package dbunavailable holds the rule that only the store-unavailable layer of the Dispatch
// server's package api makes DATABASE_UNAVAILABLE: no handler or helper of a route writes it or
// returns it as a refusal, since a handler is held to what its row declares and no row declares
// it. A store helper returns errDatabaseUnavailable, writeHandlerError leaves the answer to the
// layer outside the handler (answerStoreMissing), and the non-test files of package api name
// apicode.DatabaseUnavailable in two places alone, each once: writeDatabaseUnavailable, which
// writes every answer of it, and apiRoute.layerRefusalCodes, the list of what a layer may write.
package dbunavailable

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// Analyzer reports each reference a non-test file of package api makes to
// apicode.DatabaseUnavailable outside the two places that may name it.
var Analyzer = &analysis.Analyzer{
	Name: "dbunavailable",
	Doc:  "reports a reference a non-test file of internal/dispatch/api makes to apicode.DatabaseUnavailable outside writeDatabaseUnavailable and apiRoute.layerRefusalCodes, and either of those two that does not name it once",
	Run:  run,
}

const (
	apiPackage     = report.ModulePath + "/internal/dispatch/api"
	apicodePackage = apiPackage + "/apicode"
	codeName       = "DatabaseUnavailable"
)

// places are the functions of package api that name apicode.DatabaseUnavailable, by the name
// astread.FuncName gives each.
var places = []string{"writeDatabaseUnavailable", "apiRoute.layerRefusalCodes"}

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() != apiPackage {
		return nil, nil
	}
	named := map[string]int{}
	declared := map[string]token.Pos{}
	for _, file := range pass.Files {
		if strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			continue
		}
		for _, declaration := range file.Decls {
			function := ""
			if fn, ok := declaration.(*ast.FuncDecl); ok {
				function = astread.FuncName(fn)
				declared[function] = fn.Pos()
			}
			ast.Inspect(declaration, func(node ast.Node) bool {
				ident, ok := node.(*ast.Ident)
				if !ok || !isTheCode(pass.TypesInfo.Uses[ident]) {
					return true
				}
				if slices.Contains(places, function) {
					named[function]++
					return true
				}
				where := function
				if where == "" {
					where = "a declaration outside any function"
				}
				report.Reportf(pass, ident.Pos(), "%s names apicode.DatabaseUnavailable, which only %s name: return errDatabaseUnavailable from a store helper, and leave the answer to the layer (answerStoreMissing)",
					where, strings.Join(places, " and "))
				return true
			})
		}
	}
	for _, function := range places {
		at, ok := declared[function]
		switch {
		case !ok:
			report.Absence(pass, token.NoPos, "%s is no longer declared in package api, and the rule holds it to name apicode.DatabaseUnavailable once: name the function that does in dbunavailable's places", function)
		case named[function] != 1:
			report.Reportf(pass, at, "%s names apicode.DatabaseUnavailable %d times, want once", function, named[function])
		}
	}
	return nil, nil
}

// isTheCode reports whether object is apicode's package-level variable DatabaseUnavailable.
func isTheCode(object types.Object) bool {
	variable, ok := object.(*types.Var)
	return ok && variable.Pkg() != nil && variable.Pkg().Path() == apicodePackage &&
		variable.Name() == codeName && variable.Pkg().Scope().Lookup(codeName) == variable
}
