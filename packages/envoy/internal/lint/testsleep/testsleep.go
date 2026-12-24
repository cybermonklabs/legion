package testsleep

import (
	"go/ast"
	"go/token"
	"path"
	"slices"
	"strconv"
)

const testwaitPackage = "github.com/sjawhar/envoy/internal/testwait"

type Sleep struct {
	Line, Column int
	Form         string
}

type found struct {
	at token.Pos
	Sleep
}

type referent func(expr ast.Expr) (packagePath, name string, ok bool)

func imported(file *ast.File) referent {
	named := map[string]string{}
	var dotted []string
	for _, spec := range file.Imports {
		imported, err := strconv.Unquote(spec.Path.Value)
		if err != nil {
			continue
		}
		switch {
		case spec.Name == nil:
			named[path.Base(imported)] = imported
		case spec.Name.Name == ".":
			dotted = append(dotted, imported)
		case spec.Name.Name != "_":
			named[spec.Name.Name] = imported
		}
	}
	return func(expr ast.Expr) (string, string, bool) {
		switch function := ast.Unparen(expr).(type) {
		case *ast.SelectorExpr:
			qualifier, ok := function.X.(*ast.Ident)
			if !ok {
				return "", "", false
			}
			packagePath, ok := named[qualifier.Name]
			return packagePath, function.Sel.Name, ok
		case *ast.Ident:
			for _, packagePath := range dotted {
				if sleepCall(packagePath, function.Name) || timerReceive(packagePath, function.Name) || bubble(packagePath, function.Name) {
					return packagePath, function.Name, true
				}
			}
		}
		return "", "", false
	}
}

func sleepCall(packagePath, name string) bool {
	return packagePath == "time" && name == "Sleep" || packagePath == testwaitPackage && name == "Pause"
}

func timerReceive(packagePath, name string) bool {
	return packagePath == "time" && (name == "After" || name == "Tick")
}

func bubble(packagePath, name string) bool {
	return packagePath == "testing/synctest" && name == "Test" || packagePath == testwaitPackage && name == "Bubble"
}

func sleeps(file *ast.File, referent referent) []found {
	var all []found
	var bubbles []*ast.FuncLit
	cases := map[ast.Stmt]bool{}
	called := map[ast.Expr]bool{}
	noValue := map[*ast.Ident]bool{}
	receive := func(expr ast.Expr) (string, bool) {
		unary, ok := ast.Unparen(expr).(*ast.UnaryExpr)
		if !ok || unary.Op != token.ARROW {
			return "", false
		}
		call, ok := ast.Unparen(unary.X).(*ast.CallExpr)
		if !ok {
			return "", false
		}
		packagePath, name, ok := referent(call.Fun)
		if !ok || !timerReceive(packagePath, name) {
			return "", false
		}
		return "<-time." + name, true
	}
	value := func(expr ast.Expr) {
		if called[expr] {
			return
		}
		if packagePath, name, ok := referent(expr); ok && sleepCall(packagePath, name) {
			all = append(all, found{at: expr.Pos(), Sleep: Sleep{Form: path.Base(packagePath) + "." + name + " taken as a value"}})
		}
	}
	ast.Inspect(file, func(node ast.Node) bool {
		for _, expr := range valueless(node) {
			if ident, ok := expr.(*ast.Ident); ok && ident != nil {
				noValue[ident] = true
			}
		}
		switch node := node.(type) {
		case *ast.CommClause:
			if node.Comm != nil {
				cases[node.Comm] = true
			}
		case *ast.CallExpr:
			called[ast.Unparen(node.Fun)] = true
			packagePath, name, ok := referent(node.Fun)
			if ok && sleepCall(packagePath, name) {
				all = append(all, found{at: node.Pos(), Sleep: Sleep{Form: path.Base(packagePath) + "." + name}})
			}
			if ok && bubble(packagePath, name) {
				for _, arg := range node.Args {
					if literal, isLiteral := ast.Unparen(arg).(*ast.FuncLit); isLiteral {
						bubbles = append(bubbles, literal)
					}
				}
			}
		case *ast.SelectorExpr:
			value(node)
		case *ast.Ident:
			if !noValue[node] {
				value(node)
			}
		case *ast.ExprStmt:
			if form, ok := receive(node.X); ok && !cases[node] {
				all = append(all, found{at: node.Pos(), Sleep: Sleep{Form: form}})
			}
		case *ast.AssignStmt:
			if len(node.Rhs) != 1 || cases[node] || slices.ContainsFunc(node.Lhs, isNotBlank) {
				break
			}
			if form, ok := receive(node.Rhs[0]); ok {
				all = append(all, found{at: node.Pos(), Sleep: Sleep{Form: form}})
			}
		case *ast.ValueSpec:
			if len(node.Values) != 1 || slices.ContainsFunc(node.Names, func(name *ast.Ident) bool { return name.Name != "_" }) {
				break
			}
			if form, ok := receive(node.Values[0]); ok {
				all = append(all, found{at: node.Pos(), Sleep: Sleep{Form: form}})
			}
		}
		return true
	})
	return slices.DeleteFunc(all, func(each found) bool {
		return slices.ContainsFunc(bubbles, func(literal *ast.FuncLit) bool { return literal.Pos() <= each.at && each.at < literal.End() })
	})
}

func valueless(node ast.Node) []ast.Expr {
	switch node := node.(type) {
	case *ast.SelectorExpr:
		return []ast.Expr{node.Sel}
	case *ast.KeyValueExpr:
		return []ast.Expr{node.Key}
	case *ast.FuncDecl:
		return []ast.Expr{node.Name}
	case *ast.TypeSpec:
		return []ast.Expr{node.Name}
	case *ast.LabeledStmt:
		return []ast.Expr{node.Label}
	case *ast.BranchStmt:
		return []ast.Expr{node.Label}
	case *ast.Field:
		return identifiers(node.Names)
	case *ast.ValueSpec:
		return identifiers(node.Names)
	case *ast.AssignStmt:
		if node.Tok == token.DEFINE {
			return node.Lhs
		}
	case *ast.RangeStmt:
		if node.Tok == token.DEFINE {
			return []ast.Expr{node.Key, node.Value}
		}
	}
	return nil
}

func identifiers(names []*ast.Ident) []ast.Expr {
	exprs := make([]ast.Expr, len(names))
	for index, name := range names {
		exprs[index] = name
	}
	return exprs
}

func isNotBlank(expr ast.Expr) bool {
	ident, ok := expr.(*ast.Ident)
	return !ok || ident.Name != "_"
}
