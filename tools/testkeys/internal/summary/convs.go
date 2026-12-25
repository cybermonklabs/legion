package summary

import (
	"go/ast"
	"go/token"
	"go/types"
)

type convs struct {
	w   *walker
	sig *types.Signature
}

func (c *convs) assign(lhs, rhs types.Type) {
	if lhs == nil || rhs == nil || !types.IsInterface(lhs) || abstract(rhs) {
		return
	}
	namedIn(rhs, func(ref string) { c.w.cur.iface[ref] = true })
}

func (c *convs) funcDecl(d *ast.FuncDecl, fn *types.Func) {
	if d.Body == nil {
		return
	}
	c.sig = fn.Signature()
	c.stmt(d.Body)
	c.sig = nil
}

func (c *convs) valueSpec(spec *ast.ValueSpec, value int) {
	var lhs types.Type
	if spec.Type != nil {
		lhs = c.w.info.Types[spec.Type].Type
	}
	switch {
	case len(spec.Values) == len(spec.Names):
		if value < 0 {
			for _, v := range spec.Values {
				c.assign(lhs, c.expr(v))
			}
			return
		}
		c.assign(lhs, c.expr(spec.Values[value]))
	case len(spec.Values) == 1:
		tuple := c.exprN(spec.Values[0])
		for i := range spec.Names {
			c.assign(lhs, extract(tuple, i))
		}
	}
}

func extract(t types.Type, i int) types.Type {
	if tuple, ok := t.(*types.Tuple); ok && i < tuple.Len() {
		return tuple.At(i).Type()
	}
	return nil
}

func (c *convs) exprN(e ast.Expr) types.Type {
	typ := c.w.info.Types[e].Type
	switch e := e.(type) {
	case *ast.ParenExpr:
		return c.exprN(e.X)
	case *ast.CallExpr:
		if sig := underlyingOf[*types.Signature](c.expr(e.Fun)); sig != nil {
			c.call(sig, e.Args, e.Ellipsis.IsValid())
		}
	case *ast.IndexExpr:
		x := c.expr(e.X)
		if m := underlyingOf[*types.Map](x); m != nil {
			c.assign(m.Key(), c.expr(e.Index))
		}
	case *ast.TypeAssertExpr:
		c.expr(e.X)
	case *ast.UnaryExpr:
		c.expr(e.X)
	}
	return typ
}

func (c *convs) call(sig *types.Signature, args []ast.Expr, dots bool) {
	if len(args) == 0 {
		return
	}
	params := sig.Params()
	if dots {
		for i, arg := range args {
			if i < params.Len() {
				c.assign(params.At(i).Type(), c.expr(arg))
			} else {
				c.expr(arg)
			}
		}
		return
	}
	argtypes := c.argTypes(args)
	for i, t := range argtypes {
		switch {
		case sig.Variadic() && i >= params.Len()-1:
			if s, ok := params.At(params.Len() - 1).Type().Underlying().(*types.Slice); ok {
				c.assign(s.Elem(), t)
			}
		case i < params.Len():
			c.assign(params.At(i).Type(), t)
		}
	}
}

func (c *convs) argTypes(args []ast.Expr) []types.Type {
	if len(args) == 1 {
		if tuple, ok := c.w.info.Types[args[0]].Type.(*types.Tuple); ok {
			c.expr(args[0])
			out := make([]types.Type, tuple.Len())
			for i := range tuple.Len() {
				out[i] = tuple.At(i).Type()
			}
			return out
		}
	}
	out := make([]types.Type, len(args))
	for i, arg := range args {
		out[i] = c.expr(arg)
	}
	return out
}

