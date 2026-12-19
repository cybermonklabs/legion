// Package astread reads what more than one code-rule analyzer reads of a package's syntax: a
// package-level variable's value (a census a test file declares), a census's composite literal and
// the string constants it holds, the declaration a stale census entry is reported at, the name a
// declared function or method goes by and the name a call is written by, a file by its base name,
// the files of a package the build leaves out, and the rule a capability judge names at call time
// without running it. A census written in a form a rule cannot read is reported where it is,
// through package report.
package astread

import (
	"go/ast"
	"go/constant"
	"go/parser"
	"go/token"
	"go/types"
	"iter"
	"path/filepath"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// AtCallRule is the rule argument of call where call is a call of a function of the module named
// ruleAtCallOf (package api's) and that argument names a function in place (a function, a method
// value or a method expression), and nil for any other call: a capability judge names there the
// rule a step meets at call time, such as a writer of the store whose own write refuses, and never
// runs it, so a rule about what a function runs reads no call or write in that argument.
func AtCallRule(info *types.Info, call *ast.CallExpr) ast.Expr {
	var name *ast.Ident
	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.Ident:
		name = fun
	case *ast.SelectorExpr:
		name = fun.Sel
	}
	if name == nil || len(call.Args) != 3 {
		return nil
	}
	fn, ok := info.Uses[name].(*types.Func)
	if !ok || fn.Pkg() == nil || !report.InModule(fn.Pkg().Path()) || fn.Name() != "ruleAtCallOf" {
		return nil
	}
	rule := ast.Unparen(call.Args[2])
	var named *ast.Ident
	switch value := rule.(type) {
	case *ast.Ident:
		named = value
	case *ast.SelectorExpr:
		named = value.Sel
	}
	if named == nil {
		return nil
	}
	if _, isFunc := info.Uses[named].(*types.Func); !isFunc {
		return nil
	}
	return call.Args[2]
}

// Vars is each name a top-level var declaration of files declares one name to one value, with
// that value, in the order of the files and of their declarations.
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

// Value is the value of the package-level variable name that one of files declares one name to
// one value, or nil.
func Value(files []*ast.File, name string) ast.Expr {
	for declared, value := range Vars(files) {
		if declared.Name == name {
			return value
		}
	}
	return nil
}

// Composite is value, a census's value, as a composite literal. Where it is none, ok is false
// and the rule reports at value that it cannot read what the census holds: "<census> is no
// composite literal, so the rule cannot read <what>".
func Composite(pass *analysis.Pass, value ast.Expr, census, what string) (literal *ast.CompositeLit, ok bool) {
	literal, ok = value.(*ast.CompositeLit)
	if !ok {
		report.Reportf(pass, value.Pos(), "%s is no composite literal, so the rule cannot read %s", census, what)
	}
	return literal, ok
}

// StringValue is the value of expression where it is a string constant.
func StringValue(pass *analysis.Pass, expression ast.Expr) (string, bool) {
	value := pass.TypesInfo.Types[expression].Value
	if value == nil || value.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(value), true
}

// Key is one entry of a census that is a map literal keyed by string constants: its key's value,
// where the key is written, and the value it maps to.
type Key struct {
	Name  string
	At    token.Pos
	Value ast.Expr
}

// Keys is each entry of literal, a census that is a map literal keyed by string constants, in its
// order. An element that is no key-value pair is reported at it as an entry the rule cannot read
// as what, and a key that is no string constant at the key; neither is in the answer.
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

// DeclarationOf is where a census entry that names function, a function or a method declared in
// file, is reported once the rule no longer sees it: the function's declaration, else file's
// package clause where file declares no function of that name, else nowhere (token.NoPos) for a
// nil file, one gone from its package.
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

// FuncName is the name a declared function goes by in its package, as every rule names one: its
// own name, or "Recv.Name" for a method, Recv its receiver's base type (Receiver).
func FuncName(fn *ast.FuncDecl) string {
	if receiver, _, ok := Receiver(fn); ok {
		return receiver + "." + fn.Name.Name
	}
	return fn.Name.Name
}

// Receiver is the base type of a method's receiver, by its name, with each parenthesis, the
// pointer and the type parameters around it taken off (*T, (T), T[P] and (*T[P, Q]) are all T),
// and whether the receiver is a pointer to it. ok is false for a function, and for a receiver of
// any other form, which no package that type-checks declares.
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

// CalledName is the name a call's function fun is written by: an identifier, or a selector's last
// name; empty for a function of any other shape.
func CalledName(fun ast.Expr) string {
	switch fun := fun.(type) {
	case *ast.Ident:
		return fun.Name
	case *ast.SelectorExpr:
		return fun.Sel.Name
	}
	return ""
}

// FileNamed is the file of the pass whose base name is name, or nil.
func FileNamed(pass *analysis.Pass, name string) *ast.File {
	var named *ast.File
	for _, file := range pass.Files {
		if filepath.Base(pass.Fset.File(file.Pos()).Name()) == name {
			named = file
		}
	}
	return named
}

// IgnoredFiles is each file of pass.IgnoredFiles, the files of the package that its build
// constraints leave out, whose name reads keeps, parsed into pass.Fset with mode, in their order.
// A file that cannot be read or parsed is reported at the package clause of the pass's first file
// as what (such as "a file") the build leaves out, and the walk goes on to the next.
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
