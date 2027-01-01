package main

import (
	"go/ast"
	"go/types"
	"strconv"
	"strings"
)

func isTestBridge(d *decl) bool {
	return strings.HasPrefix(d.file.name, "bridge_") && strings.HasSuffix(d.file.name, "_testhooks.go")
}

func (p *pkg) testBridgeUsesServer(d *decl) bool {
	if d.name() == "ServerGateDaemonWriterForTest" {
		return false
	}
	for _, name := range []string{"CallerKindFacts", "RouteRegistry"} {
		if strings.HasPrefix(d.name(), name) || d.name() == "New"+name+"ForTest" {
			return false
		}
	}
	server := p.types.Scope().Lookup(p.serverName())
	if server == nil {
		return false
	}
	for node := range ast.Preorder(d.node) {
		if expr, ok := node.(ast.Expr); ok && bridgeServerType(p.info.TypeOf(expr), server) {
			return true
		}
	}
	return false
}

func bridgeServerType(t types.Type, server types.Object) bool {
	if t == nil {
		return false
	}
	switch t := types.Unalias(t).(type) {
	case *types.Named:
		return t.Obj() == server
	case *types.Pointer:
		return bridgeServerType(t.Elem(), server)
	case *types.Slice:
		return bridgeServerType(t.Elem(), server)
	case *types.Signature:
		for _, args := range []*types.Tuple{t.Params(), t.Results()} {
			for i := range args.Len() {
				if bridgeServerType(args.At(i).Type(), server) {
					return true
				}
			}
		}
	}
	return false
}

// wrapCoreTestServerReturn gives an api test bridge that returns the api server the server around a
// value that is now a *core.Server: one that core holds, or, when the api server wraps core.Server,
// one that any package outside api holds.
func (f *fragmentRewrite) wrapCoreTestServerReturn(r *ast.ReturnStmt) {
	if f.pkg != "api" || !isTestBridge(f.d) || !f.serverMethods() || len(r.Results) != 1 {
		return
	}
	value := r.Results[0]
	if !f.serverPointer(types.Unalias(f.p.info.TypeOf(value))) {
		return
	}
	owner := f.ownerOf(value)
	if owner == nil || owner == f.server {
		return
	}
	if dest := f.dest[owner]; !(f.movingServer() && dest == "core") && !(f.wrapper && dest != "api") {
		return
	}
	core := qualified(f.qualify("core"), "Server")
	f.edit(value.Pos(), value.Pos(), "func(state *"+core+") *server { if state == nil { return nil }; return &server{Server: state} }(")
	f.edit(value.End(), value.End(), ")")
}

func (rw *rewriter) coreTestAlias(d *decl) (*ast.Ident, *types.Func) {
	if !rw.serverMethods() || rw.dest[d] != "api" || !isTestBridge(d) {
		return nil, nil
	}
	node := d.node
	if group, ok := node.(*ast.GenDecl); ok && len(group.Specs) == 1 {
		node = group.Specs[0]
	}
	spec, ok := node.(*ast.ValueSpec)
	if !ok || len(spec.Values) != 1 {
		return nil, nil
	}
	id, ok := spec.Values[0].(*ast.Ident)
	if !ok {
		return nil, nil
	}
	fn, ok := rw.p.info.Uses[id].(*types.Func)
	if !ok || fn.Signature().Recv() != nil {
		return nil, nil
	}
	// Outside api, a function's api server parameter is the core.Server: in core when this move
	// takes the server there, and in every package when the api server wraps core.Server.
	if dest := rw.dest[rw.p.declOf(fn)]; dest != "core" && !(rw.wrapper && dest != "api") {
		return nil, nil
	}
	if !rw.takesOrGivesServer(fn.Signature()) {
		return nil, nil
	}
	return id, fn
}