func (c *convs) builtin(b *types.Builtin, sig *types.Signature, args []ast.Expr, dots bool) {
	switch b.Name() {
	case "make", "new":
		for i, arg := range args {
			if i == 0 && c.w.info.Types[arg].IsType() {
				continue
			}
			c.expr(arg)
		}
	case "append":
		if dots || len(args) == 0 {
			for _, arg := range args {
				c.expr(arg)
			}
			return
		}
		argtypes := c.argTypes(args)
		if s := underlyingOf[*types.Slice](argtypes[0]); s != nil {
			for _, t := range argtypes[1:] {
				c.assign(s.Elem(), t)
			}
		}
	case "delete":
		argtypes := c.argTypes(args)
		if len(argtypes) == 2 {
			if m := underlyingOf[*types.Map](argtypes[0]); m != nil {
				c.assign(m.Key(), argtypes[1])
			}
		}
	default:
		if sig != nil {
			c.call(sig, args, dots)
		} else {
			for _, arg := range args {
				c.expr(arg)
			}
		}
	}
}

func (c *convs) compare(x, y types.Type) {
	if x == nil || y == nil {
		return
	}
	if types.AssignableTo(x, y) {
		c.assign(y, x)
	} else if types.AssignableTo(y, x) {
		c.assign(x, y)
	}
}

func (c *convs) expr(e ast.Expr) types.Type {
	if e == nil {
		return nil
	}
	tv := c.w.info.Types[e]
	if tv.Value != nil {
		return tv.Type
	}
	switch e := e.(type) {
	case *ast.Ident:
		if tv.Type != nil {
			return tv.Type
		}
		if obj := c.w.info.Uses[e]; obj != nil {
			return obj.Type()
		}
		return nil
	case *ast.Ellipsis:
		c.expr(e.Elt)
	case *ast.FuncLit:
		saved, savedSig := c.w.cur, c.sig
		if s := c.w.subs[e]; s != nil {
			c.w.cur = s
		}
		c.sig, _ = tv.Type.(*types.Signature)
		c.stmt(e.Body)
		c.w.cur, c.sig = saved, savedSig
	case *ast.CompositeLit:
		c.compositeLit(e, tv.Type)
	case *ast.ParenExpr:
		return c.expr(e.X)
	case *ast.SelectorExpr:
		if sel := c.w.info.Selections[e]; sel != nil {
			if sel.Kind() != types.MethodExpr {
				c.expr(e.X)
			}
		} else if tv.Type == nil {
			if obj := c.w.info.Uses[e.Sel]; obj != nil {
				return obj.Type()
			}
		}
	case *ast.IndexExpr:
		if !c.instance(e.X) {
			x := c.expr(e.X)
			i := c.expr(e.Index)
			if m := underlyingOf[*types.Map](x); m != nil {
				c.assign(m.Key(), i)
			}
		}
	case *ast.SliceExpr:
		c.expr(e.X)
		c.expr(e.Low)
		c.expr(e.High)
		c.expr(e.Max)
	case *ast.TypeAssertExpr:
		c.expr(e.X)
	case *ast.CallExpr:
		c.callExpr(e)
	case *ast.StarExpr:
		c.expr(e.X)
	case *ast.UnaryExpr:
		c.expr(e.X)
	case *ast.BinaryExpr:
		x, y := c.expr(e.X), c.expr(e.Y)
		if e.Op == token.EQL || e.Op == token.NEQ {
			c.compare(x, y)
		}
	case *ast.KeyValueExpr:
		c.expr(e.Key)
		c.expr(e.Value)
	}
	return tv.Type
}

func (c *convs) callExpr(e *ast.CallExpr) {
	if fun := c.w.info.Types[e.Fun]; fun.IsType() {
		if len(e.Args) == 1 {
			c.assign(fun.Type, c.expr(e.Args[0]))
		}
		return
	}
	if id, ok := ast.Unparen(e.Fun).(*ast.Ident); ok {
		if b, ok := c.w.info.Uses[id].(*types.Builtin); ok {
			sig, _ := c.w.info.Types[id].Type.(*types.Signature)
			c.builtin(b, sig, e.Args, e.Ellipsis.IsValid())
			return
		}
	}
	if s, ok := ast.Unparen(e.Fun).(*ast.SelectorExpr); ok {
		if b, ok := c.w.info.Uses[s.Sel].(*types.Builtin); ok {
			sig, _ := c.w.info.Types[e.Fun].Type.(*types.Signature)
			c.builtin(b, sig, e.Args, e.Ellipsis.IsValid())
			return
		}
	}
	if sig := underlyingOf[*types.Signature](c.expr(e.Fun)); sig != nil {
		c.call(sig, e.Args, e.Ellipsis.IsValid())
		return
	}
	for _, arg := range e.Args {
		c.expr(arg)
	}
}

