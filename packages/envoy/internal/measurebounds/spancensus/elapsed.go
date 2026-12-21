package main

import (
	"go/ast"
	"go/token"
	"strings"
)

var elapsedTimeFuncs = map[string]bool{"Since": true, "Until": true}

func (pk *pkgIndex) localCallees(f *srcFile, call *ast.CallExpr) []*funcDecl {
	switch fn := unwrapCallee(call.Fun).(type) {
	case *ast.Ident:
		if fn.Obj != nil && fn.Obj.Kind != ast.Fun {
			return nil
		}
		var found []*funcDecl
		for _, d := range pk.funcs[fn.Name] {
			if d.recv == "" && d.pkgName == f.pkgName {
				found = append(found, d)
			}
		}
		return found
	case *ast.SelectorExpr:
		if pk.isPackage(fn.X) {
			return nil
		}
		if t := pk.typeOf(fn.X, 0); t != nil {
			if d := pk.method(baseName(t), fn.Sel.Name, 0); d != nil && d.pkgName == f.pkgName {
				return []*funcDecl{d}
			}
			return nil
		}
		var found []*funcDecl
		for _, d := range pk.funcs[fn.Sel.Name] {
			if d.recv != "" && d.pkgName == f.pkgName {
				found = append(found, d)
			}
		}
		return found
	}
	return nil
}

func (pk *pkgIndex) isElapsed(call *ast.CallExpr, f *srcFile) bool {
	if isElapsedCall(call) {
		return true
	}
	for _, d := range pk.localCallees(f, call) {
		if pk.returnsElapsed[d] {
			return true
		}
	}
	return false
}

// markReturnsElapsed sets returnsElapsed to the directory's functions and
// methods that return a member of E. It grows the set in place, since
// isElapsed reads it to follow a call of one already found.
func (pk *pkgIndex) markReturnsElapsed() {
	pk.returnsElapsed = map[*funcDecl]bool{}
	for changed := true; changed; {
		changed = false
		for _, list := range pk.funcs {
			for _, d := range list {
				if pk.returnsElapsed[d] || d.fd.Body == nil {
					continue
				}
				is := func(call *ast.CallExpr) bool { return pk.isElapsed(call, d.f) }
				vars := assignedFrom(d.fd.Body, is)
				ast.Inspect(d.fd.Body, func(n ast.Node) bool {
					if _, ok := n.(*ast.FuncLit); ok {
						return false
					}
					r, ok := n.(*ast.ReturnStmt)
					if !ok {
						return true
					}
					for _, result := range r.Results {
						if holds(result, is, vars) {
							pk.returnsElapsed[d] = true
						}
					}
					if len(r.Results) == 0 && d.fd.Type.Results != nil {
						for _, field := range d.fd.Type.Results.List {
							for _, name := range field.Names {
								if vars.has(name) {
									pk.returnsElapsed[d] = true
								}
							}
						}
					}
					return false
				})
				changed = changed || pk.returnsElapsed[d]
			}
		}
	}
}

