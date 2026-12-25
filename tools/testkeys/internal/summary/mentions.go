package summary

import (
	"go/ast"
	"go/token"
	"go/types"
)

type mentions struct {
	own        func(path string) bool
	refs       map[string]bool
	names      map[token.Pos]string
	unresolved string
}

func (a *analysis) newMentions() *mentions {
	return &mentions{own: a.p.Own, refs: map[string]bool{}, names: map[token.Pos]string{}}
}

func (a *analysis) mentions(root ast.Node) *mentions {
	m := a.newMentions()
	ast.Inspect(root, func(n ast.Node) bool {
		if sel, ok := n.(*ast.SelectorExpr); ok && a.isC(sel.X) {
			return false
		}
		id, ok := n.(*ast.Ident)
		if !ok {
			return true
		}
		def, isDef := a.p.Info.Defs[id]
		use := a.p.Info.Uses[id]
		if !isDef && use == nil {
			m.unresolved = id.Name
		}
		for _, obj := range []types.Object{def, use} {
			m.object(obj)
			m.names[id.Pos()] += name(obj)
		}
		return true
	})
	return m
}

func (a *analysis) isC(x ast.Expr) bool {
	id, ok := x.(*ast.Ident)
	if !ok {
		return false
	}
	p, ok := a.p.Info.Uses[id].(*types.PkgName)
	return ok && p.Imported().Path() == "C"
}

func (m *mentions) object(obj types.Object) {
	if id := declID(obj); id != "" && m.own(obj.Pkg().Path()) {
		m.refs[id] = true
	}
}

func declID(obj types.Object) string {
	if obj == nil || obj.Pkg() == nil {
		return ""
	}
	if fn, ok := obj.(*types.Func); ok && fn.Signature().Recv() != nil {
		t := types.Unalias(fn.Origin().Signature().Recv().Type())
		if p, ok := t.(*types.Pointer); ok {
			t = types.Unalias(p.Elem())
		}
		named, ok := t.(*types.Named)
		if !ok || types.IsInterface(named) {
			return ""
		}
		return obj.Pkg().Path() + ".(" + named.Obj().Name() + ")." + fn.Name()
	}
	if _, isFunc := obj.(*types.Func); isFunc && obj.Name() == "init" || obj.Parent() != obj.Pkg().Scope() {
		return ""
	}
	return obj.Pkg().Path() + "." + obj.Name()
}

func name(obj types.Object) string {
	switch obj := obj.(type) {
	case nil:
		return ""
	case *types.PkgName:
		return "package " + obj.Imported().Path()
	case *types.Func:
		return obj.FullName()
	}
	return declID(obj)
}
