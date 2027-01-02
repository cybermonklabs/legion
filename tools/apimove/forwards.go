package main

import (
	"go/ast"
	"go/types"
	"strings"
)

// forwardsList gives the call of an init function that does nothing but name functions for
// apirefusal.Forwards, and nil for any other declaration. Each package names its own functions
// there, so the move divides the list and does not place it.
func (p *pkg) forwardsList(d *decl) *ast.CallExpr {
	fn, ok := d.node.(*ast.FuncDecl)
	if !ok || d.kind != "init" || fn.Body == nil || len(fn.Body.List) != 1 {
		return nil
	}
	stmt, ok := fn.Body.List[0].(*ast.ExprStmt)
	if !ok {
		return nil
	}
	call, ok := stmt.X.(*ast.CallExpr)
	if !ok {
		return nil
	}
	named, ok := p.named(call.Fun).(*types.Func)
	if !ok || named.Name() != "Forwards" || named.Pkg() == nil || named.Pkg().Name() != "apirefusal" {
		return nil
	}
	return call
}

// named is the object that an expression such as f, pkg.F or (*T).M names, or nil.
func (p *pkg) named(expr ast.Expr) types.Object {
	switch expr := ast.Unparen(expr).(type) {
	case *ast.Ident:
		return p.info.Uses[expr]
	case *ast.SelectorExpr:
		return p.info.Uses[expr.Sel]
	}
	return nil
}

// forwardsOwner is the label of the package that holds the function which arg, an argument of the
// list of d, names.
func (rw *rewriter) forwardsOwner(d *decl, arg ast.Expr) string {
	obj := rw.p.named(arg)
	if owner := rw.p.declOf(origin(obj)); owner != nil {
		return rw.dest[owner]
	}
	if obj != nil && obj.Pkg() != nil {
		if label, ok := strings.CutPrefix(obj.Pkg().Path(), rw.p.apiPath()+"/"); ok {
			return label
		}
	}
	return rw.dest[d]
}

// destinations are the packages that get a part of d: one, but for a list of forwards.
func (rw *rewriter) destinations(d *decl) []string {
	call := rw.p.forwardsList(d)
	if call == nil {
		return []string{rw.dest[d]}
	}
	owners := map[string]bool{}
	for _, arg := range call.Args {
		owners[rw.forwardsOwner(d, arg)] = true
	}
	return sorted(owners)
}

// divideForwards takes the arguments that another package names out of the list, where the
// declaration is one.
func (f *fragmentRewrite) divideForwards() {
	call := f.p.forwardsList(f.d)
	if call == nil {
		return
	}
	for i, arg := range call.Args {
		if f.forwardsOwner(f.d, arg) == f.pkg {
			continue
		}
		end := call.Rparen
		if i+1 < len(call.Args) {
			end = call.Args[i+1].Pos()
		}
		f.edit(arg.Pos(), end, "")
		f.elsewhere[arg] = true
	}
	if len(f.elsewhere) == 0 {
		return
	}
	kept := map[string]bool{}
	ast.Inspect(f.d.node, func(n ast.Node) bool {
		if expr, ok := n.(ast.Expr); ok && f.elsewhere[expr] {
			return false
		}
		if id, ok := n.(*ast.Ident); ok {
			if name, ok := f.p.info.Uses[id].(*types.PkgName); ok {
				kept[name.Name()] = true
			}
		}
		return true
	})
	for alias := range f.result.imports {
		if !kept[alias] {
			delete(f.result.imports, alias)
		}
	}
}
