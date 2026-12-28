package astread

import (
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"iter"
	"path/filepath"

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

type Key struct {
	Name  string
	At    token.Pos
	Value ast.Expr
}

func Keys(pass *analysis.Pass, literal *ast.CompositeLit, census, what string) []Key {
	var keys []Key
	for _, element := range literal.Elts {
		pair, ok := element.(*ast.KeyValueExpr)
		if !ok {
			report.Reportf(pass, element.Pos(), "an entry of %s the rule cannot read as %s", census, what)
			continue
		}
		name, ok := StringValue(pass, pair.Key)
		if !ok {
			report.Reportf(pass, pair.Key.Pos(), "an entry of %s whose key the rule cannot read as a string constant", census)
			continue
		}
		keys = append(keys, Key{Name: name, At: pair.Key.Pos(), Value: pair.Value})
	}
	return keys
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
	if receiver, _, ok := Receiver(fn); ok {
		return receiver + "." + fn.Name.Name
	}
	return fn.Name.Name
}

func Receiver(fn *ast.FuncDecl) (name string, pointer, ok bool) {
	if fn.Recv == nil || len(fn.Recv.List) == 0 {
		return "", false, false
	}
	receiver := fn.Recv.List[0].Type
	for {
		switch x := receiver.(type) {
		case *ast.StarExpr:
			receiver, pointer = x.X, true
		case *ast.ParenExpr:
			receiver = x.X
		case *ast.IndexExpr:
			receiver = x.X
		case *ast.IndexListExpr:
			receiver = x.X
		case *ast.Ident:
			return x.Name, pointer, true
		default:
			return "", false, false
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

func WithoutInstance(expression ast.Expr) ast.Expr {
	expression = ast.Unparen(expression)
	switch generic := expression.(type) {
	case *ast.IndexExpr:
		return ast.Unparen(generic.X)
	case *ast.IndexListExpr:
		return ast.Unparen(generic.X)
	}
	return expression
}

func FileNamed(pass *analysis.Pass, name string) *ast.File {
	var named *ast.File
	for _, file := range pass.Files {
		if filepath.Base(pass.Fset.File(file.Pos()).Name()) == name {
			named = file
		}
	}
	return named
}

func IgnoredFiles(pass *analysis.Pass, mode parser.Mode, what string, reads func(name string) bool) iter.Seq[*ast.File] {
	return func(yield func(*ast.File) bool) {
		for _, name := range pass.IgnoredFiles {
			if !reads(name) {
				continue
			}
			content, err := pass.ReadFile(name)
			if err != nil {
				report.Absence(pass, token.NoPos, "the rule cannot read %s, %s the build leaves out: %v", filepath.Base(name), what, err)
				continue
			}
			file, err := parser.ParseFile(pass.Fset, name, content, mode)
			if err != nil {
				report.Absence(pass, token.NoPos, "the rule cannot parse %s, %s the build leaves out: %v", filepath.Base(name), what, err)
				continue
			}
			if !yield(file) {
				return
			}
		}
	}
}