func (c *convs) compositeLit(e *ast.CompositeLit, t types.Type) {
	if p, ok := types.Unalias(t).(*types.Pointer); ok {
		t = p.Elem()
	}
	var under types.Type
	if t != nil {
		under = coreUnder(t)
	}
	for i, elt := range e.Elts {
		kv, keyed := elt.(*ast.KeyValueExpr)
		switch u := under.(type) {
		case *types.Struct:
			if keyed {
				if id, ok := kv.Key.(*ast.Ident); ok {
					if obj := c.w.info.Uses[id]; obj != nil {
						c.assign(obj.Type(), c.expr(kv.Value))
						continue
					}
				}
				c.expr(kv.Value)
			} else if i < u.NumFields() {
				c.assign(u.Field(i).Type(), c.expr(elt))
			}
		case *types.Map:
			if keyed {
				c.assign(u.Key(), c.expr(kv.Key))
				c.assign(u.Elem(), c.expr(kv.Value))
			} else {
				c.expr(elt)
			}
		case *types.Slice:
			c.element(u.Elem(), elt)
		case *types.Array:
			c.element(u.Elem(), elt)
		default:
			c.expr(elt)
		}
	}
}

func (c *convs) element(elem types.Type, elt ast.Expr) {
	if kv, ok := elt.(*ast.KeyValueExpr); ok {
		c.expr(kv.Key)
		elt = kv.Value
	}
	c.assign(elem, c.expr(elt))
}

func (c *convs) instance(e ast.Expr) bool {
	var id *ast.Ident
	switch x := e.(type) {
	case *ast.Ident:
		id = x
	case *ast.SelectorExpr:
		id = x.Sel
	default:
		return false
	}
	_, ok := c.w.info.Instances[id]
	return ok
}

func (c *convs) stmt(s ast.Stmt) {
	switch s := s.(type) {
	case *ast.DeclStmt:
		if d, ok := s.Decl.(*ast.GenDecl); ok && d.Tok == token.VAR {
			for _, spec := range d.Specs {
				c.valueSpec(spec.(*ast.ValueSpec), -1)
			}
		}
	case *ast.LabeledStmt:
		c.stmt(s.Stmt)
	case *ast.ExprStmt:
		c.expr(s.X)
	case *ast.SendStmt:
		ch, val := c.expr(s.Chan), c.expr(s.Value)
		if ch := underlyingOf[*types.Chan](ch); ch != nil {
			c.assign(ch.Elem(), val)
		}
	case *ast.IncDecStmt:
		c.expr(s.X)
	case *ast.AssignStmt:
		c.assignStmt(s)
	case *ast.GoStmt:
		c.expr(s.Call)
	case *ast.DeferStmt:
		c.expr(s.Call)
	case *ast.ReturnStmt:
		c.returnStmt(s)
	case *ast.SelectStmt:
		c.stmt(s.Body)
	case *ast.BlockStmt:
		for _, s := range s.List {
			c.stmt(s)
		}
	case *ast.IfStmt:
		c.stmt(s.Init)
		c.expr(s.Cond)
		c.stmt(s.Body)
		c.stmt(s.Else)
	case *ast.SwitchStmt:
		c.stmt(s.Init)
		tag := types.Type(types.Typ[types.UntypedBool])
		if s.Tag != nil {
			tag = c.expr(s.Tag)
		}
		for _, cc := range s.Body.List {
			cc := cc.(*ast.CaseClause)
			for _, cond := range cc.List {
				c.compare(tag, c.expr(cond))
			}
			for _, s := range cc.Body {
				c.stmt(s)
			}
		}
	case *ast.TypeSwitchStmt:
		c.stmt(s.Init)
		c.stmt(s.Assign)
		for _, cc := range s.Body.List {
			for _, s := range cc.(*ast.CaseClause).Body {
				c.stmt(s)
			}
		}
	case *ast.CommClause:
		c.stmt(s.Comm)
		for _, s := range s.Body {
			c.stmt(s)
		}
	case *ast.ForStmt:
		c.stmt(s.Init)
		c.expr(s.Cond)
		c.stmt(s.Post)
		c.stmt(s.Body)
	case *ast.RangeStmt:
		c.rangeStmt(s)
	}
}

