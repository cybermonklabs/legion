package main

import (
	"fmt"
	"go/ast"
	"path"
	"sort"
	"strings"
)

var (
	clockFuncs = map[string]bool{"Now": true, "Since": true, "Until": true}
	testwaitDl = map[string]bool{"Remaining": true, "Context": true, "Margin": true}
)

// A call record's flag kinds, which its flag spells before any ":" and value.
const (
	flagOwn       = "own:a"
	flagDeadline  = "deadline"
	flagNone      = "-"
	flagAmbiguous = "ambiguous"
)

// wrappers are the package's helpers (P6).
func (pk *pkgIndex) wrappers() []*funcDecl {
	var ws []*funcDecl
	for _, list := range pk.funcs {
		for _, fd := range list {
			if fd.wrapper {
				ws = append(ws, fd)
			}
		}
	}
	return ws
}

func printWrappers(dirs []string, pkgs map[string]*pkgIndex) {
	n := 0
	for _, d := range dirs {
		ws := pkgs[d].wrappers()
		sort.Slice(ws, func(i, j int) bool {
			if ws[i].f.path != ws[j].f.path {
				return ws[i].f.path < ws[j].f.path
			}
			return ws[i].fd.Pos() < ws[j].fd.Pos()
		})
		for _, w := range ws {
			fmt.Printf("%s\t%s\t%s:%d\t%s\n", strings.TrimPrefix(d, envoyPrefix), w.qual(),
				path.Base(w.f.path), w.f.tf.Line(w.fd.Pos()), strings.Join(w.durNames, ","))
			n++
		}
	}
	fmt.Printf("# counts wrappers=%d\n", n)
}

func anyWrapper(ds []*funcDecl) bool {
	for _, d := range ds {
		if d.wrapper {
			return true
		}
	}
	return false
}

func quals(ds []*funcDecl, onlyWrappers bool) []string {
	var q []string
	for _, d := range ds {
		if !onlyWrappers || d.wrapper {
			q = append(q, d.qual())
		}
	}
	return q
}

func (pk *pkgIndex) resolve(f *srcFile, call *ast.CallExpr) (*funcDecl, []*funcDecl) {
	switch fn := unwrapCallee(call.Fun).(type) {
	case *ast.Ident:
		if fn.Obj != nil && fn.Obj.Kind != ast.Fun {
			return nil, nil
		}
		var cands []*funcDecl
		for _, d := range pk.funcs[fn.Name] {
			if d.recv == "" && d.pkgName == f.pkgName {
				cands = append(cands, d)
			}
		}
		if !anyWrapper(cands) {
			return nil, nil
		}
		if len(cands) == 1 {
			return cands[0], nil
		}
		return nil, cands
	case *ast.SelectorExpr:
		if pk.isPackage(fn.X) {
			return nil, nil
		}
		var cands []*funcDecl
		for _, d := range pk.funcs[fn.Sel.Name] {
			if d.recv != "" {
				cands = append(cands, d)
			}
		}
		if !anyWrapper(cands) {
			return nil, nil
		}
		if len(cands) == 1 {
			return cands[0], nil
		}
		if t := pk.typeOf(fn.X, 0); t != nil {
			if d := pk.method(baseName(t), fn.Sel.Name, 0); d != nil && d.wrapper {
				return d, nil
			}
			return nil, nil
		}
		return nil, cands
	}
	return nil, nil
}

func (pk *pkgIndex) calls(f *srcFile) []entry {
	var out []entry
	var stack []ast.Node
	ast.Inspect(f.ast, func(n ast.Node) bool {
		if n == nil {
			stack = stack[:len(stack)-1]
			return true
		}
		stack = append(stack, n)
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		w, cands := pk.resolve(f, call)
		if w == nil && cands == nil {
			return true
		}
		e := entry{file: f.path, line: f.tf.Line(call.Pos()), kind: kindCall, col: f.tf.Position(call.Pos()).Column}
		e.text = clean(f.lines[e.line-1])
		if w == nil {
			e.ids = quals(cands, true)
			e.flagKind = flagAmbiguous
			e.flag = flagAmbiguous + ":" + strings.Join(quals(cands, false), ",")
			out = append(out, e)
			return true
		}
		e.ids = []string{w.qual()}
		args := spanArgs(call, w)
		e.flagKind, e.flag = pk.ownSpan(stack, args)
		if f.tf.Line(call.Lparen) != f.tf.Line(call.Rparen) && len(args) > 0 {
			var parts []string
			for _, a := range args {
				parts = append(parts, collapse(f.src[f.tf.Offset(a.Pos()):f.tf.Offset(a.End())]))
			}
			e.text += " [span: " + strings.Join(parts, "; ") + "]"
		}
		out = append(out, e)
		return true
	})
	return out
}

