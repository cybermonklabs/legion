package astread

import (
	"go/ast"
	"go/constant"
	"go/token"
	"iter"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

func Vars(files []*ast.File) iter.Seq2[*ast.Ident, ast.Expr] {
	return func(yield func(*ast.Ident, ast.Expr) bool) {
		for _, file := range files {
			for _, declaration := range file.Decls {
				general, ok := declaration.(*ast.GenDecl)
				if !ok || general.Tok != token.VAR {
					continue
				}
				for _, spec := range general.Specs {
					value, ok := spec.(*ast.ValueSpec)
					if !ok || len(value.Names) != len(value.Values) {
						continue
					}
					for index, name := range value.Names {
						if !yield(name, value.Values[index]) {
							return
						}
					}
				}
			}
		}
	}
}

func Value(files []*ast.File, name string) ast.Expr {
	for declared, value := range Vars(files) {
		if declared.Name == name {
			return value
		}
	}
	return nil
}

func Composite(pass *analysis.Pass, value ast.Expr, census, what string) (literal *ast.CompositeLit, ok bool) {
	literal, ok = value.(*ast.CompositeLit)
	if !ok {
		report.Reportf(pass, value.Pos(), "%s is no composite literal, so the rule cannot read %s", census, what)
	}
	return literal, ok
}

func StringValue(pass *analysis.Pass, expression ast.Expr) (string, bool) {
	value := pass.TypesInfo.Types[expression].Value
	if value == nil || value.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(value), true
}

func DeclarationOf(file *ast.File, function string) token.Pos {
	if file == nil {
		return token.NoPos
	}
	for _, declared := range file.Decls {
		if fn, ok := declared.(*ast.FuncDecl); ok && fn.Name.Name == function {
			return fn.Pos()
		}
	}
	return file.Package
}

func FuncName(fn *ast.FuncDecl) string {
	if name, ok := receiver(fn); ok {
		return name + "." + fn.Name.Name
	}
	return fn.Name.Name
}

func receiver(fn *ast.FuncDecl) (name string, ok bool) {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return "", false
	}
	receiver := fn.Recv.List[0].Type
	for {
		switch x := receiver.(type) {
		case *ast.StarExpr:
			receiver = x.X
		case *ast.ParenExpr:
			receiver = x.X
		case *ast.IndexExpr:
			receiver = x.X
		case *ast.IndexListExpr:
			receiver = x.X
		case *ast.Ident:
			return x.Name, true
		default:
			return "", false
		}
	}
}

func CalledName(fun ast.Expr) string {
	switch fun := fun.(type) {
	case *ast.Ident:
		return fun.Name
	case *ast.SelectorExpr:
		return fun.Sel.Name
	}
	return ""
}
