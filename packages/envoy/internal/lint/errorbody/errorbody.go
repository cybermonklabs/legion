// Package errorbody holds Dispatch's refusals to the one writer, apirefusal. In a non-test file of
// a package that writes refusals (internal/dispatch's api, routes, identity, githubapi and docs) it
// reports an apicode.Code or apicode.Condition literal, and an apirefusal.ErrorBody or
// dispatchwire.Problem literal built outside apirefusal's newBody but for an empty one that names
// its type to api's document. Outside apirefusal it also reports a WriteJSON or WriteHeader call
// whose status is a constant of 400 or more, but in routes' writeSignInRefusedPage, which writes
// an HTML page and no JSON refusal; and a map literal with code and error keys passed to a JSON
// write.
//
// A status that is not a constant at the call, such as one computed at run time or held in a
// variable, is not followed.
package errorbody

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

var Analyzer = &analysis.Analyzer{
	Name: "errorbody",
	Doc:  "reports, in a non-test file of a package that writes refusals (internal/dispatch's api, routes, identity, githubapi and docs) or of apirefusal, an apicode.Code or apicode.Condition literal; a refusal body literal (an apirefusal.ErrorBody or a dispatchwire.Problem) outside apirefusal's newBody, other than an empty one that names its type to api's document (a routeAnswer's Body in a declareRow, or the value openAPIEmitter.schema reflects); outside apirefusal, a WriteJSON or WriteHeader call whose status is a constant of 400 or more (but in routes' writeSignInRefusedPage, an HTML page) and a map literal with both code and error keys passed to a JSON write (WriteJSON, Encode, Marshal or MarshalIndent); and an apirefusal newBody that holds another number of refusal body literals than one",
	Run:  run,
}

const (
	refusalPackage = "github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	writer         = "newBody"
	routesPackage  = "github.com/sjawhar/envoy/internal/dispatch/routes"
	htmlRefusal    = "writeSignInRefusedPage"
)

var writingPackages = []string{
	routes.APIPackage,
	routesPackage,
	"github.com/sjawhar/envoy/internal/dispatch/identity",
	"github.com/sjawhar/envoy/internal/dispatch/githubapi",
	"github.com/sjawhar/envoy/internal/dispatch/docs",
	refusalPackage,
}

var bodyTypes = []string{refusalPackage + ".ErrorBody", "github.com/sjawhar/envoy/dispatchwire.Problem"}

var jsonWrites = []string{"WriteJSON", "Encode", "Marshal", "MarshalIndent"}

func run(pass *analysis.Pass) (any, error) {
	if !slices.Contains(writingPackages, pass.Pkg.Path()) {
		return nil, nil
	}
	written := 0
	var writerDeclaration *ast.FuncDecl
	for _, file := range pass.Files {
		if strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			continue
		}
		for _, declaration := range file.Decls {
			inWriter, htmlPage := false, false
			if declared, ok := declaration.(*ast.FuncDecl); ok {
				if declared.Name.Name == writer && pass.Pkg.Path() == refusalPackage {
					inWriter, writerDeclaration = true, declared
				}
				htmlPage = declared.Name.Name == htmlRefusal && declared.Recv == nil && pass.Pkg.Path() == routesPackage
			}
			ast.PreorderStack(declaration, nil, func(node ast.Node, stack []ast.Node) bool {
				if call, ok := node.(*ast.CallExpr); ok && pass.Pkg.Path() != refusalPackage {
					if status, ok := errorStatus(pass, call); ok && !htmlPage {
						report.Reportf(pass, call.Pos(), "a write of the error status %d outside apirefusal: write the refusal through apirefusal.Write, WriteAt or WriteBody, which answer the code by the version of the request's route", status)
					}
					if jsonWrite(call) {
						for _, argument := range call.Args {
							if literal, ok := ast.Unparen(argument).(*ast.CompositeLit); ok && refusalMap(pass, literal) {
								report.Reportf(pass, literal.Pos(), "a refusal map passed to a JSON write: write the refusal through apirefusal.Write, WriteAt or WriteBody, which answer the code by the version of the request's route")
							}
						}
					}
				}
				literal, ok := node.(*ast.CompositeLit)
				if !ok {
					return true
				}
				if kind, ok := literal.Type.(*ast.SelectorExpr); ok {
					if pkg, ok := kind.X.(*ast.Ident); ok && pkg.Name == "apicode" && (kind.Sel.Name == "Code" || kind.Sel.Name == "Condition") {
						report.Reportf(pass, literal.Pos(), "an apicode.%s literal outside package apicode: name a code through its constant, since the writers answer the zero Code 500 INTERNAL", kind.Sel.Name)
					}
				}
				if !refusalBody(pass.TypesInfo.TypeOf(literal)) || schemaMarker(pass, literal, stack) {
					return true
				}
				if inWriter {
					written++
					return true
				}
				report.Reportf(pass, literal.Pos(), "a refusal body built outside apirefusal's %s: write the refusal through apirefusal.Write, WriteAt or WriteBody, which answer the code by the version of the request's route", writer)
				return true
			})
		}
	}
	if pass.Pkg.Path() != refusalPackage || written == 1 {
		return nil, nil
	}
	at := token.NoPos
	if writerDeclaration != nil {
		at = writerDeclaration.Name.Pos()
	}
	report.Absence(pass, at, "%s holds %d ErrorBody literals, want the one it writes: every refusal's body is made there, by the version its route was mounted at", writer, written)
	return nil, nil
}

