package keyedwrite

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"reflect"
	"slices"
	"strings"

	"golang.org/x/tools/go/analysis"

	"github.com/sjawhar/envoy/internal/lint/internal/program"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/sqltext"
)

const expressionLimit = 256

const expressionTextLimit = 1 << 20

var expressionAnalyzer = &analysis.Analyzer{
	Name:       "keyedwriteexpressions",
	Doc:        "resolves finite SQL arguments at the program summary's statement boundaries",
	Requires:   []*analysis.Analyzer{program.Analyzer},
	FactTypes:  []analysis.Fact{new(expressionSummary)},
	ResultType: reflect.TypeFor[*expressionSummary](),
	Run:        func(pass *analysis.Pass) (any, error) { return readExpressions(pass), nil },
}

type expressionSummary struct {
	Packages []expressionPackage
}

func (*expressionSummary) AFact() {}

type expressionPackage struct {
	Path string
	Args []closedArgument
}

type closedArgument struct {
	Site  report.Site
	Index int
	Text  string
	Known bool
}

type stringSource struct {
	expression ast.Expr
	result     int
}

type variableSources struct {
	values  []stringSource
	unknown bool
	zero    bool
}

type expressionReader struct {
	pass      *analysis.Pass
	variables map[*types.Var]*variableSources
	functions map[*types.Func]*ast.FuncDecl
	assigned  map[*types.Var]bool
	reading   map[*types.Var]bool
	calling   map[*types.Func]bool
	steps     int
}

func readExpressions(pass *analysis.Pass) *expressionSummary {
	summary := &expressionSummary{}
	if !report.InModule(pass.Pkg.Path()) {
		return summary
	}
	seen := map[string]bool{}
	for _, imported := range pass.Pkg.Imports() {
		var carried expressionSummary
		if pass.ImportPackageFact(imported, &carried) {
			for _, pkg := range carried.Packages {
				if !seen[pkg.Path] {
					seen[pkg.Path] = true
					summary.Packages = append(summary.Packages, pkg)
				}
			}
		}
	}
	r := &expressionReader{
		pass:      pass,
		variables: map[*types.Var]*variableSources{},
		functions: map[*types.Func]*ast.FuncDecl{},
		assigned:  map[*types.Var]bool{},
		reading:   map[*types.Var]bool{},
		calling:   map[*types.Func]bool{},
	}
	var files []*ast.File
	for _, file := range pass.Files {
		if strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			continue
		}
		files = append(files, file)
		for _, declaration := range file.Decls {
			if fn, ok := declaration.(*ast.FuncDecl); ok && fn.Body != nil {
				if object, ok := pass.TypesInfo.Defs[fn.Name].(*types.Func); ok {
					r.functions[object.Origin()] = fn
				}
			}
		}
		r.collect(file)
	}
	own := expressionPackage{Path: pass.Pkg.Path()}
	arguments := expressionSites(pass)
	for _, file := range files {
		for _, declaration := range file.Decls {
			ast.Inspect(declaration, func(node ast.Node) bool {
				call, ok := node.(*ast.CallExpr)
				if !ok {
					return true
				}
				site, ok := report.SiteOf(pass, call.Pos())
				if !ok {
					return true
				}
				if len(arguments[site]) == 0 {
					return true
				}
				for index, argument := range call.Args {
					if !slices.Contains(arguments[site], index) {
						continue
					}
					if typ := pass.TypesInfo.TypeOf(argument); typ == nil || !isStringType(typ) {
						continue
					}
					r.steps = 0
					values, known := r.text(stringSource{expression: argument}, nil)
					text := strings.Join(values, ";\n")
					if known {
						for _, value := range values {
							if folded := sqltext.Collapse(value); Writes(folded) {
								text = value
								break
							}
						}
					}
					own.Args = append(own.Args, closedArgument{Site: site, Index: index, Text: sqltext.Collapse(text), Known: known})
				}
				return true
			})
		}
	}
	summary.Packages = append(summary.Packages, own)
	pass.ExportPackageFact(summary)
	return summary
}