// takesOrGivesServer says whether a signature has a parameter or a result of the api server type.
func (rw *rewriter) takesOrGivesServer(sig *types.Signature) bool {
	for _, tuple := range []*types.Tuple{sig.Params(), sig.Results()} {
		for i := range tuple.Len() {
			if rw.serverPointer(types.Unalias(tuple.At(i).Type())) {
				return true
			}
		}
	}
	return false
}

func (rw *rewriter) collectCoreTestAliasExports(d *decl, exports map[types.Object]bool) {
	_, fn := rw.coreTestAlias(d)
	if fn == nil {
		return
	}
	collect := func(obj *types.TypeName) string {
		if owner := rw.p.declOf(obj); owner != nil && rw.dest[owner] != rw.dest[d] {
			exports[obj] = true
		}
		return ""
	}
	sig := fn.Signature()
	for i := range sig.Params().Len() {
		renderTypeName(sig.Params().At(i).Type(), collect, nil)
	}
	for i := range sig.Results().Len() {
		renderTypeName(sig.Results().At(i).Type(), collect, nil)
	}
}

// collectForwardedSignatureExports exports the types in the signature of each server method that
// d names without calling it, when the method goes to another package than d. The rewrite puts a
// forwarding closure in d, and the closure's parameters and results name those types.
func (rw *rewriter) collectForwardedSignatureExports(d *decl, exports map[types.Object]bool) {
	collect := func(obj *types.TypeName) string {
		if owner := rw.p.declOf(obj); owner != nil && rw.dest[owner] != rw.dest[d] {
			exports[obj] = true
		}
		return ""
	}
	ast.PreorderStack(d.node, nil, func(n ast.Node, parents []ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		selection := rw.p.info.Selections[sel]
		if selection == nil {
			return true
		}
		fn, ok := selection.Obj().(*types.Func)
		if !ok || !rw.serverMethod(fn) {
			return true
		}
		if owner := rw.p.declOf(origin(fn)); owner == nil || rw.dest[owner] == rw.dest[d] {
			return true
		}
		if call, ok := parentNode(parents).(*ast.CallExpr); ok && ast.Unparen(call.Fun) == sel && selection.Kind() == types.MethodVal {
			return true
		}
		sig := fn.Signature()
		for i := range sig.Params().Len() {
			renderTypeName(sig.Params().At(i).Type(), collect, nil)
		}
		for i := range sig.Results().Len() {
			renderTypeName(sig.Results().At(i).Type(), collect, nil)
		}
		return true
	})
}

// parentNode is the nearest enclosing node that is not a parenthesis.
func parentNode(parents []ast.Node) ast.Node {
	for i := len(parents) - 1; i >= 0; i-- {
		if _, ok := parents[i].(*ast.ParenExpr); !ok {
			return parents[i]
		}
	}
	return nil
}

func (f *fragmentRewrite) adaptCoreTestAlias(id *ast.Ident) bool {
	alias, fn := f.coreTestAlias(f.d)
	if alias != id {
		return false
	}
	core := f.qualify("core")
	target := qualified(f.qualify(f.dest[f.p.declOf(fn)]), f.renamed(fn))
	state := qualified(core, "Server")
	sig := fn.Signature()
	if sig.Params().Len() > 0 && f.serverPointer(types.Unalias(sig.Params().At(0).Type())) && !f.givesServer(sig) {
		text := f.forwardingClosure(sig, 1, "server", func(recv string, args []string) string {
			arg := "func() *" + state + " { if " + recv + " == nil { return nil }; return " + recv + ".Server }()"
			return target + "(" + strings.Join(append([]string{arg}, args...), ", ") + ")"
		})
		f.edit(id.Pos(), id.End(), text)
		return true
	}
	// Any other api server parameter passes its core.Server, and an api server result wraps the
	// core.Server that the moved function returns.
	var params, args, results, outs, answers []string
	wraps := false
	for i := range sig.Params().Len() {
		t := sig.Params().At(i).Type()
		name := "arg" + strconv.Itoa(i)
		if f.serverPointer(types.Unalias(t)) {
			params = append(params, name+" *server")
			args = append(args, "func() *"+state+" { if "+name+" == nil { return nil }; return "+name+".Server }()")
			continue
		}
		prefix, suffix := "", ""
		if sig.Variadic() && i == sig.Params().Len()-1 {
			t = t.(*types.Slice).Elem()
			prefix, suffix = "...", "..."
		}
		params = append(params, name+" "+prefix+f.typeName(t))
		args = append(args, name+suffix)
	}
	for i := range sig.Results().Len() {
		t := sig.Results().At(i).Type()
		out := "result" + strconv.Itoa(i)
		outs = append(outs, out)
		if f.serverPointer(types.Unalias(t)) {
			wraps = true
			results = append(results, "*server")
			answers = append(answers, "func(state *"+state+") *server { if state == nil { return nil }; return &server{Server: state} }("+out+")")
			continue
		}
		results = append(results, f.typeName(t))
		answers = append(answers, out)
	}
	call := target + "(" + strings.Join(args, ", ") + ")"
	result, body := "", call
	if len(results) > 0 {
		result = " (" + strings.Join(results, ", ") + ")"
		body = "return " + call
	}
	if wraps {
		body = strings.Join(outs, ", ") + " := " + call + "; return " + strings.Join(answers, ", ")
	}
	f.edit(id.Pos(), id.End(), "func("+strings.Join(params, ", ")+")"+result+" { "+body+" }")
	return true
}

