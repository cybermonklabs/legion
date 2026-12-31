package main

import (
	"fmt"
	"go/ast"
	"go/types"
	"slices"
	"strings"
)

// requestTypeReport lists each type of the api package that a request body decodes into, or that
// such a type holds, and that this move renames or puts in another package. The text of a decode
// error from encoding/json names these types: "Go struct field createIssueInput.labels" holds
// the struct name, and "of type api.labelList" holds the package and the type name. So a client
// that reads the message of INVALID_JSON sees the change.
//
// A request decodes into the value that a call whose callee is named for decoding or unmarshalling
// gets by pointer, the Type of a request body literal, and the Request of a route.
func (rw *rewriter) requestTypeReport() []string {
	found := map[*types.TypeName]bool{}
	seen := map[types.Type]bool{}
	var hold func(types.Type)
	hold = func(t types.Type) {
		if t == nil || seen[t] {
			return
		}
		seen[t] = true
		switch t := types.Unalias(t).(type) {
		case *types.Named:
			obj := t.Origin().Obj()
			if obj.Pkg() != rw.p.types {
				return
			}
			found[obj] = true
			hold(t.Underlying())
		case *types.Pointer:
			hold(t.Elem())
		case *types.Slice:
			hold(t.Elem())
		case *types.Array:
			hold(t.Elem())
		case *types.Map:
			hold(t.Key())
			hold(t.Elem())
		case *types.Struct:
			for i := range t.NumFields() {
				hold(t.Field(i).Type())
			}
		}
	}
	for _, d := range rw.p.decls {
		ast.PreorderStack(d.node, nil, func(n ast.Node, parents []ast.Node) bool {
			switch n := n.(type) {
			case *ast.CallExpr:
				if !decodingCallee(n.Fun) {
					return true
				}
				if index, ok := ast.Unparen(n.Fun).(*ast.IndexExpr); ok {
					hold(rw.p.info.TypeOf(index.Index))
				}
				if index, ok := ast.Unparen(n.Fun).(*ast.IndexListExpr); ok {
					for _, arg := range index.Indices {
						hold(rw.p.info.TypeOf(arg))
					}
				}
				for _, arg := range n.Args {
					if t, ok := types.Unalias(rw.p.info.TypeOf(arg)).(*types.Pointer); ok {
						hold(t)
					}
				}
			case *ast.KeyValueExpr:
				if rw.requestBodyField(n, parents) {
					hold(rw.p.info.TypeOf(n.Value))
				}
			}
			return true
		})
	}
	var report []string
	for obj := range found {
		d := rw.p.declOf(obj)
		if d == nil {
			continue
		}
		dest, name := rw.dest[d], rw.renamed(obj)
		home, pkg := packageName(rw.p.home()), packageName(dest)
		var change string
		switch {
		case name != obj.Name() && dest != rw.p.home():
			change = fmt.Sprintf("goes to %s as %s: the text %s becomes %s and %s.%s becomes %s.%s", dest, name, obj.Name(), name, home, obj.Name(), pkg, name)
		case name != obj.Name():
			change = fmt.Sprintf("stays in %s as %s: the text %s becomes %s", home, name, obj.Name(), name)
		case dest != rw.p.home():
			change = fmt.Sprintf("goes to %s under its name: the text %s.%s becomes %s.%s", dest, home, obj.Name(), pkg, obj.Name())
		default:
			continue
		}
		report = append(report, fmt.Sprintf("request type: %s:%s %s", d.file.name, obj.Name(), change))
	}
	slices.Sort(report)
	return report
}

// decodingCallee says whether a call reads a value from encoded bytes, by the name of its callee.
func decodingCallee(fun ast.Expr) bool {
	var name string
	switch fun := ast.Unparen(fun).(type) {
	case *ast.Ident:
		name = fun.Name
	case *ast.SelectorExpr:
		name = fun.Sel.Name
	case *ast.IndexExpr:
		return decodingCallee(fun.X)
	case *ast.IndexListExpr:
		return decodingCallee(fun.X)
	default:
		return false
	}
	name = strings.ToLower(name)
	return strings.Contains(name, "decode") || strings.Contains(name, "unmarshal")
}

// requestBodyField says whether kv sets the Request of a route or the Type of a request body: a
// field of interface type whose value names the type that the request decodes into.
func (rw *rewriter) requestBodyField(kv *ast.KeyValueExpr, parents []ast.Node) bool {
	key, ok := kv.Key.(*ast.Ident)
	if !ok {
		return false
	}
	field, ok := rw.p.info.Uses[key].(*types.Var)
	if !ok || !field.IsField() || !types.IsInterface(field.Type()) {
		return false
	}
	switch key.Name {
	case "Request":
		return true
	case "Type":
		if len(parents) == 0 {
			return false
		}
		lit, ok := parents[len(parents)-1].(*ast.CompositeLit)
		if !ok {
			return false
		}
		t := rw.p.info.TypeOf(lit)
		if ptr, ok := types.Unalias(t).(*types.Pointer); ok {
			t = ptr.Elem()
		}
		named, ok := types.Unalias(t).(*types.Named)
		return ok && strings.Contains(named.Obj().Name(), "RequestBody")
	}
	return false
}
