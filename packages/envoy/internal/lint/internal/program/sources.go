package program

import "go/ast"

func (b *builder) readDatabaseSelections() {
	for _, file := range b.sources {
		called := map[*ast.SelectorExpr]bool{}
		ast.Inspect(file, func(visited ast.Node) bool {
			switch x := visited.(type) {
			case *ast.CallExpr:
				if selector, ok := ast.Unparen(x.Fun).(*ast.SelectorExpr); ok {
					called[selector] = true
				}
			case *ast.SelectorExpr:
				if !called[x] {
					if method, ok := b.databaseMethod(x); ok {
						b.pkg.DatabaseSelections = append(b.pkg.DatabaseSelections, Selector{At: b.pos(x.Pos()), Name: method.name})
					}
				}
			}
			return true
		})
	}
}
