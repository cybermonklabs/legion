package main

import (
	"go/ast"
	"go/types"
	"strings"
)

func isTestBridge(d *decl) bool {
	return strings.HasPrefix(d.file.name, "bridge_") && strings.HasSuffix(d.file.name, "_testhooks.go")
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
