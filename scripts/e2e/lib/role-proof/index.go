//go:build ignore

package main

import (
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"math"
	"slices"
)

// funcNode is one function body of a repository package: a declaration or a literal, with the
// node whose body holds a literal and the return statements of its own body.
type funcNode struct {
	id      int
	pkg     *typedPkg
	decl    *ast.FuncDecl
	lit     *ast.FuncLit
	body    *ast.BlockStmt
	sig     *types.Signature
	outer   *funcNode
	returns []*ast.ReturnStmt
}

// holder is the declaration whose body holds the node, nil for a literal at package level.
func (n *funcNode) holder() *ast.FuncDecl {
	for n.decl == nil && n.outer != nil {
		n = n.outer
	}
	return n.decl
}

// assignment is one place a variable or a field gets a value: an expression, a result of a call
// (index >= 0), or the keys or elements of a range.
type assignment struct {
	node  *funcNode
	pkg   *typedPkg
	expr  ast.Expr
	index int
	rng   bool
	key   bool
	why   string
}

// newWalker indexes every repository package the listing type-checked: each function body, the
// body that declares each local, every assignment to a variable or a field of a function type,
// a *nats.Conn or a container of them, each variable whose address is taken, and each named type.
func newWalker(l *listing) *walker {
	w := &walker{
		l:       l,
		repo:    map[*types.Package]*typedPkg{},
		decls:   map[*types.Func]*funcNode{},
		lits:    map[litKey]*funcNode{},
		declOf:  map[*types.Var]*funcNode{},
		assigns: map[*types.Var][]assignment{},
		addr:    map[*types.Var]bool{},
		impls:   map[*types.Func][]*types.Func{},
		envs:    map[string]*env{},
		walks:   map[walkKey]*walkNode{},
		onStack: map[*funcNode]int{},
		memo:    map[resKey]resolved{},
		active:  map[resKey]int{},
		cut:     math.MaxInt,
		funcIDs: map[*types.Func]int{},
	}
	ids := slices.Sorted(maps.Keys(l.typed))
	for _, id := range ids {
		if t := l.typed[id]; t.types != nil {
			w.repo[t.types] = t
		}
	}
	for _, id := range ids {
		if t := l.typed[id]; t.types != nil {
			for _, f := range t.files {
				w.index(t, f)
			}
		}
	}
	return w
}

func (w *walker) inRepo(pkg *types.Package) bool { return pkg != nil && w.repo[pkg] != nil }

func (w *walker) newNode(t *typedPkg, outer *funcNode) *funcNode {
	w.nodes++
	return &funcNode{id: w.nodes, pkg: t, outer: outer}
}

