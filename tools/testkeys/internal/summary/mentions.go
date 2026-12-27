package summary

import (
	"go/ast"
	"go/token"
	"go/types"
	"strings"
)

type mentions struct {
	own        func(path string) bool
	refs       map[string]bool
	names      map[token.Pos]string
	unresolved string
	below      bool
}

func (a *analysis) newMentions() *mentions {
	return &mentions{own: a.p.Own, refs: map[string]bool{}, names: map[token.Pos]string{}}
}

func (a *analysis) mentions(root ast.Node) *mentions {
	m := a.newMentions()
	a.mention(m, root, nil, nil)
	return m
}

// mention reads the names of a part of a declaration into m: it leaves out the subtree of each
// node of skip, and the declaration of each identifier of unref, whose name it hashes all the
// same. A name is unref where another node of the summary holds what the walk reaches through it.
func (a *analysis) mention(m *mentions, root ast.Node, skip map[ast.Node]bool, unref map[*ast.Ident]bool) {
	ast.Inspect(root, func(n ast.Node) bool {
		if skip[n] {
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
			if !unref[id] {
				m.object(obj)
			}
			m.names[id.Pos()] += name(obj)
		}
		return true
	})
}

func (m *mentions) object(obj types.Object) {
	m.below = m.below || goesBelow(obj)
	if id := declID(obj); id != "" && m.own(obj.Pkg().Path()) {
		m.refs[id] = true
	}
}

// goesBelow says whether a function can look at a file with no word to Go's test logger, which hears of what the os
// package does: it starts a program, or it is of a package of system calls and takes a name or the number of a call.
func goesBelow(obj types.Object) bool {
	fn, ok := obj.(*types.Func)
	if !ok || fn.Pkg() == nil {
		return false
	}
	switch fn.Pkg().Path() {
	case "os":
		return fn.Name() == "StartProcess"
	case "os/exec":
		return true
	case "syscall", "golang.org/x/sys/unix":
		for param := range fn.Signature().Params().Variables() {
			if types.Identical(param.Type(), types.Typ[types.String]) {
				return true
			}
		}
		return strings.Contains(fn.Name(), "Syscall")
	}
	return false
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
