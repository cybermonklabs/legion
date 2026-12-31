package main

import (
	"go/ast"
	"go/token"
	"go/types"
)

func (rw *rewriter) collectLiteralExports(exports map[types.Object]bool) {
	for _, d := range rw.p.decls {
		for node := range ast.Preorder(d.node) {
			lit, ok := node.(*ast.CompositeLit)
			if !ok || len(lit.Elts) == 0 || keyedLiteral(lit) {
				continue
			}
			shape, owner := rw.literalStruct(lit)
			if owner == nil || rw.dest[owner] == rw.dest[d] {
				continue
			}
			for i := range lit.Elts {
				field := shape.Field(i).Origin()
				if !field.Exported() && field.Name() != "_" {
					exports[field] = true
				}
			}
		}
	}
}

func keyedLiteral(lit *ast.CompositeLit) bool {
	_, ok := lit.Elts[0].(*ast.KeyValueExpr)
	return ok
}

func (rw *rewriter) literalStruct(lit *ast.CompositeLit) (*types.Struct, *decl) {
	t := types.Unalias(rw.p.info.TypeOf(lit))
	if t == nil {
		return nil, nil
	}
	if lit.Type == nil {
		if ptr, ok := t.Underlying().(*types.Pointer); ok {
			t = types.Unalias(ptr.Elem())
		}
	}
	shape, ok := t.Underlying().(*types.Struct)
	if !ok {
		return nil, nil
	}
	if named, ok := t.(*types.Named); ok {
		return shape, rw.p.declOf(named.Obj())
	}
	return shape, nil
}

func (f *fragmentRewrite) rewriteStructLiteral(lit *ast.CompositeLit) {
	if len(lit.Elts) == 0 {
		return
	}
	shape, owner := f.literalStruct(lit)
	if shape == nil {
		return
	}
	addKeys := owner != nil && f.dest[owner] != f.pkg && !keyedLiteral(lit)
	for i, elt := range lit.Elts {
		var field *types.Var
		value := elt
		if kv, ok := elt.(*ast.KeyValueExpr); ok {
			field, _ = f.p.info.Uses[kv.Key.(*ast.Ident)].(*types.Var)
			value = kv.Value
		} else {
			field = shape.Field(i)
		}
		if field == nil {
			continue
		}
		prefix := ""
		if addKeys {
			prefix = f.renamed(field) + ": "
		}
		if f.unwrapLiteralServer(field, value) {
			suffix := ".Server"
			switch value.(type) {
			case *ast.UnaryExpr, *ast.StarExpr:
				prefix += "("
				suffix = ")" + suffix
			}
			f.insertLiteralText(value.End(), suffix, false)
		}
		if prefix != "" {
			f.insertLiteralText(value.Pos(), prefix, true)
		}
	}
}

func (f *fragmentRewrite) unwrapLiteralServer(field *types.Var, value ast.Expr) bool {
	if !f.serverMethods() || f.p.home() == "core" || !f.serverPointer(types.Unalias(field.Origin().Type())) ||
		!f.serverPointer(types.Unalias(f.p.info.TypeOf(value))) || !f.hasWrapper(value, f.pkg) {
		return false
	}
	owner := f.p.declOf(field)
	if owner == nil || f.dest[owner] == "api" {
		return false
	}
	expr := ast.Unparen(value)
	if call, ok := expr.(*ast.CallExpr); ok {
		expr = call.Fun
	}
	owner = f.ownerOf(expr)
	return owner == nil || f.dest[owner] == "api"
}

func (f *fragmentRewrite) insertLiteralText(pos token.Pos, text string, before bool) {
	offset := f.fset.PositionFor(pos, false).Offset
	for i := range f.result.edits {
		edit := &f.result.edits[i]
		if edit.start != offset || edit.end != offset {
			continue
		}
		if before {
			edit.text = text + edit.text
		} else {
			edit.text += text
		}
		return
	}
	f.edit(pos, pos, text)
}
