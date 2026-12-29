package main

import (
	"fmt"
	"go/ast"
	"go/types"
	"slices"
)

type upperServerState struct {
	declaration *decl
	field       *ast.Field
	object      types.Object
}

func splitUpperServerState(p *pkg) *upperServerState {
	for _, d := range p.decls {
		if d.name() != "serverRouteState" {
			continue
		}
		spec := typeSpec(d.node)
		record := spec.Type.(*ast.StructType)
		for i, field := range record.Fields.List {
			if len(field.Names) != 1 || field.Names[0].Name != "openAPI" {
				continue
			}
			obj := p.info.Defs[field.Names[0]]
			fields := record.Fields.List
			record.Fields.List = slices.Delete(slices.Clone(fields), i, i+1)
			p.collectUses(d)
			record.Fields.List = fields
			return &upperServerState{declaration: d, field: field, object: obj}
		}
	}
	return nil
}

func (state *upperServerState) check(p *pkg, dest map[*decl]string) error {
	if state == nil || dest[state.declaration] == "api" {
		return nil
	}
	for _, d := range p.decls {
		if dest[d] == "api" {
			continue
		}
		var uses bool
		ast.Inspect(d.node, func(n ast.Node) bool {
			if id, ok := n.(*ast.Ident); ok && origin(p.info.Uses[id]) == state.object {
				uses = true
			}
			return !uses
		})
		if uses {
			return fmt.Errorf("%s cannot use the upper OpenAPI server state from %s", moveLocation(d), dest[d])
		}
	}
	return nil
}
