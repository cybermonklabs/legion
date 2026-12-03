package program

import (
	"go/ast"
	"go/token"
	"go/types"
	"reflect"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/routes"
)

// The request types of api's route table that carry a body a person reads, as the deleted
// decision-block guard read them (requestCarriesBody, decision_block_route_guard_test.go) off the
// zero value of each type a route's request may be: its request (routes.Declaration.Request), or
// each arm of a union body (routes.Declaration.Arms). The route table carries each type by its
// name alone, and a root pass has no type to read a member off, so api's own pass reads them.

// bodyMember is the JSON member every stored comment, message, broadcast and handoff body is
// written into.
const bodyMember = "body"

// recordBodies writes, on api's pass, each request type and union arm of the route table whose
// type carries a JSON member body of type string or *string (carriesBody), as types.TypeString
// writes it with each package by its path, sorted.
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

// packageValues is the value of each package-level variable of the non-test files declared one
// name to one value, which a union body may name for its arms.
func (b *builder) packageValues() map[*types.Var]ast.Expr {
	values := map[*types.Var]ast.Expr{}
	for _, file := range b.sources {
		for _, declaration := range file.Decls {
			general, ok := declaration.(*ast.GenDecl)
			if !ok || general.Tok != token.VAR {
				continue
			}
			for _, spec := range general.Specs {
				value := spec.(*ast.ValueSpec)
				if len(value.Names) != len(value.Values) {
					continue
				}
				for index, name := range value.Names {
					if object, ok := b.pass.TypesInfo.Defs[name].(*types.Var); ok {
						values[object] = value.Values[index]
					}
				}
			}
		}
	}
	return values
}

// armTypes is the type of each arm a routeRow's Body names: its requestBody literal's Arms, a map
// literal or a package-level variable holding one, read as the route reader reads them; none for
// a body in any other form, which the route reader lists as unread.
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

// carriesBody reports whether t carries a JSON member body of type string, as the deleted guard's
// carriesBodyString read a request's reflect.Type: a pointer is read through, since a body a route
// takes as optional is a *string; an embedded field that names no JSON member is read through,
// since a member it promotes is a member of the request body; and a field is the member body
// where its json tag's name is body and its type, through any pointer, is of kind string. seen
// holds each struct type read on the way, so a type that embeds a pointer to itself ends.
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

// throughPointers is t with every pointer read through.
func throughPointers(t types.Type) types.Type {
	for {
		pointer, ok := t.Underlying().(*types.Pointer)
		if !ok {
			return t
		}
		t = pointer.Elem()
	}
}