func expressionSites(pass *analysis.Pass) map[report.Site][]int {
	arguments := map[report.Site][]int{}
	add := func(pkg *program.Package, at program.Pos, index int) {
		site := pkg.Site(at)
		if !slices.Contains(arguments[site], index) {
			arguments[site] = append(arguments[site], index)
		}
	}
	result := pass.ResultOf[program.Analyzer].(*program.Result)
	for _, pkg := range result.Summary.Packages {
		if pkg.Path != pass.Pkg.Path() {
			continue
		}
		for _, fn := range pkg.Functions {
			for _, statement := range fn.Pools {
				if statement.SQL != nil && !statement.SQL.Known && statement.SQL.Param < 0 {
					add(pkg, statement.At, 1)
				}
			}
			for _, statement := range fn.Interfaces {
				if !statement.SQL.Known && statement.SQL.Param < 0 {
					add(pkg, statement.At, 1)
				}
			}
			for _, call := range fn.Calls {
				for _, argument := range call.Args {
					if !argument.Known && argument.Param < 0 {
						add(pkg, call.At, argument.Index)
					}
				}
			}
		}
	}
	return arguments
}

func isStringType(typ types.Type) bool {
	basic, ok := typ.Underlying().(*types.Basic)
	return ok && basic.Info()&types.IsString != 0
}

func (r *expressionReader) variable(expression ast.Expr) *types.Var {
	if expression == nil {
		return nil
	}
	name, ok := ast.Unparen(expression).(*ast.Ident)
	if !ok {
		return nil
	}
	variable, _ := r.pass.TypesInfo.ObjectOf(name).(*types.Var)
	return variable
}

func (r *expressionReader) collect(file *ast.File) {
	add := func(target ast.Expr, source stringSource, unknown bool) {
		variable := r.variable(target)
		if variable == nil || variable.IsField() {
			return
		}
		if r.variables[variable] == nil {
			r.variables[variable] = &variableSources{}
		}
		held := r.variables[variable]
		held.unknown = held.unknown || unknown
		if source.expression != nil {
			held.values = append(held.values, source)
		}
		if source.expression == nil && !unknown {
			held.zero = true
		}
	}
	ast.Inspect(file, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.AssignStmt:
			for index, target := range node.Lhs {
				name, _ := ast.Unparen(target).(*ast.Ident)
				if variable := r.variable(target); variable != nil && r.pass.TypesInfo.Defs[name] == nil {
					r.assigned[variable] = true
				}
				switch {
				case node.Tok != token.DEFINE && node.Tok != token.ASSIGN:
					add(target, stringSource{}, true)
				case len(node.Lhs) == len(node.Rhs):
					add(target, stringSource{expression: node.Rhs[index]}, false)
				case len(node.Rhs) == 1:
					add(target, stringSource{expression: node.Rhs[0], result: index}, false)
				default:
					add(target, stringSource{}, true)
				}
			}
		case *ast.ValueSpec:
			for index, name := range node.Names {
				switch {
				case len(node.Values) == len(node.Names):
					add(name, stringSource{expression: node.Values[index]}, false)
				case len(node.Values) == 1:
					add(name, stringSource{expression: node.Values[0], result: index}, false)
				case len(node.Values) == 0:
					add(name, stringSource{}, false)
				default:
					add(name, stringSource{}, true)
				}
			}
		case *ast.RangeStmt:
			for _, target := range []ast.Expr{node.Key, node.Value} {
				add(target, stringSource{}, true)
				if variable := r.variable(target); variable != nil {
					r.assigned[variable] = true
				}
			}
		case *ast.UnaryExpr:
			if node.Op == token.AND {
				add(node.X, stringSource{}, true)
				if variable := r.variable(node.X); variable != nil {
					r.assigned[variable] = true
				}
			}
		}
		return true
	})
}

