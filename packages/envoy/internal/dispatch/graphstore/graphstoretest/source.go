package graphstoretest

import "go/ast"

// CallKey names a source-level call by its imported package, or by the caller's package
// and method name when no imported package qualifies it. Callers use full import paths
// when packages with the same name must stay separate.
func CallKey(pkg string, imports map[string]string, fun ast.Expr) string {
	switch called := ast.Unparen(fun).(type) {
	case *ast.IndexExpr:
		return CallKey(pkg, imports, called.X)
	case *ast.IndexListExpr:
		return CallKey(pkg, imports, called.X)
	case *ast.Ident:
		return "func:" + pkg + "." + called.Name
	case *ast.SelectorExpr:
		if receiver, ok := called.X.(*ast.Ident); ok && receiver.Obj == nil {
			if imported, isPackage := imports[receiver.Name]; isPackage {
				return "func:" + imported + "." + called.Sel.Name
			}
		}
		return "method:" + pkg + "." + called.Sel.Name
	}
	return ""
}

// ReceiverName is the declared receiver's spelling, including its pointer marker.
func ReceiverName(fields *ast.FieldList) string {
	if fields == nil || len(fields.List) == 0 {
		return "?"
	}
	var name func(ast.Expr) string
	name = func(expression ast.Expr) string {
		switch receiver := expression.(type) {
		case *ast.Ident:
			return receiver.Name
		case *ast.StarExpr:
			return "*" + name(receiver.X)
		case *ast.IndexExpr:
			return name(receiver.X)
		case *ast.IndexListExpr:
			return name(receiver.X)
		}
		return "?"
	}
	return name(fields.List[0].Type)
}
