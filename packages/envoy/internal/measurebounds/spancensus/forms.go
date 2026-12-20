package main

import (
	"go/ast"
	"go/token"
	"sort"
	"strings"
)

var timeUnits = map[string]bool{"Nanosecond": true, "Microsecond": true, "Millisecond": true, "Second": true, "Minute": true, "Hour": true}

// durationNames are the directory-level constants and variables that name a
// duration: typed time.Duration, or valued with a duration expression.
func (pk *pkgIndex) durationNames() map[string]bool {
	names := map[string]bool{}
	for changed := true; changed; {
		changed = false
		for name, v := range pk.vars {
			if names[name] {
				continue
			}
			if isDuration(v.spec.Type) || len(v.spec.Values) == len(v.spec.Names) && pk.isDurationExpr(v.f, v.spec.Values[v.i], names, nil) {
				names[name] = true
				changed = true
			}
		}
	}
	return names
}

// isDurationExpr reports whether e is a duration expression: a
// time.<Unit>, a directory-level name of names or a local of locals, or
// arithmetic, a conversion to time.Duration, or min or max over one.
func (pk *pkgIndex) isDurationExpr(f *srcFile, e ast.Expr, names map[string]bool, locals map[*ast.Object]bool) bool {
	switch x := e.(type) {
	case *ast.ParenExpr:
		return pk.isDurationExpr(f, x.X, names, locals)
	case *ast.UnaryExpr:
		return x.Op == token.SUB && pk.isDurationExpr(f, x.X, names, locals)
	case *ast.BinaryExpr:
		switch x.Op {
		case token.ADD, token.SUB, token.MUL, token.QUO, token.REM:
			return pk.isDurationExpr(f, x.X, names, locals) || pk.isDurationExpr(f, x.Y, names, locals)
		}
	case *ast.CallExpr:
		id, builtin := x.Fun.(*ast.Ident)
		if !isDuration(x.Fun) && !(builtin && id.Obj == nil && (id.Name == "min" || id.Name == "max")) {
			return false
		}
		for _, a := range x.Args {
			if pk.isDurationExpr(f, a, names, locals) {
				return true
			}
		}
	case *ast.SelectorExpr, *ast.Ident:
		id, _ := pk.durationUse(f, x, names, locals)
		return id != ""
	}
	return false
}

// durationUse classifies one selector or identifier: F1 for a
// time.<Unit>, F2 for a local of locals, a directory-level name of names, or
// a selector of one on the directory's own package. name is the match as the
// source spells it.
func (pk *pkgIndex) durationUse(f *srcFile, n ast.Node, names map[string]bool, locals map[*ast.Object]bool) (id, name string) {
	switch x := n.(type) {
	case *ast.SelectorExpr:
		if timeSel(x, timeUnits) {
			return "F1", "time." + x.Sel.Name
		}
		if p, ok := x.X.(*ast.Ident); ok && p.Obj == nil && names[x.Sel.Name] && f.importPath(p.Name) == dirPath(f.dir) {
			return "F2", p.Name + "." + x.Sel.Name
		}
	case *ast.Ident:
		switch {
		case x.Obj == nil && names[x.Name], x.Obj != nil && locals[x.Obj]:
			return "F2", x.Name
		case x.Obj != nil && names[x.Name]:
			if v, ok := pk.vars[x.Name]; ok && v.spec == x.Obj.Decl {
				return "F2", x.Name
			}
		}
	}
	return "", ""
}