func (r *expressionReader) text(source stringSource, parameters map[*types.Var][]string) ([]string, bool) {
	r.steps++
	if r.steps > expressionLimit || source.expression == nil {
		return nil, false
	}
	expression := ast.Unparen(source.expression)
	if source.result == 0 {
		if value := r.pass.TypesInfo.Types[expression].Value; value != nil && value.Kind() == constant.String {
			return []string{constant.StringVal(value)}, true
		}
	}
	switch node := expression.(type) {
	case *ast.Ident:
		variable, ok := r.pass.TypesInfo.ObjectOf(node).(*types.Var)
		if !ok || variable.IsField() || r.reading[variable] {
			return nil, false
		}
		if _, plain := variable.Type().(*types.Basic); !plain {
			return nil, false
		}
		if values, ok := parameters[variable]; ok && !r.assigned[variable] {
			return values, true
		}
		held := r.variables[variable]
		if held == nil || held.unknown || variable.Kind() == types.ParamVar || variable.Kind() == types.RecvVar || variable.Kind() == types.ResultVar {
			return nil, false
		}
		if variable.Parent() == r.pass.Pkg.Scope() {
			return nil, false
		}
		r.reading[variable] = true
		defer delete(r.reading, variable)
		var values []string
		if held.zero {
			values = append(values, "")
		}
		for _, value := range held.values {
			more, ok := r.text(value, parameters)
			if !ok {
				return nil, false
			}
			values = append(values, more...)
			if len(values) > expressionLimit {
				return nil, false
			}
		}
		return distinctTexts(values)
	case *ast.BinaryExpr:
		if node.Op != token.ADD {
			return nil, false
		}
		left, leftOK := r.text(stringSource{expression: node.X}, parameters)
		right, rightOK := r.text(stringSource{expression: node.Y}, parameters)
		if !leftOK || !rightOK || len(left)*len(right) > expressionLimit {
			return nil, false
		}
		var values []string
		for _, a := range left {
			for _, b := range right {
				if len(a)+len(b) > expressionTextLimit {
					return nil, false
				}
				values = append(values, a+b)
			}
		}
		return distinctTexts(values)
	case *ast.CallExpr:
		function, ok := node.Fun.(*ast.Ident)
		if !ok {
			return nil, false
		}
		object, ok := r.pass.TypesInfo.Uses[function].(*types.Func)
		if !ok {
			return nil, false
		}
		object = object.Origin()
		declaration := r.functions[object]
		if declaration == nil || r.calling[object] || object.Signature().Variadic() {
			return nil, false
		}
		r.calling[object] = true
		defer delete(r.calling, object)
		bound := make(map[*types.Var][]string, len(parameters)+len(node.Args))
		for parameter, values := range parameters {
			bound[parameter] = values
		}
		signature := object.Signature()
		if signature.Params().Len() != len(node.Args) {
			return nil, false
		}
		if source.result >= signature.Results().Len() {
			return nil, false
		}
		result := signature.Results().At(source.result)
		if held := r.variables[result]; held != nil && (held.unknown || len(held.values) > 0) {
			return nil, false
		}
		for index, argument := range node.Args {
			parameter := signature.Params().At(index)
			if !isStringType(parameter.Type()) {
				continue
			}
			values, ok := r.text(stringSource{expression: argument}, parameters)
			if !ok {
				return nil, false
			}
			bound[parameter] = values
		}
		var values []string
		known := true
		ast.Inspect(declaration.Body, func(node ast.Node) bool {
			if _, ok := node.(*ast.FuncLit); ok {
				return false
			}
			returned, ok := node.(*ast.ReturnStmt)
			if !ok {
				return true
			}
			if source.result >= len(returned.Results) {
				known = false
				return false
			}
			more, ok := r.text(stringSource{expression: returned.Results[source.result]}, bound)
			known = known && ok
			values = append(values, more...)
			return false
		})
		if !known || len(values) == 0 {
			return nil, false
		}
		return distinctTexts(values)
	}
	return nil, false
}

func distinctTexts(values []string) ([]string, bool) {
	slices.Sort(values)
	values = slices.Compact(values)
	length := 0
	for _, value := range values {
		length += len(value)
	}
	return values, len(values) <= expressionLimit && length <= expressionTextLimit
}

func (s *expressionSummary) argument(pkg *program.Package, at program.Pos, index int) (string, bool) {
	site := pkg.Site(at)
	for _, held := range s.Packages {
		if held.Path != pkg.Path {
			continue
		}
		text, found := "", false
		for _, argument := range held.Args {
			if argument.Site == site && argument.Index == index {
				if !argument.Known || found && text != argument.Text {
					return "", false
				}
				text, found = argument.Text, true
			}
		}
		return text, found
	}
	return "", false
}