// givesServer says whether a signature has a result of the api server type.
func (rw *rewriter) givesServer(sig *types.Signature) bool {
	for i := range sig.Results().Len() {
		if rw.serverPointer(types.Unalias(sig.Results().At(i).Type())) {
			return true
		}
	}
	return false
}

// testBridgeTarget finds what an alias, getter or method adapter lends. Types in
// an adapter's signature are dependencies of the adapter, not its owner.
func (p *pkg) testBridgeTarget(bridge *decl) *decl {
	node := bridge.node
	if group, ok := node.(*ast.GenDecl); ok && len(group.Specs) == 1 {
		node = group.Specs[0]
	}
	if function, ok := node.(*ast.FuncDecl); ok {
		if function.Body == nil {
			return nil
		}
		node = function.Body
	}
	values := map[*decl]bool{}
	typesUsed := map[*decl]bool{}
	for child := range ast.Preorder(node) {
		id, ok := child.(*ast.Ident)
		if !ok {
			continue
		}
		obj := p.info.Uses[id]
		owner := p.declOf(obj)
		if owner == nil || isTestBridge(owner) || isMoveTest(owner) {
			continue
		}
		if _, isType := obj.(*types.TypeName); isType {
			typesUsed[owner] = true
		} else {
			values[owner] = true
		}
	}
	targets := values
	if len(targets) == 0 {
		targets = typesUsed
		if len(targets) == 0 {
			return p.anonymousBridgeTarget(bridge)
		}
	}
	if len(targets) != 1 {
		return nil
	}
	for target := range targets {
		return target
	}
	return nil
}

func (p *pkg) anonymousBridgeTarget(bridge *decl) *decl {
	function, ok := p.types.Scope().Lookup(bridge.name()).(*types.Func)
	if !ok || function.Signature().Params().Len() != 1 {
		return nil
	}
	ptr, ok := types.Unalias(function.Signature().Params().At(0).Type()).(*types.Pointer)
	if !ok {
		return nil
	}
	shape, ok := types.Unalias(ptr.Elem()).(*types.Struct)
	if !ok {
		return nil
	}
	var target *decl
	for _, name := range p.types.Scope().Names() {
		variable, ok := p.types.Scope().Lookup(name).(*types.Var)
		if !ok {
			continue
		}
		list, ok := variable.Type().Underlying().(*types.Slice)
		if !ok || !types.Identical(list.Elem(), shape) {
			continue
		}
		d := p.declOf(variable)
		if d == nil || isTestBridge(d) || isMoveTest(d) {
			continue
		}
		if target != nil && target != d {
			return nil
		}
		target = d
	}
	return target
}
