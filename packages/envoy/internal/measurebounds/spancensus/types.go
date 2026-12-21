package main

import (
	"go/ast"
	"go/token"
	"strings"
)

// maxDepth bounds each walk through types, fields, embedded structs and
// calls, so that a type or a declaration that leads back to itself ends.
const maxDepth = 12

func (pk *pkgIndex) typeOf(e ast.Expr, depth int) ast.Expr {
	if depth > maxDepth {
		return nil
	}
	switch e := e.(type) {
	case *ast.ParenExpr:
		return pk.typeOf(e.X, depth+1)
	case *ast.StarExpr:
		return pk.typeOf(e.X, depth+1)
	case *ast.UnaryExpr:
		if e.Op == token.AND {
			return pk.typeOf(e.X, depth+1)
		}
	case *ast.CompositeLit:
		return e.Type
	case *ast.Ident:
		if e.Obj != nil {
			return pk.typeOfObj(e, depth+1)
		}
		if v, ok := pk.vars[e.Name]; ok {
			return pk.typeOfSpec(v.spec, v.i, depth+1)
		}
	case *ast.TypeAssertExpr:
		return e.Type
	case *ast.SelectorExpr:
		one, many := pk.fieldDecls(e, depth+1)
		if one != nil {
			return one.Type
		}
		var found ast.Expr
		for _, field := range many {
			n := baseName(field.Type)
			if n == "" || (found != nil && n != baseName(found)) {
				return nil
			}
			found = field.Type
		}
		return found
	case *ast.IndexExpr:
		return pk.elem(pk.typeOf(e.X, depth+1), 1)
	case *ast.CallExpr:
		return pk.resultType(e, 0, depth+1)
	}
	return nil
}

// fieldDecls are the declarations of the field that sel, x.F, selects. Where
// x's type is shown, one is the field that declares F in its struct type or in
// a struct type that one embeds, if any. Where it is not, many are the fields
// that declare F in the directory's struct types.
func (pk *pkgIndex) fieldDecls(sel *ast.SelectorExpr, depth int) (one *ast.Field, many []*ast.Field) {
	if pk.isPackage(sel.X) {
		return nil, nil
	}
	if t := pk.typeOf(sel.X, depth); t != nil {
		return pk.declaredField(pk.structOf(t), sel.Sel.Name, depth), nil
	}
	return nil, pk.fields[sel.Sel.Name]
}

// declaredField is the field of st that declares name, or else of a struct
// type st embeds.
func (pk *pkgIndex) declaredField(st *ast.StructType, name string, depth int) *ast.Field {
	if depth > maxDepth || st == nil {
		return nil
	}
	for _, field := range st.Fields.List {
		if declares(field, name) {
			return field
		}
	}
	for _, field := range st.Fields.List {
		if len(field.Names) == 0 {
			if found := pk.declaredField(pk.structOf(field.Type), name, depth+1); found != nil {
				return found
			}
		}
	}
	return nil
}

// declares reports whether field declares name: as one of its names or, an
// embedded field, as its type's name.
func declares(field *ast.Field, name string) bool {
	for _, nm := range field.Names {
		if nm.Name == name {
			return true
		}
	}
	return len(field.Names) == 0 && embeddedName(field.Type) == name
}

// embeddedName is the name an embedded field of type t declares.
func embeddedName(t ast.Expr) string {
	name := baseName(t)
	if i := strings.LastIndex(name, "."); i >= 0 {
		return name[i+1:]
	}
	return name
}

// structOf is the struct type that t names, through pointers, parentheses and
// type arguments: one written out, a local type declared as one, which only
// go/parser's object names, or a directory type declared as one.
func (pk *pkgIndex) structOf(t ast.Expr) *ast.StructType {
	for {
		switch x := t.(type) {
		case *ast.ParenExpr:
			t = x.X
		case *ast.StarExpr:
			t = x.X
		case *ast.IndexExpr:
			t = x.X
		case *ast.IndexListExpr:
			t = x.X
		case *ast.StructType:
			return x
		case *ast.Ident:
			ts := pk.types[x.Name]
			if x.Obj != nil {
				if decl, ok := x.Obj.Decl.(*ast.TypeSpec); ok {
					ts = decl
				}
			}
			if ts == nil {
				return nil
			}
			st, _ := ts.Type.(*ast.StructType)
			return st
		default:
			return nil
		}
	}
}

