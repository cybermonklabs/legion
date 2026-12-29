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
	}
	if len(targets) != 1 {
		return nil
	}
	for target := range targets {
		return target
	}
	return nil
}
