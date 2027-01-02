package main

import (
	"go/ast"
	"go/types"
	"strconv"
	"strings"
)

func (f *fragmentRewrite) readCallbacks() {
	if !f.movingServer() || f.pkg != "api" {
		return
	}
	fromCore := map[types.Object]bool{}
	ast.PreorderStack(f.d.node, nil, func(node ast.Node, parents []ast.Node) bool {
		switch node := node.(type) {
		case *ast.CallExpr:
			if d := f.ownerOf(node.Fun); d != nil && f.dest[d] != "api" {
				for _, arg := range node.Args {
					f.coreCallback(arg)
				}
			}
		case *ast.KeyValueExpr:
			if id, ok := node.Key.(*ast.Ident); ok {
				if d := f.p.declOf(f.p.info.Uses[id]); d != nil && f.dest[d] != "api" {
					f.coreCallback(node.Value)
				}
			}
		case *ast.ReturnStmt:
			if sig := f.enclosingSignature(parents); sig != nil {
				for i, result := range node.Results {
					if i < sig.Results().Len() && f.callbackDestination(sig.Results().At(i).Type()) == "core" {
						f.coreCallback(result)
					}
				}
			}
		case *ast.AssignStmt:
			if len(node.Lhs) == len(node.Rhs) {
				for i, left := range node.Lhs {
					if id, ok := left.(*ast.Ident); ok {
						if defined := f.p.info.Defs[id]; defined != nil && f.valueFromCore(node.Rhs[i], fromCore) {
							fromCore[defined] = true
							if f.callbackType(defined.Type()) {
								f.coreCallees[defined] = true
							}
						}
					}
				}
			}
		case *ast.RangeStmt:
			if id, ok := node.Value.(*ast.Ident); ok && f.valueFromCore(node.X, fromCore) && f.callbackType(f.p.info.TypeOf(id)) {
				f.coreCallees[f.p.info.Defs[id]] = true
			}
		}
		return true
	})
	if f.d.name() == "server.bound" {
		fn := f.d.node.(*ast.FuncDecl)
		field := fn.Type.Params.List[0]
		f.coreTypesIn(field.Type)
		f.coreCallees[f.p.info.Defs[field.Names[0]]] = true
	}
}

func (f *fragmentRewrite) valueFromCore(expr ast.Expr, locals map[types.Object]bool) bool {
	switch v := ast.Unparen(expr).(type) {
	case *ast.Ident:
		return locals[f.p.info.Uses[v]] || f.dest[f.ownerOf(v)] == "core"
	case *ast.CallExpr:
		return f.dest[f.ownerOf(v.Fun)] == "core"
	default:
		return f.dest[f.ownerOf(expr)] == "core"
	}
}

func (f *fragmentRewrite) enclosingSignature(parents []ast.Node) *types.Signature {
	for i := len(parents) - 1; i >= 0; i-- {
		switch fn := parents[i].(type) {
		case *ast.FuncDecl:
			obj, _ := f.p.info.Defs[fn.Name].(*types.Func)
			if obj != nil {
				return obj.Signature()
			}
		case *ast.FuncLit:
			sig, _ := f.p.info.TypeOf(fn).(*types.Signature)
			return sig
		}
	}
	return nil
}

func (f *fragmentRewrite) coreTypesIn(expr ast.Expr) {
	ast.Inspect(expr, func(node ast.Node) bool {
		if id, ok := node.(*ast.Ident); ok && f.p.declOf(f.p.info.Uses[id]) == f.server {
			f.coreTypes[id] = true
		}
		return true
	})
}

func (f *fragmentRewrite) coreCallback(expr ast.Expr) {
	if !f.callbackType(f.p.info.TypeOf(expr)) {
		return
	}
	switch expr := ast.Unparen(expr).(type) {
	case *ast.FuncLit:
		if len(expr.Type.Params.List) == 0 {
			return
		}
		first := expr.Type.Params.List[0]
		f.coreTypesIn(first.Type)
		for _, arg := range first.Names {
			f.coreValues[f.p.info.Defs[arg]] = true
		}
	case *ast.Ident:
		obj, ok := f.p.info.Uses[expr].(*types.Func)
		if !ok {
			return
		}
		if d := f.p.declOf(obj); d != nil && f.dest[d] == "api" {
			f.coreFunctions[expr] = true
		}
	case *ast.SelectorExpr:
		if selected := f.p.info.Selections[expr]; selected != nil && selected.Kind() == types.MethodExpr {
			f.coreExpressions[expr] = true
		}
	}
}

func (f *fragmentRewrite) callbackType(t types.Type) bool {
	if t == nil {
		return false
	}
	sig, ok := t.Underlying().(*types.Signature)
	return ok && sig.Params().Len() > 0 && f.serverPointer(sig.Params().At(0).Type())
}

func (f *fragmentRewrite) callbackDestination(t types.Type) string {
	if t, ok := t.(*types.Named); ok && f.callbackType(t) {
		return f.dest[f.p.declOf(t.Obj())]
	}
	return ""
}

func (rw *rewriter) serverPointer(t types.Type) bool {
	ptr, ok := t.(*types.Pointer)
	if !ok {
		return false
	}
	named, ok := types.Unalias(ptr.Elem()).(*types.Named)
	return ok && rw.p.declOf(named.Obj()) == rw.server
}

