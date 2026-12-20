package main

import "go/ast"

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
		if pk.elapsedFuncs[d] {
			return true
		}
	}
	return false
}

func (pk *pkgIndex) elapsedFunctions() map[*funcDecl]bool {
	pk.elapsedFuncs = map[*funcDecl]bool{}
	for changed := true; changed; {
		changed = false
		for _, list := range pk.funcs {
			for _, d := range list {
				if pk.elapsedFuncs[d] || d.fd.Body == nil {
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
							pk.elapsedFuncs[d] = true
						}
					}
					if len(r.Results) == 0 && d.fd.Type.Results != nil {
						for _, field := range d.fd.Type.Results.List {
							for _, name := range field.Names {
								if vars.has(name) {
									pk.elapsedFuncs[d] = true
								}
							}
						}
					}
					return false
				})
				changed = changed || pk.elapsedFuncs[d]
			}
		}
	}
	return pk.elapsedFuncs
}

func (pk *pkgIndex) sourceFile(name string) *srcFile {
	for _, f := range pk.files {
		if f.path == name {
			return f
		}
	}
	panic("source file not indexed: " + name)
}

func (f *srcFile) identities() {
	f.functions = make([]string, len(f.lines))
	f.ordinals = make([]int, len(f.lines))
	for i := range f.functions {
		f.functions[i] = "<package>"
	}
	if f.ast != nil {
		for _, decl := range f.ast.Decls {
			d, ok := decl.(*ast.FuncDecl)
			if !ok {
				continue
			}
			name := d.Name.Name
			if d.Recv != nil && len(d.Recv.List) > 0 {
				name = baseName(d.Recv.List[0].Type) + "." + name
			}
			for line := f.tf.Line(d.Pos()); line <= f.tf.Line(d.End()) && line <= len(f.lines); line++ {
				f.functions[line-1] = name
			}
		}
	}
	type equalLine struct{ function, text string }
	counts := map[equalLine]int{}
	for i, line := range f.lines {
		key := equalLine{f.functions[i], clean(line)}
		counts[key]++
		f.ordinals[i] = counts[key]
	}
}
