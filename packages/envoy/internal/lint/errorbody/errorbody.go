// Package errorbody keeps Dispatch's HTTP refusals in apirefusal. It checks
// writes, not uses of a response type for decoding.
package errorbody

import (
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"reflect"
	"strings"

	"golang.org/x/tools/go/analysis"
	"golang.org/x/tools/go/types/typeutil"

	"github.com/sjawhar/envoy/internal/lint/internal/astread"
	"github.com/sjawhar/envoy/internal/lint/internal/report"
	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

// Analyzer reports writes that bypass Dispatch's shared refusal writer.
var Analyzer = &analysis.Analyzer{
	Name: "errorbody",
	Doc:  "reports Dispatch JSON refusals built or written outside apirefusal",
	Run:  run,
}

const (
	apiPackage        = routes.APIPackage
	apicodePackage    = apiPackage + "/apicode"
	apirefusalPackage = report.DispatchPrefix + "apirefusal"
	githubapiPackage  = report.DispatchPrefix + "githubapi"
)

func run(pass *analysis.Pass) (any, error) {
	pkg := pass.Pkg.Path()
	if !report.DispatchProduction(pkg) {
		return nil, nil
	}
	var files []*ast.File
	builders := make(map[types.Object]bool)
	inline := make(map[*ast.FuncLit]bool)
	for _, file := range pass.Files {
		if strings.HasSuffix(pass.Fset.File(file.Pos()).Name(), "_test.go") {
			continue
		}
		files = append(files, file)
		ast.Inspect(file, func(node ast.Node) bool {
			call, ok := node.(*ast.CallExpr)
			if !ok || !calls(pass, call, apirefusalPackage, "WriteBody") && !calls(pass, call, apiPackage, "writeBody") || len(call.Args) == 0 {
				return true
			}
			switch build := ast.Unparen(call.Args[len(call.Args)-1]).(type) {
			case *ast.FuncLit:
				inline[build] = true
			case *ast.Ident:
				builders[pass.TypesInfo.Uses[build]] = true
			case *ast.SelectorExpr:
				builders[pass.TypesInfo.Uses[build.Sel]] = true
			}
			return true
		})
	}
	var bodyLiterals int
	for _, file := range files {
		for _, decl := range file.Decls {
			f, _ := decl.(*ast.FuncDecl)
			ast.Inspect(decl, func(node ast.Node) bool {
				if lit, ok := node.(*ast.CompositeLit); ok {
					named, _ := types.Unalias(pass.TypesInfo.TypeOf(lit)).(*types.Named)
					if named != nil {
						obj := named.Obj()
						path, name := obj.Pkg().Path(), obj.Name()
						switch {
						// No Code literal is judged: outside apicode the only one that compiles is the
						// zero code, which names no code.
						case path == apicodePackage && pkg != path && name == "Condition":
							report.Reportf(pass, lit.Pos(), "an apicode.Condition literal outside apicode: use a declared condition")
						case path == apirefusalPackage && name == "ErrorBody", name == "errorBody":
							if pkg == apirefusalPackage {
								bodyLiterals++
							} else {
								report.Reportf(pass, lit.Pos(), "an ErrorBody literal outside apirefusal: use the shared refusal writer")
							}
						}
					}
				}
				return true
			})
			if f != nil && f.Body != nil {
				checkWrites(pass, f.Body, f, builders[pass.TypesInfo.Defs[f.Name]], inline)
			} else {
				checkWrites(pass, decl, nil, false, inline)
			}
		}
	}
	if pkg == apirefusalPackage && bodyLiterals != 1 && len(files) != 0 {
		report.Absence(pass, token.NoPos, "apirefusal holds %d ErrorBody literals, want exactly one", bodyLiterals)
	}
	return nil, nil
}

func calls(pass *analysis.Pass, call *ast.CallExpr, path, name string) bool {
	f := typeutil.Callee(pass.TypesInfo, call)
	return f != nil && f.Pkg() != nil && f.Pkg().Path() == path && f.Name() == name
}

// hasRefusalFields reports whether a struct exposes exact code and error JSON tags.
func hasRefusalFields(t types.Type) bool {
	if t == nil {
		return false
	}
	t = types.Unalias(t)
	for {
		p, ok := t.Underlying().(*types.Pointer)
		if !ok {
			break
		}
		t = p.Elem()
	}
	fields, ok := t.Underlying().(*types.Struct)
	if !ok {
		return false
	}
	var code, message bool
	for i := range fields.NumFields() {
		if !fields.Field(i).Exported() {
			continue
		}
		name, _, _ := strings.Cut(reflect.StructTag(fields.Tag(i)).Get("json"), ",")
		code = code || name == "code"
		message = message || name == "error"
	}
	return code && message
}

// isRefusalMap reports whether a map literal has both code and error keys.
func isRefusalMap(pass *analysis.Pass, lit *ast.CompositeLit) bool {
	if _, ok := pass.TypesInfo.TypeOf(lit).Underlying().(*types.Map); !ok {
		return false
	}
	var code, message bool
	for _, element := range lit.Elts {
		kv := element.(*ast.KeyValueExpr)
		key, _ := astread.StringValue(pass, kv.Key)
		switch key {
		case "code":
			code = true
		case "error":
			message = true
		}
	}
	return code && message
}

// refusalStatus reports whether expr, a status, can be a refusal's: a constant 4xx or 5xx, or a
// value read at run time that is not always a 2xx (successOnly).
func refusalStatus(pass *analysis.Pass, expr ast.Expr) bool {
	v := pass.TypesInfo.Types[expr].Value
	if v == nil {
		return !successOnly(pass, expr)
	}
	status, ok := constant.Int64Val(constant.ToInt(v))
	return ok && status >= 400 && status < 600
}

// successOnly reports whether expr is a local variable each value of which is a constant 2xx, as
// a write that answers 201 or 200 chooses its status: one declared with such a value, of a basic
// type, so no method takes its address, assigned nothing but such values, and whose address is
// never taken, so nothing else can write it.
func successOnly(pass *analysis.Pass, expr ast.Expr) bool {
	id, ok := ast.Unparen(expr).(*ast.Ident)
	if !ok {
		return false
	}
	v, ok := pass.TypesInfo.Uses[id].(*types.Var)
	if !ok || v.IsField() || v.Pkg() == nil || v.Parent() == nil || v.Parent() == v.Pkg().Scope() {
		return false
	}
	if _, basic := types.Unalias(v.Type()).(*types.Basic); !basic {
		return false
	}
	var scope ast.Node
	for _, file := range pass.Files {
		for _, decl := range file.Decls {
			if decl.Pos() <= v.Pos() && v.Pos() < decl.End() {
				scope = decl
			}
		}
	}
	if scope == nil {
		return false
	}
	success := func(value ast.Expr) bool {
		c := pass.TypesInfo.Types[value].Value
		if c == nil {
			return false
		}
		status, ok := constant.Int64Val(constant.ToInt(c))
		return ok && status >= 200 && status < 300
	}
	names := func(e ast.Expr) bool {
		id, ok := ast.Unparen(e).(*ast.Ident)
		return ok && pass.TypesInfo.ObjectOf(id) == v
	}
	declared, only := false, true
	ast.Inspect(scope, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.ValueSpec:
			for i, name := range node.Names {
				if pass.TypesInfo.Defs[name] == v {
					declared = true
					only = only && len(node.Values) == len(node.Names) && success(node.Values[i])
				}
			}
		case *ast.AssignStmt:
			for i, lhs := range node.Lhs {
				if !names(lhs) {
					continue
				}
				if id, ok := lhs.(*ast.Ident); ok && node.Tok == token.DEFINE && pass.TypesInfo.Defs[id] == v {
					declared = true
				}
				only = only && (node.Tok == token.ASSIGN || node.Tok == token.DEFINE) && len(node.Lhs) == len(node.Rhs) && success(node.Rhs[i])
			}
		case *ast.IncDecStmt:
			only = only && !names(node.X)
		case *ast.UnaryExpr:
			only = only && !(node.Op == token.AND && names(node.X))
		case *ast.RangeStmt:
			only = only && (node.Key == nil || !names(node.Key)) && (node.Value == nil || !names(node.Value))
		}
		return only
	})
	return declared && only
}
