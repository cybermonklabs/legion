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
	entry      bool
}

func (a *analysis) newMentions() *mentions {
	return &mentions{own: a.p.Own, refs: map[string]bool{}, names: map[token.Pos]string{}}
}

func (a *analysis) mentions(root ast.Node) *mentions {
	m := a.newMentions()
	a.mention(m, root, nil)
	return m
}

// mention reads the names of a part of a declaration into m, without the body where one is given.
func (a *analysis) mention(m *mentions, root ast.Node, without *ast.BlockStmt) {
	ast.Inspect(root, func(n ast.Node) bool {
		if body, ok := n.(*ast.BlockStmt); ok && body == without {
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
}

func (m *mentions) object(obj types.Object) {
	if field, ok := obj.(*types.Var); ok && field.IsField() && field.Name() == "Entry" && field.Pkg() != nil && field.Pkg().Path() == "runtime" {
		m.entry = true
	}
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
