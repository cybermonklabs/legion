package main

import (
	"go/ast"
	"strconv"
)

func (pk *pkgIndex) natsType(t ast.Expr, depth int) string {
	if t == nil || depth > 12 {
		return ""
	}
	switch t := t.(type) {
	case *ast.ParenExpr:
		return pk.natsType(t.X, depth+1)
	case *ast.StarExpr:
		return pk.natsType(t.X, depth+1)
	case *ast.SelectorExpr:
		name, ok := t.X.(*ast.Ident)
		if !ok || t.Sel.Name != "Conn" && t.Sel.Name != "EncodedConn" {
			return ""
		}
		for _, f := range pk.files {
			if f.ast == nil || t.Pos() < f.ast.Pos() || t.End() > f.ast.End() {
				continue
			}
			for _, imp := range f.ast.Imports {
				path, _ := strconv.Unquote(imp.Path.Value)
				if path != "github.com/nats-io/nats.go" {
					continue
				}
				alias := "nats"
				if imp.Name != nil {
					alias = imp.Name.Name
				}
				if name.Name == alias {
					return t.Sel.Name
				}
			}
		}
	case *ast.Ident:
		if spec := pk.types[t.Name]; spec != nil {
			if spec.Assign.IsValid() {
				return pk.natsType(spec.Type, depth+1)
			}
			if st, ok := spec.Type.(*ast.StructType); ok {
				for _, field := range st.Fields.List {
					if len(field.Names) == 0 {
						if name := pk.natsType(field.Type, depth+1); name != "" {
							return name
						}
					}
				}
			}
		}
	}
	return ""
}

func (pk *pkgIndex) p23Lines(f *srcFile) map[int]bool {
	lines := map[int]bool{}
	if f.ast == nil {
		return lines
	}
	ast.Inspect(f.ast, func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		sel, ok := unwrapCallee(call.Fun).(*ast.SelectorExpr)
		if !ok || sel.Sel.Name != "Request" && sel.Sel.Name != "RequestMsg" {
			return true
		}
		if len(pk.localCallees(f, call)) > 0 {
			return true
		}
		recv := pk.natsType(pk.typeOf(sel.X, 0), 0)
		shift := 0
		if recv == "" {
			recv = pk.natsType(sel.X, 0)
			if recv != "" {
				shift = 1
			}
		}
		arity := 0
		switch {
		case recv == "Conn" && sel.Sel.Name == "Request":
			arity = 3
		case recv == "Conn" && sel.Sel.Name == "RequestMsg":
			arity = 2
		case recv == "EncodedConn" && sel.Sel.Name == "Request":
			arity = 4
		}
		if arity > 0 && len(call.Args) == arity+shift {
			lines[f.tf.Line(sel.Sel.Pos())] = true
		}
		return true
	})
	return lines
}
