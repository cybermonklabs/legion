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
)

// Analyzer reports writes that bypass Dispatch's shared refusal writer.
var Analyzer = &analysis.Analyzer{
	Name: "errorbody",
	Doc:  "reports Dispatch JSON refusals built or written outside apirefusal",
	Run:  run,
}

const githubapiPackage = report.DispatchPrefix + "githubapi"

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
			if !ok || !calls(pass, call, report.APIRefusalPackage, "WriteBody") && !calls(pass, call, report.APIPackage, "writeBody") || len(call.Args) == 0 {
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
	proof := newStatuses(pass)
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
						case path == report.APICodePackage && pkg != path && name == "Condition":
							report.Reportf(pass, lit.Pos(), "an apicode.Condition literal outside apicode: use a declared condition")
						case path == report.APIRefusalPackage && name == "ErrorBody", name == "errorBody":
							if pkg == report.APIRefusalPackage {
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
				checkWrites(pass, proof, f.Body, f, builders[pass.TypesInfo.Defs[f.Name]], inline)
			} else {
				checkWrites(pass, proof, decl, nil, false, inline)
			}
		}
	}
	if pkg == report.APIRefusalPackage && bodyLiterals != 1 && len(files) != 0 {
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

// statuses judges the statuses of a pass's writes. A write's status is a success's where it is a
// constant 2xx whatever the run, as a write that answers 201 or 200 chooses its status:
//   - a constant 2xx;
//   - a local variable of a basic type, so no method takes its address, declared with a success's
//     status, assigned nothing but such statuses, and whose address is never taken, so nothing
//     else can write it;
//   - a parameter, held as such a local is, of an unexported function of the package that is
//     called at least once, each call passing a success's status there, and never used as a
//     value, through which a call the rule cannot see could pass any status: another package can
//     call an exported function, and an interface a method;
//   - a call of a function of the package whose one result is unnamed, so no deferred call can
//     rewrite it, and each of whose return statements gives a success's status.
type statuses struct {
	pass *analysis.Pass
	// decls is each function of the pass's files by its object, and calls each call of one by its
	// name, both read once a proof needs them.
	decls map[*types.Func]*ast.FuncDecl
	calls map[*ast.Ident]*ast.CallExpr
	// uses is each identifier that names a function of the package, by that function.
	uses map[*types.Func][]*ast.Ident
	// open is each variable and function a proof is under way for, so a proof that comes back to
	// one proves nothing.
	open map[types.Object]bool
}

func newStatuses(pass *analysis.Pass) *statuses {
	return &statuses{pass: pass, open: make(map[types.Object]bool)}
}

// refusal reports whether expr, a status, can be a refusal's: a constant 4xx or 5xx, or a value
// read at run time that the rule cannot prove a success's (successOnly).
func (s *statuses) refusal(expr ast.Expr) bool {
	v := s.pass.TypesInfo.Types[expr].Value
	if v == nil {
		return !s.successOnly(expr)
	}
	status, ok := constant.Int64Val(constant.ToInt(v))
	return ok && status >= 400 && status < 600
}

// successOnly reports whether expr is a success's status (statuses).
func (s *statuses) successOnly(expr ast.Expr) bool {
	expr = ast.Unparen(expr)
	if c := s.pass.TypesInfo.Types[expr].Value; c != nil {
		status, ok := constant.Int64Val(constant.ToInt(c))
		return ok && status >= 200 && status < 300
	}
	switch expr := expr.(type) {
	case *ast.Ident:
		v, ok := s.pass.TypesInfo.Uses[expr].(*types.Var)
		return ok && s.variable(v)
	case *ast.CallExpr:
		return s.returned(expr)
	}
	return false
}

// variable reports whether each value v holds is a success's status: v is a local variable or a
// parameter that statuses accepts.
func (s *statuses) variable(v *types.Var) bool {
	if v.IsField() || v.Pkg() == nil || v.Parent() == nil || v.Parent() == v.Pkg().Scope() || s.open[v] {
		return false
	}
	if _, basic := types.Unalias(v.Type()).(*types.Basic); !basic {
		return false
	}
	var scope ast.Decl
	for _, file := range s.pass.Files {
		for _, decl := range file.Decls {
			if decl.Pos() <= v.Pos() && v.Pos() < decl.End() {
				scope = decl
			}
		}
	}
	if scope == nil {
		return false
	}
	s.open[v] = true
	defer delete(s.open, v)
	declared, only := false, true
	if f, ok := scope.(*ast.FuncDecl); ok {
		if at, ok := parameterIndex(s.pass, f, v); ok {
			declared, only = true, s.passed(f, at)
		}
	}
	names := func(e ast.Expr) bool {
		id, ok := ast.Unparen(e).(*ast.Ident)
		return ok && s.pass.TypesInfo.ObjectOf(id) == v
	}
	ast.Inspect(scope, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.ValueSpec:
			for i, name := range node.Names {
				if s.pass.TypesInfo.Defs[name] == v {
					declared = true
					only = only && len(node.Values) == len(node.Names) && s.successOnly(node.Values[i])
				}
			}
		case *ast.AssignStmt:
			for i, lhs := range node.Lhs {
				if !names(lhs) {
					continue
				}
				if id, ok := lhs.(*ast.Ident); ok && node.Tok == token.DEFINE && s.pass.TypesInfo.Defs[id] == v {
					declared = true
				}
				only = only && (node.Tok == token.ASSIGN || node.Tok == token.DEFINE) && len(node.Lhs) == len(node.Rhs) && s.successOnly(node.Rhs[i])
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

// parameterIndex is the index of v among the parameters of f, and false where v is none of them
// or is a variadic one, whose calls pass a slice.
func parameterIndex(pass *analysis.Pass, f *ast.FuncDecl, v *types.Var) (int, bool) {
	at := 0
	for _, field := range f.Type.Params.List {
		for _, name := range field.Names {
			if pass.TypesInfo.Defs[name] == v {
				_, variadic := field.Type.(*ast.Ellipsis)
				return at, !variadic
			}
			at++
		}
		if len(field.Names) == 0 {
			at++
		}
	}
	return 0, false
}

// passed reports whether f is an unexported function, not a method, that the package calls at
// least once and never uses as a value, each call passing a success's status as its parameter at.
func (s *statuses) passed(f *ast.FuncDecl, at int) bool {
	fn, ok := s.pass.TypesInfo.Defs[f.Name].(*types.Func)
	if !ok || f.Recv != nil || fn.Exported() {
		return false
	}
	s.index()
	uses := s.uses[fn]
	if len(uses) == 0 {
		return false
	}
	for _, use := range uses {
		call := s.calls[use]
		if call == nil || len(call.Args) != fn.Signature().Params().Len() || !s.successOnly(call.Args[at]) {
			return false
		}
	}
	return true
}

// returned reports whether call is a call of a function of the package whose one result is
// unnamed and each of whose return statements gives a success's status.
func (s *statuses) returned(call *ast.CallExpr) bool {
	fn := typeutil.StaticCallee(s.pass.TypesInfo, call)
	if fn == nil || fn.Pkg() != s.pass.Pkg {
		return false
	}
	fn = fn.Origin()
	results := fn.Signature().Results()
	if results.Len() != 1 || results.At(0).Name() != "" || s.open[fn] {
		return false
	}
	s.index()
	f := s.decls[fn]
	if f == nil || f.Body == nil {
		return false
	}
	s.open[fn] = true
	defer delete(s.open, fn)
	only := true
	ast.Inspect(f.Body, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.FuncLit:
			return false
		case *ast.ReturnStmt:
			only = only && len(node.Results) == 1 && s.successOnly(node.Results[0])
		}
		return only
	})
	return only
}

// index reads, once, each function the pass's files declare, each use of one, and each call that
// names its function by an identifier.
func (s *statuses) index() {
	if s.decls != nil {
		return
	}
	s.decls = make(map[*types.Func]*ast.FuncDecl)
	s.calls = make(map[*ast.Ident]*ast.CallExpr)
	s.uses = make(map[*types.Func][]*ast.Ident)
	for _, file := range s.pass.Files {
		ast.Inspect(file, func(node ast.Node) bool {
			switch node := node.(type) {
			case *ast.FuncDecl:
				if fn, ok := s.pass.TypesInfo.Defs[node.Name].(*types.Func); ok {
					s.decls[fn] = node
				}
			case *ast.CallExpr:
				if id, ok := ast.Unparen(node.Fun).(*ast.Ident); ok {
					s.calls[id] = node
				}
			case *ast.Ident:
				if fn, ok := s.pass.TypesInfo.Uses[node].(*types.Func); ok && fn.Pkg() == s.pass.Pkg {
					s.uses[fn] = append(s.uses[fn], node)
				}
			}
			return true
		})
	}
}