// durations calls use for each match of durationUse in n. The identifiers
// of defs, a method's name, an import's name and the keys of composite
// literals are no uses.
func (pk *pkgIndex) durations(f *srcFile, n ast.Node, names map[string]bool, locals map[*ast.Object]bool,
	defs map[*ast.Ident]bool, use func(pos token.Pos, id, name string)) {
	ast.Inspect(n, func(n ast.Node) bool {
		switch x := n.(type) {
		case *ast.GenDecl:
			return x.Tok != token.IMPORT
		case *ast.FuncDecl:
			if x.Body != nil {
				pk.durations(f, x.Body, names, locals, defs, use)
			}
			return false
		case *ast.KeyValueExpr:
			pk.durations(f, x.Value, names, locals, defs, use)
			return false
		case *ast.SelectorExpr:
			if id, name := pk.durationUse(f, x, names, locals); id != "" {
				use(x.Sel.Pos(), id, name)
				return false
			}
			pk.durations(f, x.X, names, locals, defs, use)
			return false
		case *ast.Ident:
			if id, name := pk.durationUse(f, x, names, locals); id != "" && !defs[x] {
				use(x.Pos(), id, name)
			}
			return false
		}
		return true
	})
}

// localDurations are the locals of a top-level declaration that name a
// duration, as durationNames reads directory-level names, and defs the
// identifiers that declare a local.
func (pk *pkgIndex) localDurations(f *srcFile, decl ast.Decl, names map[string]bool) (map[*ast.Object]bool, map[*ast.Ident]bool) {
	type binding struct {
		id    *ast.Ident
		typed bool
		value ast.Expr
	}
	var binds []binding
	defs := map[*ast.Ident]bool{}
	ast.Inspect(decl, func(n ast.Node) bool {
		switch s := n.(type) {
		case *ast.AssignStmt:
			if s.Tok != token.DEFINE {
				return true
			}
			for i, l := range s.Lhs {
				id, ok := l.(*ast.Ident)
				if !ok || id.Obj == nil || id.Obj.Decl != s {
					continue
				}
				defs[id] = true
				if len(s.Lhs) == len(s.Rhs) {
					binds = append(binds, binding{id: id, value: s.Rhs[i]})
				}
			}
		case *ast.ValueSpec:
			for i, id := range s.Names {
				defs[id] = true
				if v, ok := pk.vars[id.Name]; ok && v.spec == s {
					continue
				}
				b := binding{id: id, typed: isDuration(s.Type)}
				if len(s.Values) == len(s.Names) {
					b.value = s.Values[i]
				}
				binds = append(binds, b)
			}
		}
		return true
	})
	locals := map[*ast.Object]bool{}
	for changed := true; changed; {
		changed = false
		for _, b := range binds {
			if b.id.Obj == nil || locals[b.id.Obj] {
				continue
			}
			if b.typed || b.value != nil && pk.isDurationExpr(f, b.value, names, locals) {
				locals[b.id.Obj] = true
				changed = true
			}
		}
	}
	return locals, defs
}

// forms are the form records of f: each line that holds a time.<Unit> or a
// use of a named duration and that carries no pattern or call record.
func (pk *pkgIndex) forms(f *srcFile, names map[string]bool, taken map[int]bool) []entry {
	type lineForms struct {
		col   int
		ids   map[string]bool
		names []string
	}
	byLine := map[int]*lineForms{}
	for _, decl := range f.ast.Decls {
		locals, defs := pk.localDurations(f, decl, names)
		pk.durations(f, decl, names, locals, defs, func(pos token.Pos, id, name string) {
			p := f.tf.Position(pos)
			if taken[p.Line] {
				return
			}
			lf := byLine[p.Line]
			if lf == nil {
				lf = &lineForms{col: p.Column, ids: map[string]bool{}}
				byLine[p.Line] = lf
			}
			lf.col = min(lf.col, p.Column)
			lf.ids[id] = true
			for _, n := range lf.names {
				if n == name {
					return
				}
			}
			lf.names = append(lf.names, name)
		})
	}
	var lines []int
	for l := range byLine {
		lines = append(lines, l)
	}
	sort.Ints(lines)
	var out []entry
	for _, l := range lines {
		lf := byLine[l]
		var ids []string
		for _, id := range []string{"F1", "F2"} {
			if lf.ids[id] {
				ids = append(ids, id)
			}
		}
		out = append(out, entry{file: f.path, line: l, kind: 3, col: lf.col, ids: strings.Join(ids, ","),
			flag: strings.Join(lf.names, ","), text: clean(f.lines[l-1])})
	}
	return out
}
