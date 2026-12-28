package errorbody

import (
	"go/ast"
	"go/token"
	"go/types"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

var Analyzer = &analysis.Analyzer{
	Name: "errorbody",
	Doc:  "reports an apicode.Code or apicode.Condition literal in a non-test file of internal/dispatch/api or internal/dispatch/routes, an errorBody literal there outside api's writeVersionedError, testHookFailure in either package and the empty routeAnswer.Body schema marker of an api declareRow, and an api writeVersionedError that holds another number of errorBody literals than one",
	Run:  run,
}

const (
	apiPackage    = routes.APIPackage
	routesPackage = "github.com/sjawhar/envoy/internal/dispatch/routes"
	// routingPackage declares StatusBody, which api names through its alias routeAnswer.
	routingPackage = "github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	writer         = "writeVersionedError"
	hookWriter     = "testHookFailure"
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
			ast.PreorderStack(declaration, nil, func(node ast.Node, stack []ast.Node) bool {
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
					if function == hookWriter || function == writer && pass.Pkg.Path() == apiPackage {
						if function == writer {
							written++
						}
						break
					}
					if pass.Pkg.Path() == apiPackage && routeBodyMarker(pass, literal, stack) {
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

func routeBodyMarker(pass *analysis.Pass, literal *ast.CompositeLit, stack []ast.Node) bool {
	if len(literal.Elts) != 0 || len(stack) < 2 {
		return false
	}
	field, ok := stack[len(stack)-1].(*ast.KeyValueExpr)
	if !ok || field.Value != literal {
		return false
	}
	key, ok := field.Key.(*ast.Ident)
	if !ok || key.Name != "Body" {
		return false
	}
	answer, ok := stack[len(stack)-2].(*ast.CompositeLit)
	if !ok {
		return false
	}
	typ, ok := types.Unalias(pass.TypesInfo.TypeOf(answer)).(*types.Named)
	if !ok || typ.Obj().Name() != "StatusBody" || typ.Obj().Pkg() != pass.Pkg && typ.Obj().Pkg().Path() != routingPackage {
		return false
	}
	for _, node := range stack[:len(stack)-2] {
		call, ok := node.(*ast.CallExpr)
		if !ok {
			continue
		}
		name, ok := call.Fun.(*ast.Ident)
		if ok && name.Name == "declareRow" && pass.TypesInfo.Uses[name] == pass.Pkg.Scope().Lookup(name.Name) {
			return true
		}
	}
	return false
}
