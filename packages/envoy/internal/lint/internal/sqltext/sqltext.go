package sqltext

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"maps"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"sync"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

var Analyzer = &analysis.Analyzer{
	Name:       "sqltext",
	Doc:        "folds the text of each string expression of a package of the module for the code rules that read SQL; it holds no rule and reports nothing",
	Run:        run,
	FactTypes:  []analysis.Fact{new(varText)},
	ResultType: reflect.TypeFor[*Result](),
}

type varText struct {
	Text string
}

func (*varText) AFact() {}

func (f *varText) String() string { return strconv.Quote(f.Text) }

type Result struct {
	Files   []File
	fold    *folder
	queries func() map[*types.Var]string
}

type File struct {
	Syntax     *ast.File
	Name       string
	Test       bool
	statements func() []Statement
}

func (f File) Statements() []Statement {
	return f.statements()
}

type Statement struct {
	Expr     ast.Expr
	Function string
	Value    string
	Text     string
}

func (r *Result) Text(expression ast.Expr) (text string, ok bool) {
	return r.fold.text(expression)
}

func (r *Result) In(node ast.Node) []Statement {
	return r.fold.statementsIn(node, "", "")
}

// QueryText is Text that also reads an unexported package variable that takes a result of a
// function of its package without parameters, where each return of that function can be read and
// no statement writes the variable again. Text, In and Statements do not read such a variable.
func (r *Result) QueryText(expression ast.Expr) (string, bool) {
	if text, known := r.Text(expression); known {
		return text, true
	}
	name, ok := ast.Unparen(expression).(*ast.Ident)
	if !ok {
		return "", false
	}
	variable, _ := r.fold.pass.TypesInfo.ObjectOf(name).(*types.Var)
	text, known := r.queries()[variable]
	return text, known
}

var whitespace = regexp.MustCompile(`\s+`)

func Collapse(text string) string {
	return whitespace.ReplaceAllString(strings.ToLower(text), " ")
}

func TablePattern(table string) string {
	name := regexp.QuoteMeta(table)
	return `(?:"?public"?\.)?(?:"` + name + `"|` + name + `\b)`
}

type folder struct {
	pass *analysis.Pass
	vars map[*types.Var]string
}

func run(pass *analysis.Pass) (any, error) {
	fold := &folder{pass: pass, vars: map[*types.Var]string{}}
	result := &Result{fold: fold}
	result.queries = sync.OnceValue(result.readQueries)
	if !inModule(pass.Pkg) {
		return result, nil
	}
	for _, file := range pass.Files {
		if name := pass.Fset.File(file.Pos()).Name(); strings.HasSuffix(name, ".go") {
			result.Files = append(result.Files, File{Syntax: file, Name: name, Test: strings.HasSuffix(name, "_test.go")})
		}
	}
	if err := fold.settle(result.Files); err != nil {
		return nil, err
	}
	for object, text := range fold.vars {
		if object.Exported() {
			pass.ExportObjectFact(object, &varText{Text: text})
		}
	}
	for index := range result.Files {
		syntax := result.Files[index].Syntax
		result.Files[index].statements = sync.OnceValue(func() []Statement { return fold.statementsOf(syntax) })
	}
	return result, nil
}

func inModule(pkg *types.Package) bool {
	return pkg != nil && report.InModule(pkg.Path())
}

func (f *folder) settle(files []File) error {
	type declaration struct {
		object *types.Var
		value  ast.Expr
	}
	var declarations []declaration
	for _, file := range files {
		for _, declared := range file.Syntax.Decls {
			general, ok := declared.(*ast.GenDecl)
			if !ok || general.Tok != token.VAR {
				continue
			}
			for _, spec := range general.Specs {
				value, ok := spec.(*ast.ValueSpec)
				if !ok || len(value.Names) != len(value.Values) {
					continue
				}
				for index, name := range value.Names {
					if object, ok := f.pass.TypesInfo.Defs[name].(*types.Var); ok && name.Name != "_" {
						declarations = append(declarations, declaration{object: object, value: value.Values[index]})
					}
				}
			}
		}
	}
	for range len(declarations) + 1 {
		resolved := make(map[*types.Var]string, len(f.vars))
		for _, declared := range declarations {
			if text, ok := f.text(declared.value); ok {
				resolved[declared.object] = text
			}
		}
		if maps.Equal(resolved, f.vars) {
			return nil
		}
		f.vars = resolved
	}
	return fmt.Errorf("sqltext: the package-level variables of %s did not settle in %d rounds", f.pass.Pkg.Path(), len(declarations)+1)
}