func (w *walker) index(t *typedPkg, f *ast.File) {
	info := t.info
	var funcs []*funcNode
	var stack []ast.Node
	current := func() *funcNode {
		if len(funcs) == 0 {
			return nil
		}
		return funcs[len(funcs)-1]
	}
	ast.Inspect(f, func(n ast.Node) bool {
		if n == nil {
			switch stack[len(stack)-1].(type) {
			case *ast.FuncDecl, *ast.FuncLit:
				funcs = funcs[:len(funcs)-1]
			}
			stack = stack[:len(stack)-1]
			return false
		}
		stack = append(stack, n)
		cur := current()
		switch x := n.(type) {
		case *ast.FuncDecl:
			node := w.newNode(t, nil)
			node.decl, node.body = x, x.Body
			if fn, ok := info.Defs[x.Name].(*types.Func); ok {
				node.sig, _ = fn.Type().(*types.Signature)
				if x.Body != nil {
					w.decls[fn] = node
				}
			}
			funcs = append(funcs, node)
		case *ast.FuncLit:
			node := w.newNode(t, cur)
			node.lit, node.body = x, x.Body
			node.sig, _ = info.TypeOf(x).(*types.Signature)
			w.lits[litKey{t, x}] = node
			funcs = append(funcs, node)
		case *ast.ReturnStmt:
			if cur != nil {
				cur.returns = append(cur.returns, x)
			}
		case *ast.Ident:
			if v, ok := info.Defs[x].(*types.Var); ok && !v.IsField() && cur != nil {
				w.declOf[v] = cur
			}
		case *ast.AssignStmt:
			if x.Tok != token.ASSIGN && x.Tok != token.DEFINE {
				break
			}
			for i, lhs := range x.Lhs {
				v := w.target(info, lhs)
				if v == nil || !indexed(v.Type()) {
					continue
				}
				a := assignment{node: cur, pkg: t, index: -1}
				if len(x.Lhs) == len(x.Rhs) {
					a.expr = x.Rhs[i]
				} else if call, ok := ast.Unparen(x.Rhs[0]).(*ast.CallExpr); ok {
					a.expr, a.index = call, i
				} else {
					a.why = fmt.Sprintf("%s gets its value from a comma-ok form", v.Name())
				}
				w.assigns[v] = append(w.assigns[v], a)
			}
		case *ast.ValueSpec:
			for i, name := range x.Names {
				v, ok := info.Defs[name].(*types.Var)
				if !ok || !indexed(v.Type()) || len(x.Values) == 0 {
					continue
				}
				a := assignment{node: cur, pkg: t, index: -1}
				if len(x.Values) == len(x.Names) {
					a.expr = x.Values[i]
				} else if call, ok := ast.Unparen(x.Values[0]).(*ast.CallExpr); ok {
					a.expr, a.index = call, i
				} else {
					a.why = fmt.Sprintf("%s gets its value from a comma-ok form", v.Name())
				}
				w.assigns[v] = append(w.assigns[v], a)
			}
		case *ast.RangeStmt:
			for _, target := range []struct {
				expr ast.Expr
				key  bool
			}{{x.Key, true}, {x.Value, false}} {
				if target.expr == nil {
					continue
				}
				if v := w.target(info, target.expr); v != nil && indexed(v.Type()) {
					w.assigns[v] = append(w.assigns[v], assignment{node: cur, pkg: t, expr: x.X, index: -1, rng: true, key: target.key})
				}
			}
		case *ast.CompositeLit:
			st, ok := derefType(info.TypeOf(x)).Underlying().(*types.Struct)
			if !ok {
				break
			}
			for i, elt := range x.Elts {
				var field *types.Var
				val := elt
				if kv, ok := elt.(*ast.KeyValueExpr); ok {
					if id, ok := kv.Key.(*ast.Ident); ok {
						field, _ = info.Uses[id].(*types.Var)
					}
					val = kv.Value
				} else if i < st.NumFields() {
					field = st.Field(i)
				}
				if field != nil && indexed(field.Type()) {
					field = field.Origin()
					w.assigns[field] = append(w.assigns[field], assignment{node: cur, pkg: t, expr: val, index: -1})
				}
			}
		case *ast.UnaryExpr:
			if x.Op == token.AND {
				if v := w.target(info, x.X); v != nil {
					w.addr[v] = true
				}
			}
		case *ast.SelectorExpr:
			// A pointer method called on an addressable variable takes its address.
			if sel := info.Selections[x]; sel != nil && sel.Kind() == types.MethodVal {
				if recv := sel.Obj().Type().(*types.Signature).Recv(); recv != nil {
					if _, pointer := recv.Type().(*types.Pointer); pointer {
						if _, already := info.TypeOf(x.X).(*types.Pointer); !already {
							if v := w.target(info, x.X); v != nil {
								w.addr[v] = true
							}
						}
					}
				}
			}
		case *ast.TypeSpec:
			if tn, ok := info.Defs[x.Name].(*types.TypeName); ok && !tn.IsAlias() {
				if named, ok := tn.Type().(*types.Named); ok && !types.IsInterface(named) {
					w.named = append(w.named, named)
				}
			}
		}
		return true
	})
}

// target is the variable or field an assignment's left side or an & names.
func (w *walker) target(info *types.Info, expr ast.Expr) *types.Var {
	switch x := ast.Unparen(expr).(type) {
	case *ast.Ident:
		if v, ok := info.Defs[x].(*types.Var); ok {
			return v
		}
		if v, ok := info.Uses[x].(*types.Var); ok {
			return v.Origin()
		}
	case *ast.SelectorExpr:
		if sel := info.Selections[x]; sel != nil {
			if sel.Kind() == types.FieldVal {
				return sel.Obj().(*types.Var).Origin()
			}
			return nil
		}
		if v, ok := info.Uses[x.Sel].(*types.Var); ok {
			return v.Origin()
		}
	}
	return nil
}

// tracked reports whether a value of the type is one the resolver follows: a function, or a
// *nats.Conn.
func tracked(t types.Type) bool {
	if t == nil {
		return false
	}
	if _, ok := t.Underlying().(*types.Signature); ok {
		return true
	}
	return isNATSConn(t)
}

// indexed reports whether the assignments of a variable of the type are kept: a tracked type, or a
// slice, array or map of one.
func indexed(t types.Type) bool {
	if tracked(t) {
		return true
	}
	switch u := t.Underlying().(type) {
	case *types.Slice:
		return tracked(u.Elem())
	case *types.Array:
		return tracked(u.Elem())
	case *types.Map:
		return tracked(u.Elem())
	}
	return false
}

func isNATSConn(t types.Type) bool {
	p, ok := types.Unalias(t).(*types.Pointer)
	if !ok {
		return false
	}
	n, ok := types.Unalias(p.Elem()).(*types.Named)
	return ok && n.Obj().Pkg() != nil && n.Obj().Pkg().Path() == natsPath && n.Obj().Name() == "Conn"
}

func derefType(t types.Type) types.Type {
	if t == nil {
		return types.Typ[types.Invalid]
	}
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		return p.Elem()
	}
	return t
}