func (f *fragmentRewrite) ownerOf(expr ast.Expr) *decl {
	switch expr := ast.Unparen(expr).(type) {
	case *ast.Ident:
		return f.p.declOf(f.p.info.Uses[expr])
	case *ast.SelectorExpr:
		if sel := f.p.info.Selections[expr]; sel != nil {
			return f.p.declOf(sel.Obj())
		}
	case *ast.IndexExpr:
		return f.ownerOf(expr.X)
	case *ast.IndexListExpr:
		return f.ownerOf(expr.X)
	}
	return nil
}

func (f *fragmentRewrite) adaptArguments(call *ast.CallExpr) {
	if !f.serverMethods() || f.p.home() == "core" {
		return
	}
	callee := f.ownerOf(call.Fun)
	dest := f.dest[callee]
	if id, ok := ast.Unparen(call.Fun).(*ast.Ident); ok {
		if f.coreCallees[f.p.info.Uses[id]] {
			dest = "core"
		} else if dest == "" {
			dest = f.callbackDestination(f.p.info.TypeOf(id))
		}
	}
	if dest == "" {
		return
	}
	for _, arg := range call.Args {
		if !f.serverPointer(f.p.info.TypeOf(arg)) {
			continue
		}
		if f.hasWrapper(arg, f.pkg) && dest != "api" {
			f.unwrapServer(arg)
		} else if f.pkg == "api" && dest == "api" && !f.hasWrapper(arg, "api") {
			if f.refuseUpperStateAdapter(callee) {
				return
			}
			f.edit(arg.Pos(), arg.Pos(), "(&server{Server: ")
			f.edit(arg.End(), arg.End(), "})")
		}
	}
}

// unwrapServer appends .Server to a wrapper value, with the parentheses that an address or an
// indirection needs.
func (f *fragmentRewrite) unwrapServer(expr ast.Expr) {
	switch expr.(type) {
	case *ast.UnaryExpr, *ast.StarExpr:
		f.insertLiteralText(expr.Pos(), "(", true)
		f.insertLiteralText(expr.End(), ").Server", false)
	default:
		f.insertLiteralText(expr.End(), ".Server", false)
	}
}

// readWrapperReturns records the signature that each return statement of a moved declaration
// answers to, so that a return of the destination's Server where the api server was returned gives
// its core.Server.
func (f *fragmentRewrite) readWrapperReturns() {
	if !f.wrapper || f.pkg == "api" {
		return
	}
	ast.PreorderStack(f.d.node, nil, func(node ast.Node, parents []ast.Node) bool {
		if ret, ok := node.(*ast.ReturnStmt); ok {
			if sig := f.enclosingSignature(parents); sig != nil {
				f.wrapperReturns[ret] = sig
			}
		}
		return true
	})
}

func (f *fragmentRewrite) unwrapReturnedServer(ret *ast.ReturnStmt) {
	sig := f.wrapperReturns[ret]
	if sig == nil || len(ret.Results) != sig.Results().Len() {
		return
	}
	for i, result := range ret.Results {
		if f.serverPointer(types.Unalias(sig.Results().At(i).Type())) && f.hasWrapper(result, f.pkg) {
			f.unwrapServer(result)
		}
	}
}

func (f *fragmentRewrite) forwardCoreCallback(id *ast.Ident, obj *types.Func) {
	if f.refuseUpperStateAdapter(f.p.declOf(obj)) {
		return
	}
	core := qualified(f.qualify("core"), "Server")
	text := f.forwardingClosure(obj.Signature(), 1, core, func(recv string, args []string) string {
		return f.renamed(obj) + "(" + strings.Join(append([]string{"&server{Server: " + recv + "}"}, args...), ", ") + ")"
	})
	f.edit(id.Pos(), id.End(), text)
}

func (f *fragmentRewrite) forwardingClosure(sig *types.Signature, skip int, receiverType string, body func(string, []string) string) string {
	return forwardingClosure(sig, skip, "*"+receiverType, f.typeName, body)
}

// forwardingClosure writes a function with the parameters of sig from skip on, after a server of
// receiverType. The parameters keep the names of sig, where the body can use them.
func forwardingClosure(sig *types.Signature, skip int, receiverType string, typeName func(types.Type) string, body func(string, []string) string) string {
	const recv = "s"
	taken := map[string]bool{"": true, "_": true, recv: true}
	// The body starts with the package of the server that it makes: a parameter of that name hides it.
	pkg, _, _ := strings.Cut(body(recv, nil), ".")
	taken[pkg] = true
	params := []string{recv + " " + receiverType}
	var args, results []string
	for i := skip; i < sig.Params().Len(); i++ {
		t := sig.Params().At(i).Type()
		prefix, suffix := "", ""
		if sig.Variadic() && i == sig.Params().Len()-1 {
			t = t.(*types.Slice).Elem()
			prefix, suffix = "...", "..."
		}
		arg := sig.Params().At(i).Name()
		if taken[arg] {
			arg = "arg" + strconv.Itoa(i-skip)
		}
		taken[arg] = true
		params = append(params, arg+" "+prefix+typeName(t))
		args = append(args, arg+suffix)
	}
	for i := range sig.Results().Len() {
		results = append(results, typeName(sig.Results().At(i).Type()))
	}
	result, ret := "", ""
	if len(results) > 0 {
		result = " (" + strings.Join(results, ", ") + ")"
		ret = "return "
	}
	return "func(" + strings.Join(params, ", ") + ")" + result + " { " + ret + body(recv, args) + " }"
}

func (f *fragmentRewrite) routeFile() bool {
	return strings.HasPrefix(f.d.file.name, "route_api_")
}