func (f *folder) statementsOf(file *ast.File) []Statement {
	var statements []Statement
	locate := func(node ast.Node, function, value string) {
		statements = append(statements, f.statementsIn(node, function, value)...)
	}
	for _, declared := range file.Decls {
		general, ok := declared.(*ast.GenDecl)
		if !ok {
			function := ""
			if fn, ok := declared.(*ast.FuncDecl); ok {
				function = astread.FuncName(fn)
			}
			locate(declared, function, "")
			continue
		}
		for _, spec := range general.Specs {
			values, ok := spec.(*ast.ValueSpec)
			if !ok {
				locate(spec, "", "")
				continue
			}
			names := make([]string, len(values.Names))
			for index, name := range values.Names {
				names[index] = name.Name
				locate(name, "", name.Name)
			}
			every := strings.Join(names, ", ")
			if values.Type != nil {
				locate(values.Type, "", every)
			}
			for index, value := range values.Values {
				if len(values.Values) == len(values.Names) {
					locate(value, "", names[index])
				} else {
					locate(value, "", every)
				}
			}
		}
	}
	return statements
}

func (f *folder) statementsIn(node ast.Node, function, value string) []Statement {
	var statements []Statement
	ast.Inspect(node, func(visited ast.Node) bool {
		expression, ok := visited.(ast.Expr)
		if !ok {
			return true
		}
		text, ok := f.text(expression)
		if !ok {
			return true
		}
		statements = append(statements, Statement{
			Expr:     expression,
			Function: function,
			Value:    value,
			Text:     Collapse(text),
		})
		return false
	})
	return statements
}

func (f *folder) text(expression ast.Expr) (string, bool) {
	switch node := expression.(type) {
	case *ast.BasicLit:
		if node.Kind != token.STRING {
			return "", false
		}
		text, err := strconv.Unquote(node.Value)
		if err != nil {
			return "", false
		}
		return text, true
	case *ast.Ident:
		return f.named(node)
	case *ast.SelectorExpr:
		if _, ok := node.X.(*ast.Ident); !ok {
			return "", false
		}
		return f.named(node.Sel)
	case *ast.BinaryExpr:
		if node.Op != token.ADD {
			return "", false
		}
		left, leftOK := f.text(node.X)
		right, rightOK := f.text(node.Y)
		if !leftOK && !rightOK {
			return "", false
		}
		if !leftOK {
			left = " " + LiteralsWithin(node.X) + " "
		}
		if !rightOK {
			right = " " + LiteralsWithin(node.Y) + " "
		}
		return left + right, true
	}
	return "", false
}

func (f *folder) named(name *ast.Ident) (string, bool) {
	switch object := f.pass.TypesInfo.ObjectOf(name).(type) {
	case *types.Const:
		if !packageLevel(object) || !inModule(object.Pkg()) || object.Val().Kind() != constant.String {
			return "", false
		}
		return constant.StringVal(object.Val()), true
	case *types.Var:
		if !packageLevel(object) {
			return "", false
		}
		if object.Pkg() == f.pass.Pkg {
			text, ok := f.vars[object]
			return text, ok
		}
		var fact varText
		if f.pass.ImportObjectFact(object, &fact) {
			return fact.Text, true
		}
	}
	return "", false
}

func packageLevel(object types.Object) bool {
	return object.Pkg() != nil && object.Parent() == object.Pkg().Scope()
}

