// Package errorbody holds the rule that no non-test file of the Dispatch server's packages api
// (internal/dispatch/api) and routes (internal/dispatch/routes) makes an apicode.Code or an
// apicode.Condition literal, and none builds an errorBody literal outside api's
// writeVersionedError, the writer writeError and writeErrorAt write through
// (internal/dispatch/api/server.go), and testHookFailure in either package, the test hooks' writer
// (internal/dispatch/api/test_hooks_fanout.go); and that api's writeVersionedError holds exactly
// the one errorBody literal it writes.
//
// A code is named through its constant: the zero apicode.Code is a code the writers answer 500
// INTERNAL. A refusal's body is built by the writer alone, which answers the code with the name
// and the status of the version the request was mounted at. testHookFailure keeps its string codes
// because a notification reaches it with no request. A refusal written with a body of its own
// through WriteJSON, its code named through refusalPair or through the code's own name, and the
// routes package's writeCodeError, which takes its code as a string, make no literal the rule
// reads.
//
// The rule reads each literal by the name its type is written with, `apicode.Code`,
// `apicode.Condition` or `errorBody`, as the parse it replaces read it: a literal whose type is
// left out, such as an element of []apicode.Code{…}, names none. A literal belongs to the function
// declared at the top level of its file whose declaration holds it, its function literals
// included, by the function's own name.
package errorbody

import (
	"go/ast"
	"go/token"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

// Analyzer reports each apicode.Code or apicode.Condition literal of packages api and routes,
// each errorBody literal outside its two writers, and a writeVersionedError that holds another
// number of errorBody literals than one.
var Analyzer = &analysis.Analyzer{
	Name: "errorbody",
	Doc:  "reports an apicode.Code or apicode.Condition literal in a non-test file of internal/dispatch/api or internal/dispatch/routes, an errorBody literal there outside api's writeVersionedError and testHookFailure in either package, and an api writeVersionedError that holds another number of errorBody literals than one",
	Run:  run,
}

const (
	// apiPackage holds the writers; routesPackage is the router beside it.
	apiPackage    = routes.APIPackage
	routesPackage = "github.com/sjawhar/envoy/internal/dispatch/routes"
	// writer is the function that writes every refusal's errorBody, and hookWriter the test hooks'
	// writer, which writes its own.
	writer     = "writeVersionedError"
	hookWriter = "testHookFailure"
)

func run(pass *analysis.Pass) (any, error) {
	if pass.Pkg.Path() != apiPackage && pass.Pkg.Path() != routesPackage {
		return nil, nil
	}
	written := 0
	var writerDeclaration *ast.FuncDecl
	for _, file := range pass.Files {
		if strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			continue
		}
		for _, declaration := range file.Decls {
			function := ""
			if declared, ok := declaration.(*ast.FuncDecl); ok {
				function = declared.Name.Name
				if function == writer && pass.Pkg.Path() == apiPackage {
					writerDeclaration = declared
				}
			}
			ast.Inspect(declaration, func(node ast.Node) bool {
				literal, ok := node.(*ast.CompositeLit)
				if !ok {
					return true
				}
				switch kind := literal.Type.(type) {
				case *ast.SelectorExpr:
					if pkg, ok := kind.X.(*ast.Ident); ok && pkg.Name == "apicode" && (kind.Sel.Name == "Code" || kind.Sel.Name == "Condition") {
						report.Reportf(pass, literal.Pos(), "an apicode.%s literal outside package apicode: name a code through its constant, since the writers answer the zero Code 500 INTERNAL", kind.Sel.Name)
					}
				case *ast.Ident:
					if kind.Name != "errorBody" {
						break
					}
					// writeVersionedError writes errorBody literals in api alone, since api and
					// routes hold one writer of them between them; testHookFailure is exempt in
					// either.
					if function == hookWriter || function == writer && pass.Pkg.Path() == apiPackage {
						if function == writer {
							written++
						}
						break
					}
					report.Reportf(pass, literal.Pos(), "an errorBody literal outside %s: write the refusal through writeError or writeErrorAt, which answer the code by the version of the request's route", writer)
				}
				return true
			})
		}
	}
	if pass.Pkg.Path() != apiPackage || written == 1 {
		return nil, nil
	}
	at := token.NoPos
	if writerDeclaration != nil {
		at = writerDeclaration.Name.Pos()
	}
	report.Absence(pass, at, "%s holds %d errorBody literals, want the one it writes: every refusal's body is written there, by the version its route was mounted at", writer, written)
	return nil, nil
}
