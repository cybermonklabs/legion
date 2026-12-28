// Package errorbody holds Dispatch's refusals to the one writer, apirefusal. In a non-test file of
// a package that writes refusals (internal/dispatch's api, routes, identity, githubapi and docs)
// or of apirefusal, it reports an apicode.Code or apicode.Condition literal, and an
// apirefusal.ErrorBody or dispatchwire.Problem literal built outside apirefusal's newBody but for
// an empty one that names its type to api's document, as a routeAnswer's Body in a declareRow; in
// apirefusal it reports a newBody that holds another number of those literals than one. Outside
// apirefusal it also reports a WriteJSON or WriteHeader call whose status is a constant of 400 or
// more, but in routes' writeSignInRefusedPage, which writes an HTML page and no JSON refusal; and a
// map literal with code and error keys passed to a JSON write (WriteJSON, Encode, Marshal or
// MarshalIndent).
//
// It knows each of those four types by its package path and name, so it sees a literal through an
// import alias, a dot import, a type alias, and a pointer element whose literal leaves out its
// type. It reads a call's status at each parameter whose type is an integer, a defined integer type
// too, so it finds the status at any position, through a method call, a method expression or an
// instantiated generic function.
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

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

var Analyzer = &analysis.Analyzer{
	Name: "errorbody",
	Doc:  "holds Dispatch's refusals to the one writer, apirefusal: it reports a refusal code, body or error status that a package writing refusals makes or writes outside it",
	Run:  run,
}

const (
	refusalPackage = "github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	codePackage    = "github.com/sjawhar/envoy/internal/dispatch/api/apicode"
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

var codeTypes = []string{codePackage + ".Code", codePackage + ".Condition"}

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
					name := calleeName(call)
					if status, ok := errorStatus(pass, name, call); ok && !htmlPage {
						report.Reportf(pass, call.Pos(), "a write of the error status %d outside apirefusal: write the refusal through apirefusal.Write, WriteAt or WriteBody, which answer the code by the version of the request's route", status)
					}
					if slices.Contains(jsonWrites, name) {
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
				qualified := typeName(pass.TypesInfo.TypeOf(literal))
				if slices.Contains(codeTypes, qualified) {
					report.Reportf(pass, literal.Pos(), "an apicode.%s literal outside package apicode: name a code through its constant, since the writers answer the zero Code 500 INTERNAL", strings.TrimPrefix(qualified, codePackage+"."))
				}
				if !slices.Contains(bodyTypes, qualified) || schemaMarker(pass, literal, stack) {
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

func typeName(typ types.Type) string {
	if typ == nil {
		return ""
	}
	if pointer, ok := typ.Underlying().(*types.Pointer); ok {
		typ = pointer.Elem()
	}
	named, ok := types.Unalias(typ).(*types.Named)
	if !ok || named.Obj().Pkg() == nil {
		return ""
	}
	return named.Obj().Pkg().Path() + "." + named.Obj().Name()
}

func calleeName(call *ast.CallExpr) string {
	return astread.CalledName(astread.WithoutInstance(call.Fun))
}

func errorStatus(pass *analysis.Pass, name string, call *ast.CallExpr) (int64, bool) {
	if name != "WriteJSON" && name != "WriteHeader" {
		return 0, false
	}
	callee := pass.TypesInfo.TypeOf(call.Fun)
	if callee == nil {
		return 0, false
	}
	signature, ok := callee.Underlying().(*types.Signature)
	if !ok {
		return 0, false
	}
	first := 0
	if selector, ok := astread.WithoutInstance(call.Fun).(*ast.SelectorExpr); ok {
		if selection := pass.TypesInfo.Selections[selector]; selection != nil && selection.Kind() == types.MethodExpr {
			first = 1
		}
	}
	for index := first; index < min(signature.Params().Len(), len(call.Args)); index++ {
		basic, ok := signature.Params().At(index).Type().Underlying().(*types.Basic)
		if !ok || basic.Info()&types.IsInteger == 0 {
			continue
		}
		value := pass.TypesInfo.Types[call.Args[index]].Value
		if value == nil || value.Kind() != constant.Int {
			continue
		}
		if status, exact := constant.Int64Val(value); exact && status >= 400 {
			return status, true
		}
	}
	return 0, false
}

func schemaMarker(pass *analysis.Pass, literal *ast.CompositeLit, stack []ast.Node) bool {
	if len(literal.Elts) != 0 || len(stack) < 2 || pass.Pkg.Path() != routes.APIPackage {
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
	if typeName(pass.TypesInfo.TypeOf(answer)) != pass.Pkg.Path()+".routeAnswer" {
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