func LiteralsWithin(expression ast.Expr) string {
	var parts []string
	ast.Inspect(expression, func(node ast.Node) bool {
		literal, ok := node.(*ast.BasicLit)
		if ok && literal.Kind == token.STRING {
			if text, err := strconv.Unquote(literal.Value); err == nil {
				parts = append(parts, text)
			}
		}
		return true
	})
	return strings.Join(parts, " ")
}

func (r *Result) readQueries() map[*types.Var]string {
	pass := r.fold.pass
	functions := map[*types.Func]*ast.FuncDecl{}
	for _, file := range r.Files {
		for _, declared := range file.Syntax.Decls {
			if fn, ok := declared.(*ast.FuncDecl); ok {
				if object, ok := pass.TypesInfo.Defs[fn.Name].(*types.Func); ok {
					functions[object] = fn
				}
			}
		}
	}
	queries := map[*types.Var]string{}
	for _, file := range r.Files {
		for _, declared := range file.Syntax.Decls {
			general, ok := declared.(*ast.GenDecl)
			if !ok || general.Tok != token.VAR {
				continue
			}
			for _, spec := range general.Specs {
				value, ok := spec.(*ast.ValueSpec)
				if !ok || len(value.Names) < 2 || len(value.Values) != 1 {
					continue
				}
				call, ok := ast.Unparen(value.Values[0]).(*ast.CallExpr)
				if !ok || len(call.Args) != 0 {
					continue
				}
				name, ok := ast.Unparen(call.Fun).(*ast.Ident)
				if !ok {
					continue
				}
				function, ok := pass.TypesInfo.ObjectOf(name).(*types.Func)
				if !ok || function.Signature().Recv() != nil || function.Signature().Params().Len() != 0 {
					continue
				}
				fn := functions[function]
				if fn == nil || fn.Body == nil {
					continue
				}
				for result, name := range value.Names {
					variable, ok := pass.TypesInfo.Defs[name].(*types.Var)
					if !ok || name.Name == "_" || variable.Exported() || result >= function.Signature().Results().Len() {
						continue
					}
					basic, ok := variable.Type().Underlying().(*types.Basic)
					if !ok || basic.Kind() != types.String {
						continue
					}
					if text, known := r.queryResult(fn, result); known {
						queries[variable] = text
					}
				}
			}
		}
	}
	r.forgetWritten(queries)
	return queries
}

func (r *Result) forgetWritten(queries map[*types.Var]string) {
	if len(queries) == 0 {
		return
	}
	forget := func(target ast.Expr) {
		if name, ok := ast.Unparen(target).(*ast.Ident); ok {
			if variable, ok := r.fold.pass.TypesInfo.Uses[name].(*types.Var); ok {
				delete(queries, variable)
			}
		}
	}
	for _, file := range r.Files {
		if file.Test {
			continue
		}
		ast.Inspect(file.Syntax, func(visited ast.Node) bool {
			switch node := visited.(type) {
			case *ast.AssignStmt:
				for _, target := range node.Lhs {
					forget(target)
				}
			case *ast.RangeStmt:
				forget(node.Key)
				forget(node.Value)
			case *ast.UnaryExpr:
				if node.Op == token.AND {
					forget(node.X)
				}
			}
			return true
		})
	}
}

func (r *Result) queryResult(fn *ast.FuncDecl, result int) (string, bool) {
	function := r.fold.pass.TypesInfo.Defs[fn.Name].(*types.Func)
	var texts []string
	known := true
	ast.Inspect(fn.Body, func(visited ast.Node) bool {
		switch node := visited.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			if len(node.Results) != function.Signature().Results().Len() {
				known = false
				return false
			}
			text, read := r.Text(node.Results[result])
			known = known && read
			if text != "" {
				texts = append(texts, text)
			}
			return false
		}
		return true
	})
	return strings.Join(texts, " ; "), known && len(texts) > 0
}
