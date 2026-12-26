package analyzer

import (
	"go/ast"
	"go/token"
	"go/types"
	"path/filepath"

	"golang.org/x/tools/go/analysis"
)

var Analyzer = &analysis.Analyzer{
	Name: "testmainrun",
	Doc:  "reports uses of (*testing.M).Run outside the test deadline adapter",
	Run:  run,
}

func run(pass *analysis.Pass) (any, error) {
	first, last := allowedBody(pass)
	for expr, selection := range pass.TypesInfo.Selections {
		if first.IsValid() && first <= expr.Pos() && expr.End() <= last {
			continue
		}
		obj := selection.Obj()
		if obj.Name() != "Run" || obj.Pkg() == nil || obj.Pkg().Path() != "testing" {
			continue
		}
		method, ok := obj.Type().(*types.Signature)
		if !ok || method.Recv() == nil {
			continue
		}
		pointer, ok := types.Unalias(method.Recv().Type()).(*types.Pointer)
		if !ok {
			continue
		}
		if named, ok := types.Unalias(pointer.Elem()).(*types.Named); ok && named.Obj().Name() == "M" {
			pass.Reportf(expr.Pos(), "use testwait.Run instead of testing.M.Run so the test alarm respects the outer deadline")
		}
	}
	return nil, nil
}

func allowedBody(pass *analysis.Pass) (token.Pos, token.Pos) {
	var fileName, funcName string
	switch pass.Pkg.Path() {
	case "github.com/sjawhar/envoy/testwait":
		fileName, funcName = "run.go", "Run"
	case "github.com/sjawhar/legion/tools/bazelci/cmd/ci-size":
		fileName, funcName = "main_test.go", "TestMain"
	default:
		return token.NoPos, token.NoPos
	}
	for _, file := range pass.Files {
		if filepath.Base(pass.Fset.File(file.Pos()).Name()) != fileName {
			continue
		}
		for _, decl := range file.Decls {
			if f, ok := decl.(*ast.FuncDecl); ok && f.Recv == nil && f.Name.Name == funcName && f.Body != nil {
				return f.Body.Pos(), f.Body.End()
			}
		}
	}
	return token.NoPos, token.NoPos
}