func (pk *pkgIndex) elem(t ast.Expr, i int) ast.Expr {
	for range 4 {
		switch x := t.(type) {
		case *ast.ParenExpr:
			t = x.X
			continue
		case *ast.StarExpr:
			t = x.X
			continue
		case *ast.Ident:
			if ts := pk.types[x.Name]; ts != nil {
				t = ts.Type
				continue
			}
		case *ast.ArrayType:
			if i == 1 {
				return x.Elt
			}
		case *ast.MapType:
			if i == 0 {
				return x.Key
			}
			return x.Value
		case *ast.ChanType:
			if i == 0 {
				return x.Value
			}
		}
		return nil
	}
	return nil
}

func (pk *pkgIndex) resultType(call *ast.CallExpr, i, depth int) ast.Expr {
	var d *funcDecl
	switch fn := unwrapCallee(call.Fun).(type) {
	case *ast.Ident:
		if (fn.Name == "new" || fn.Name == "make") && fn.Obj == nil && len(call.Args) >= 1 && i == 0 {
			return call.Args[0]
		}
		if _, ok := pk.types[fn.Name]; ok && i == 0 {
			return fn
		}
		var cands []*funcDecl
		for _, c := range pk.funcs[fn.Name] {
			if c.recv == "" {
				cands = append(cands, c)
			}
		}
		if len(cands) != 1 {
			return nil
		}
		d = cands[0]
	case *ast.SelectorExpr:
		if pk.isPackage(fn.X) {
			return nil
		}
		d = pk.method(baseName(pk.typeOf(fn.X, depth+1)), fn.Sel.Name, depth+1)
	}
	if d == nil || d.fd.Type.Results == nil {
		return nil
	}
	k := 0
	for _, field := range d.fd.Type.Results.List {
		n := len(field.Names)
		if n == 0 {
			n = 1
		}
		if i < k+n {
			return field.Type
		}
		k += n
	}
	return nil
}

func (pk *pkgIndex) typeOfObj(id *ast.Ident, depth int) ast.Expr {
	switch d := id.Obj.Decl.(type) {
	case *ast.Field:
		return d.Type
	case *ast.ValueSpec:
		for i, nm := range d.Names {
			if nm.Name == id.Name {
				return pk.typeOfSpec(d, i, depth)
			}
		}
	case *ast.AssignStmt:
		for i, l := range d.Lhs {
			li, ok := l.(*ast.Ident)
			if !ok || li.Name != id.Name {
				continue
			}
			if r, ok := d.Rhs[0].(*ast.UnaryExpr); ok && len(d.Rhs) == 1 && r.Op == token.RANGE {
				return pk.elem(pk.typeOf(r.X, depth), i)
			}
			if len(d.Lhs) == len(d.Rhs) {
				return pk.typeOf(d.Rhs[i], depth)
			}
			if len(d.Rhs) == 1 {
				return pk.valueType(d.Rhs[0], i, depth)
			}
			return nil
		}
	}
	return nil
}

func (pk *pkgIndex) typeOfSpec(s *ast.ValueSpec, i, depth int) ast.Expr {
	if s.Type != nil {
		return s.Type
	}
	if len(s.Values) == len(s.Names) {
		return pk.typeOf(s.Values[i], depth)
	}
	if len(s.Values) == 1 {
		return pk.valueType(s.Values[0], i, depth)
	}
	return nil
}

// valueType is the type of the ith name that rhs alone gives values to: a
// call's ith result, or, for the first, the type a type assertion asserts.
func (pk *pkgIndex) valueType(rhs ast.Expr, i, depth int) ast.Expr {
	switch r := rhs.(type) {
	case *ast.CallExpr:
		return pk.resultType(r, i, depth)
	case *ast.TypeAssertExpr:
		if i == 0 {
			return r.Type
		}
	}
	return nil
}

func (pk *pkgIndex) method(t, name string, depth int) *funcDecl {
	if depth > maxDepth || t == "" {
		return nil
	}
	for _, d := range pk.funcs[name] {
		if d.recv == t {
			return d
		}
	}
	ts := pk.types[t]
	if ts == nil {
		return nil
	}
	st, ok := ts.Type.(*ast.StructType)
	if !ok {
		return nil
	}
	for _, field := range st.Fields.List {
		if len(field.Names) == 0 {
			if d := pk.method(baseName(field.Type), name, depth+1); d != nil {
				return d
			}
		}
	}
	return nil
}