// fieldKey is a field's declaration in its struct type: the field and the
// name it declares there, an embedded field's being its type's name.
type fieldKey struct {
	field *ast.Field
	name  string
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

// fieldOf is the declaration of the field sel selects, as P9 reads it: where
// x's type is not shown, the one field that may be selected, and none where
// several may.
func (pk *pkgIndex) fieldOf(sel *ast.SelectorExpr) (fieldKey, bool) {
	one, many := pk.fieldDecls(sel, 0)
	if one == nil && len(many) == 1 {
		one = many[0]
	}
	return fieldKey{one, sel.Sel.Name}, one != nil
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

type varSet struct {
	objs  map[*ast.Object]bool
	names map[string]bool
}

func (s varSet) has(id *ast.Ident) bool {
	if id.Obj != nil {
		return s.objs[id.Obj]
	}
	return s.names[id.Name]
}

func isElapsedCall(c *ast.CallExpr) bool {
	sel, ok := c.Fun.(*ast.SelectorExpr)
	return ok && (sel.Sel.Name == "Sub" || timeSel(sel, elapsedTimeFuncs))
}

func isAddCall(c *ast.CallExpr) bool {
	sel, ok := c.Fun.(*ast.SelectorExpr)
	return ok && sel.Sel.Name == "Add"
}

func holds(e ast.Node, is func(*ast.CallExpr) bool, vars varSet) bool {
	found := false
	inspectNoSel(e, func(n ast.Node) bool {
		if found {
			return false
		}
		switch x := n.(type) {
		case *ast.CallExpr:
			found = is(x)
		case *ast.Ident:
			found = vars.has(x)
		}
		return !found
	})
	return found
}

func functions(file *ast.File) []ast.Node {
	var fns []ast.Node
	for _, d := range file.Decls {
		switch d := d.(type) {
		case *ast.FuncDecl:
			if d.Body != nil {
				fns = append(fns, d)
			}
		case *ast.GenDecl:
			ast.Inspect(d, func(n ast.Node) bool {
				if fl, ok := n.(*ast.FuncLit); ok {
					fns = append(fns, fl)
					return false
				}
				return true
			})
		}
	}
	return fns
}

func (pk *pkgIndex) elapsedFieldDecls() map[fieldKey]bool {
	fields := map[fieldKey]bool{}
	for _, f := range pk.files {
		if !f.scope {
			continue
		}
		for _, fn := range functions(f.ast) {
			isElapsed := func(c *ast.CallExpr) bool { return pk.isElapsed(c, f) }
			elapsed := assignedFrom(fn, isElapsed)
			sets := func(v ast.Expr) bool { return v != nil && holds(v, isElapsed, elapsed) }
			elided := map[*ast.CompositeLit]ast.Expr{}
			ast.Inspect(fn, func(n ast.Node) bool {
				switch x := n.(type) {
				case *ast.AssignStmt:
					if x.Tok != token.ASSIGN {
						return true
					}
					for i, l := range x.Lhs {
						sel, ok := l.(*ast.SelectorExpr)
						if !ok {
							continue
						}
						var v ast.Expr
						if len(x.Lhs) == len(x.Rhs) {
							v = x.Rhs[i]
						} else if len(x.Rhs) == 1 {
							v = x.Rhs[0]
						}
						if !sets(v) {
							continue
						}
						if key, ok := pk.fieldOf(sel); ok {
							fields[key] = true
						}
					}
				case *ast.CompositeLit:
					t := x.Type
					if t == nil {
						t = elided[x]
					}
					pk.elide(x, t, elided)
					st := pk.structOf(t)
					for _, el := range x.Elts {
						kv, ok := el.(*ast.KeyValueExpr)
						if !ok {
							continue
						}
						k, ok := kv.Key.(*ast.Ident)
						if !ok || !sets(kv.Value) {
							continue
						}
						if field := pk.declaredField(st, k.Name, 0); field != nil {
							fields[fieldKey{field, k.Name}] = true
						}
					}
				}
				return true
			})
		}
	}
	return fields
}

// elide records in elided, for each element of lit written as a literal with
// its type elided, the type that t, lit's type, gives it: an array's or
// slice's element type, a map's key or value type. ast.Inspect visits lit
// before its elements, so an element finds its type recorded.
func (pk *pkgIndex) elide(lit *ast.CompositeLit, t ast.Expr, elided map[*ast.CompositeLit]ast.Expr) {
	mark := func(e, given ast.Expr) {
		if c, ok := e.(*ast.CompositeLit); ok && c.Type == nil && given != nil {
			elided[c] = given
		}
	}
	key, value := pk.elem(t, 0), pk.elem(t, 1)
	for _, el := range lit.Elts {
		if kv, ok := el.(*ast.KeyValueExpr); ok {
			mark(kv.Key, key)
			el = kv.Value
		}
		mark(el, value)
	}
}

func (pk *pkgIndex) holdsElapsedField(e ast.Node) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if s, ok := n.(*ast.SelectorExpr); ok {
			key, ok := pk.fieldOf(s)
			found = ok && pk.elapsedFields[key]
		}
		return !found
	})
	return found
}

func assignedFrom(fn ast.Node, is func(*ast.CallExpr) bool) varSet {
	vars := varSet{map[*ast.Object]bool{}, map[string]bool{}}
	mark := func(lhs, rhs []ast.Expr) {
		for i, l := range lhs {
			var r ast.Expr
			if len(lhs) == len(rhs) {
				r = rhs[i]
			} else if len(rhs) == 1 {
				r = rhs[0]
			}
			for {
				index, ok := l.(*ast.IndexExpr)
				if !ok {
					break
				}
				l = index.X
			}
			id, ok := l.(*ast.Ident)
			if !ok || id.Name == "_" || r == nil || !holds(r, is, varSet{}) {
				continue
			}
			if id.Obj != nil {
				vars.objs[id.Obj] = true
			} else {
				vars.names[id.Name] = true
			}
		}
	}
	ast.Inspect(fn, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.AssignStmt:
			if x.Tok == token.ASSIGN || x.Tok == token.DEFINE {
				mark(x.Lhs, x.Rhs)
			}
		case *ast.GenDecl:
			if x.Tok == token.VAR {
				for _, spec := range x.Specs {
					vs := spec.(*ast.ValueSpec)
					names := make([]ast.Expr, len(vs.Names))
					for i, nm := range vs.Names {
						names[i] = nm
					}
					mark(names, vs.Values)
				}
			}
		}
		return true
	})
	return vars
}

func (pk *pkgIndex) p9Lines(f *srcFile) map[int]bool {
	lines := map[int]bool{}
	for _, fn := range functions(f.ast) {
		isElapsed := func(c *ast.CallExpr) bool { return pk.isElapsed(c, f) }
		elapsed := assignedFrom(fn, isElapsed)
		added := assignedFrom(fn, isAddCall)
		ast.Inspect(fn, func(n ast.Node) bool {
			switch x := n.(type) {
			case *ast.BinaryExpr:
				switch x.Op {
				case token.LSS, token.GTR, token.LEQ, token.GEQ:
					if holds(x.X, isElapsed, elapsed) || holds(x.Y, isElapsed, elapsed) ||
						pk.holdsElapsedField(x.X) || pk.holdsElapsedField(x.Y) {
						lines[f.tf.Line(x.OpPos)] = true
					}
				}
			case *ast.CallExpr:
				sel, ok := unwrapCallee(x.Fun).(*ast.SelectorExpr)
				if !ok || (sel.Sel.Name != "Before" && sel.Sel.Name != "After") || pk.isPackage(sel.X) {
					return true
				}
				for _, a := range x.Args {
					if holds(a, isAddCall, added) {
						lines[f.tf.Line(sel.Sel.Pos())] = true
					}
				}
			}
			return true
		})
	}
	return lines
}