func spanArgs(call *ast.CallExpr, w *funcDecl) []ast.Expr {
	var args []ast.Expr
	for _, p := range w.durPos {
		if p < len(call.Args) {
			args = append(args, call.Args[p])
		}
	}
	return args
}

func (pk *pkgIndex) markWrappers() {
	for _, list := range pk.funcs {
		for _, fd := range list {
			f, body := fd.f, fd.fd.Body
			if !f.scope || len(fd.durPos) == 0 || body == nil {
				continue
			}
			for l := f.tf.Line(body.Lbrace); l <= f.tf.Line(body.Rbrace) && l <= len(f.ids); l++ {
				for _, id := range f.ids[l-1] {
					if id != "OLD" {
						fd.wrapper = true
						break
					}
				}
			}
		}
	}
}

// ownSpan is a resolved call's flag kind and flag.
func (pk *pkgIndex) ownSpan(stack []ast.Node, args []ast.Expr) (string, string) {
	var encl *ast.FuncDecl
	for _, n := range stack {
		if fd, ok := n.(*ast.FuncDecl); ok {
			encl = fd
			break
		}
	}
	objs := pk.clockObjects(encl)
	for _, a := range args {
		if s := clockIn(a, objs); s != "" {
			return flagOwn, flagOwn + ":" + s
		}
	}
	for _, a := range args {
		if s := deadlineIn(a); s != "" {
			return flagDeadline, flagDeadline + ":" + s
		}
	}
	return flagNone, flagNone
}

func hasClockCall(e ast.Node) bool {
	found := false
	ast.Inspect(e, func(n ast.Node) bool {
		if c, ok := n.(*ast.CallExpr); ok && timeSel(c.Fun, clockFuncs) {
			found = true
		}
		return !found
	})
	return found
}

func (pk *pkgIndex) clockObjects(fd *ast.FuncDecl) map[*ast.Object]bool {
	if fd == nil {
		return nil
	}
	if m, ok := pk.clockCache[fd]; ok {
		return m
	}
	m := map[*ast.Object]bool{}
	mark := func(lhs ast.Expr, rhs ast.Expr) {
		if id, ok := lhs.(*ast.Ident); ok && id.Obj != nil && rhs != nil && hasClockCall(rhs) {
			m[id.Obj] = true
		}
	}
	ast.Inspect(fd, func(n ast.Node) bool {
		switch s := n.(type) {
		case *ast.AssignStmt:
			for i, l := range s.Lhs {
				if len(s.Lhs) == len(s.Rhs) {
					mark(l, s.Rhs[i])
				} else if len(s.Rhs) == 1 {
					mark(l, s.Rhs[0])
				}
			}
		case *ast.ValueSpec:
			for i, nm := range s.Names {
				if len(s.Names) == len(s.Values) {
					mark(nm, s.Values[i])
				} else if len(s.Values) == 1 {
					mark(nm, s.Values[0])
				}
			}
		}
		return true
	})
	pk.clockCache[fd] = m
	return m
}

func clockIn(a ast.Expr, objs map[*ast.Object]bool) string {
	found := ""
	inspectNoSel(a, func(n ast.Node) bool {
		if found != "" {
			return false
		}
		switch x := n.(type) {
		case *ast.CallExpr:
			if timeSel(x.Fun, clockFuncs) {
				found = "time." + x.Fun.(*ast.SelectorExpr).Sel.Name
				return false
			}
		case *ast.Ident:
			if x.Obj != nil && objs[x.Obj] {
				found = x.Name
				return false
			}
		}
		return true
	})
	return found
}

func deadlineIn(a ast.Expr) string {
	found := ""
	ast.Inspect(a, func(n ast.Node) bool {
		if found != "" {
			return false
		}
		s, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		if s.Sel.Name == "Deadline" {
			switch x := s.X.(type) {
			case *ast.Ident:
				if x.Name == "t" {
					found = "t.Deadline"
				}
			case *ast.SelectorExpr:
				if x.Sel.Name == "t" {
					found = "t.Deadline"
				}
			}
		}
		if x, ok := s.X.(*ast.Ident); ok && x.Name == "testwait" && x.Obj == nil && testwaitDl[s.Sel.Name] {
			found = "testwait." + s.Sel.Name
		}
		return found == ""
	})
	return found
}