func (c *convs) assignStmt(s *ast.AssignStmt) {
	if s.Tok != token.ASSIGN && s.Tok != token.DEFINE {
		c.expr(s.Lhs[0])
		c.expr(s.Rhs[0])
		return
	}
	var tuple types.Type
	if len(s.Lhs) != len(s.Rhs) {
		tuple = c.exprN(s.Rhs[0])
	}
	for i, l := range s.Lhs {
		var rhs types.Type
		if tuple == nil {
			rhs = c.expr(s.Rhs[i])
		} else {
			rhs = extract(tuple, i)
		}
		var lhs types.Type
		if id, ok := l.(*ast.Ident); ok {
			if id.Name == "_" {
				continue
			}
			if obj := c.w.info.Defs[id]; obj != nil {
				lhs = obj.Type()
			}
		}
		if lhs == nil {
			lhs = c.expr(l)
		}
		c.assign(lhs, rhs)
	}
}

func (c *convs) returnStmt(s *ast.ReturnStmt) {
	if c.sig == nil {
		for _, r := range s.Results {
			c.expr(r)
		}
		return
	}
	results := c.sig.Results()
	switch len(s.Results) {
	case results.Len():
		for i, r := range s.Results {
			c.assign(results.At(i).Type(), c.expr(r))
		}
	case 1:
		tuple := c.exprN(s.Results[0])
		for i := range results.Len() {
			c.assign(results.At(i).Type(), extract(tuple, i))
		}
	}
}

func (c *convs) rangeStmt(s *ast.RangeStmt) {
	x := c.expr(s.X)
	if s.Tok == token.ASSIGN && x != nil {
		var key, value types.Type
		switch u := coreUnder(x).(type) {
		case *types.Chan:
			key = u.Elem()
		case *types.Map:
			key, value = u.Key(), u.Elem()
		case *types.Slice:
			value = u.Elem()
		case *types.Array:
			value = u.Elem()
		case *types.Pointer:
			if a, ok := coreUnder(u.Elem()).(*types.Array); ok {
				value = a.Elem()
			}
		}
		if s.Key != nil {
			c.assign(c.expr(s.Key), key)
		}
		if s.Value != nil {
			c.assign(c.expr(s.Value), value)
		}
	}
	c.stmt(s.Body)
}

func coreUnder(t types.Type) types.Type {
	tp, ok := types.Unalias(t).(*types.TypeParam)
	if !ok {
		return t.Underlying()
	}
	iface, ok := tp.Constraint().Underlying().(*types.Interface)
	if !ok {
		return nil
	}
	var core types.Type
	for i := range iface.NumEmbeddeds() {
		union, ok := iface.EmbeddedType(i).(*types.Union)
		if !ok {
			continue
		}
		for j := range union.Len() {
			u := union.Term(j).Type().Underlying()
			if core == nil {
				core = u
			} else if !types.Identical(core, u) {
				return nil
			}
		}
	}
	return core
}

func underlyingOf[T types.Type](t types.Type) T {
	var zero T
	if t == nil {
		return zero
	}
	if u, ok := coreUnder(t).(T); ok {
		return u
	}
	return zero
}