func refusalBody(typ types.Type) bool {
	named, ok := types.Unalias(typ).(*types.Named)
	if !ok || named.Obj().Pkg() == nil {
		return false
	}
	return slices.Contains(bodyTypes, named.Obj().Pkg().Path()+"."+named.Obj().Name())
}

func errorStatus(pass *analysis.Pass, call *ast.CallExpr) (int64, bool) {
	index := -1
	switch callee := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		if callee.Name == "WriteJSON" {
			index = 1
		}
	case *ast.SelectorExpr:
		switch callee.Sel.Name {
		case "WriteJSON":
			index = 1
		case "WriteHeader":
			index = 0
		}
	}
	if index < 0 || index >= len(call.Args) {
		return 0, false
	}
	value := pass.TypesInfo.Types[call.Args[index]].Value
	if value == nil || value.Kind() != constant.Int {
		return 0, false
	}
	status, exact := constant.Int64Val(value)
	return status, exact && status >= 400
}

func schemaMarker(pass *analysis.Pass, literal *ast.CompositeLit, stack []ast.Node) bool {
	if len(literal.Elts) != 0 || len(stack) == 0 || pass.Pkg.Path() != routes.APIPackage {
		return false
	}
	if call, ok := stack[len(stack)-1].(*ast.CallExpr); ok {
		return emitterSchema(pass, call)
	}
	return routeBodyMarker(pass, literal, stack)
}

func emitterSchema(pass *analysis.Pass, call *ast.CallExpr) bool {
	selector, ok := ast.Unparen(call.Fun).(*ast.SelectorExpr)
	if !ok || selector.Sel.Name != "schema" {
		return false
	}
	selection := pass.TypesInfo.Selections[selector]
	if selection == nil {
		return false
	}
	receiver := selection.Recv()
	if pointer, ok := receiver.(*types.Pointer); ok {
		receiver = pointer.Elem()
	}
	named, ok := types.Unalias(receiver).(*types.Named)
	return ok && named.Obj().Pkg() == pass.Pkg && named.Obj().Name() == "openAPIEmitter"
}

func routeBodyMarker(pass *analysis.Pass, literal *ast.CompositeLit, stack []ast.Node) bool {
	if len(stack) < 2 {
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
	if !ok || typ.Obj().Pkg() != pass.Pkg || typ.Obj().Name() != "routeAnswer" {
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

func jsonWrite(call *ast.CallExpr) bool {
	switch callee := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		return slices.Contains(jsonWrites, callee.Name)
	case *ast.SelectorExpr:
		return slices.Contains(jsonWrites, callee.Sel.Name)
	}
	return false
}

func refusalMap(pass *analysis.Pass, literal *ast.CompositeLit) bool {
	if _, ok := pass.TypesInfo.TypeOf(literal).Underlying().(*types.Map); !ok {
		return false
	}
	var code, message bool
	for _, element := range literal.Elts {
		pair, ok := element.(*ast.KeyValueExpr)
		if !ok {
			continue
		}
		key := pass.TypesInfo.Types[pair.Key].Value
		if key == nil || key.Kind() != constant.String {
			continue
		}
		code = code || constant.StringVal(key) == "code"
		message = message || constant.StringVal(key) == "error"
	}
	return code && message
}
