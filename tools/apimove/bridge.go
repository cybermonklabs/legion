package main

import (
	"go/ast"
	"go/types"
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
	server := p.types.Scope().Lookup("server")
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

func (f *fragmentRewrite) wrapCoreTestServerReturn(r *ast.ReturnStmt) {
	if f.pkg != "api" || !isTestBridge(f.d) || !f.movingServer() || len(r.Results) != 1 {
		return
	}
	value := r.Results[0]
	if !f.serverPointer(types.Unalias(f.p.info.TypeOf(value))) || f.dest[f.ownerOf(value)] != "core" {
		return
	}
	core := qualified(f.qualify("core"), "Server")
	f.edit(value.Pos(), value.Pos(), "func(state *"+core+") *server { if state == nil { return nil }; return &server{Server: state} }(")
	f.edit(value.End(), value.End(), ")")
}

func (rw *rewriter) coreTestAlias(d *decl) (*ast.Ident, *types.Func) {
	if !rw.movingServer() || rw.dest[d] != "api" || !isTestBridge(d) {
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
	if !ok || rw.dest[rw.p.declOf(fn)] != "core" {
		return nil, nil
	}
	params := fn.Signature().Params()
	if params.Len() == 0 || !rw.serverPointer(types.Unalias(params.At(0).Type())) {
		return nil, nil
	}
	return id, fn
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
	for i := 1; i < sig.Params().Len(); i++ {
		renderTypeName(sig.Params().At(i).Type(), collect, nil)
	}
	for i := range sig.Results().Len() {
		renderTypeName(sig.Results().At(i).Type(), collect, nil)
	}
}

func (f *fragmentRewrite) adaptCoreTestAlias(id *ast.Ident) bool {
	alias, fn := f.coreTestAlias(f.d)
	if alias != id {
		return false
	}
	core := f.qualify("core")
	target := qualified(core, f.renamed(fn))
	state := qualified(core, "Server")
	text := f.forwardingClosure(fn.Signature(), 1, "server", func(recv string, args []string) string {
		arg := "func() *" + state + " { if " + recv + " == nil { return nil }; return " + recv + ".Server }()"
		return target + "(" + strings.Join(append([]string{arg}, args...), ", ") + ")"
	})
	f.edit(id.Pos(), id.End(), text)
	return true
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
