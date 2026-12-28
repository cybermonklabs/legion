package program

import (
	"go/ast"
	"go/types"
	"reflect"
	"slices"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/internal/astread"
	"github.com/cybermonklabs/legion/packages/envoy/internal/lint/internal/routes"
)

const bodyMember = "body"

func (b *builder) recordBodies() {
	read, ok := b.pass.ResultOf[routes.Analyzer].(*routes.Result)
	if !ok || len(read.Declared) == 0 {
		return
	}
	values := b.packageValues()
	var bodies []string
	add := func(t types.Type) {
		if t != nil && carriesBody(t, map[types.Type]bool{}) {
			bodies = append(bodies, types.TypeString(t, nil))
		}
	}
	for _, declared := range read.Declared {
		add(declared.Request)
		for _, arm := range b.armTypes(declared.Fields[routes.FieldBody], values) {
			add(arm)
		}
	}
	slices.Sort(bodies)
	b.pkg.Bodies = slices.Compact(bodies)
}

func (b *builder) packageValues() map[*types.Var]ast.Expr {
	values := map[*types.Var]ast.Expr{}
	for name, value := range astread.Vars(b.sources) {
		if object, ok := b.pass.TypesInfo.Defs[name].(*types.Var); ok {
			values[object] = value
		}
	}
	return values
}

func (b *builder) armTypes(body ast.Expr, values map[*types.Var]ast.Expr) []types.Type {
	literal, ok := ast.Unparen(body).(*ast.CompositeLit)
	if !ok {
		return nil
	}
	var arms ast.Expr
	for _, element := range literal.Elts {
		if pair, ok := element.(*ast.KeyValueExpr); ok {
			if key, ok := pair.Key.(*ast.Ident); ok && key.Name == "Arms" {
				arms = ast.Unparen(pair.Value)
			}
		}
	}
	if name, ok := arms.(*ast.Ident); ok {
		if object, ok := b.pass.TypesInfo.Uses[name].(*types.Var); ok {
			arms = ast.Unparen(values[object])
		}
	}
	table, ok := arms.(*ast.CompositeLit)
	if !ok {
		return nil
	}
	var found []types.Type
	for _, element := range table.Elts {
		if pair, ok := element.(*ast.KeyValueExpr); ok {
			if t := b.pass.TypesInfo.TypeOf(pair.Value); t != nil {
				found = append(found, t)
			}
		}
	}
	return found
}

func carriesBody(t types.Type, seen map[types.Type]bool) bool {
	t = throughPointers(t)
	structure, ok := t.Underlying().(*types.Struct)
	if !ok || seen[t] {
		return false
	}
	seen[t] = true
	for index := range structure.NumFields() {
		field := structure.Field(index)
		name, _, _ := strings.Cut(reflect.StructTag(structure.Tag(index)).Get("json"), ",")
		if field.Embedded() && name == "" {
			if carriesBody(field.Type(), seen) {
				return true
			}
			continue
		}
		if name != bodyMember {
			continue
		}
		if basic, ok := throughPointers(field.Type()).Underlying().(*types.Basic); ok && basic.Kind() == types.String {
			return true
		}
	}
	return false
}

func throughPointers(t types.Type) types.Type {
	for {
		pointer, ok := t.Underlying().(*types.Pointer)
		if !ok {
			return t
		}
		t = pointer.Elem()
	}
}
