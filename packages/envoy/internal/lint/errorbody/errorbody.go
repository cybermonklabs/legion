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

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// Analyzer reports writes that bypass Dispatch's shared refusal writer.
var Analyzer = &analysis.Analyzer{
	Name: "errorbody",
	Doc:  "reports Dispatch JSON refusals built or written outside apirefusal",
	Run:  run,
}

const (
	dispatchPrefix    = report.ModulePath + "/internal/dispatch/"
	apiPackage        = dispatchPrefix + "api"
	apicodePackage    = apiPackage + "/apicode"
	apirefusalPackage = dispatchPrefix + "apirefusal"
)

// ReadsPackage reports whether path is a Dispatch production package.
func ReadsPackage(path string) bool {
	rest, ok := strings.CutPrefix(path, dispatchPrefix)
	if !ok || rest == "" {
		return false
	}
	for part := range strings.SplitSeq(rest, "/") {
		if strings.HasSuffix(part, "test") {
			return false
		}
	}
	return true
}

func run(pass *analysis.Pass) (any, error) {
	pkg := pass.Pkg.Path()
	if !ReadsPackage(pkg) {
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
			if !ok || !calls(pass, call, apirefusalPackage, "WriteBody") || len(call.Args) == 0 {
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
						case path == apicodePackage && pkg != path && (name == "Code" || name == "Condition"):
							report.Reportf(pass, lit.Pos(), "an apicode.%s literal outside apicode: use a declared code or condition", name)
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

// HasRefusalFields reports whether a struct exposes exact code and error JSON tags.
func HasRefusalFields(t types.Type) bool {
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

// IsRefusalMap reports whether a map literal has both code and error keys.
func IsRefusalMap(pass *analysis.Pass, lit *ast.CompositeLit) bool {
	if _, ok := pass.TypesInfo.TypeOf(lit).Underlying().(*types.Map); !ok {
		return false
	}
	var code, message bool
	for _, element := range lit.Elts {
		kv := element.(*ast.KeyValueExpr)
		switch constantString(pass, kv.Key) {
		case "code":
			code = true
		case "error":
			message = true
		}
	}
	return code && message
}

func constantString(pass *analysis.Pass, expr ast.Expr) string {
	v := pass.TypesInfo.Types[expr].Value
	if v == nil || v.Kind() != constant.String {
		return ""
	}
	return constant.StringVal(v)
}

func refusalStatus(pass *analysis.Pass, expr ast.Expr) bool {
	v := pass.TypesInfo.Types[expr].Value
	if v == nil {
		return true
	}
	status, ok := constant.Int64Val(constant.ToInt(v))
	return ok && status >= 400 && status < 600
}
