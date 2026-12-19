package app_test

import (
	"go/ast"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
)

// TestEveryRoutePatternIsALiteral reads every route file of package api and each mounted_paths.go
// that declares an unversioned mount (package api's, package routes', and cmd/dispatch's, which
// declares the process mux's), and fails, naming the file and the expression, for a route's
// Pattern or a mount's path that is not a string literal: a reader finds each route by the path it
// is served at, and a named constant hides it from a search of the tree.
func TestEveryRoutePatternIsALiteral(t *testing.T) {
	t.Parallel()
	routeFiles, err := filepath.Glob(filepath.Join(apiDir, "route_*+*.go"))
	if err != nil {
		t.Fatal(err)
	}
	var faults []string
	read := 0
	for _, file := range routeFiles {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		read++
		faults = append(faults, nonLiteralPaths(t, file, func(node ast.Node) []ast.Expr {
			pair, isPair := node.(*ast.KeyValueExpr)
			if !isPair {
				return nil
			}
			if key, isKey := pair.Key.(*ast.Ident); isKey && key.Name == "Pattern" {
				return []ast.Expr{pair.Value}
			}
			return nil
		})...)
	}
	for _, file := range []string{
		filepath.Join(apiDir, "mounted_paths.go"),
		filepath.Join("..", "routes", "mounted_paths.go"),
		filepath.Join("..", "..", "..", "cmd", "dispatch", "mounted_paths.go"),
	} {
		read++
		faults = append(faults, nonLiteralPaths(t, file, func(node ast.Node) []ast.Expr {
			call, isCall := node.(*ast.CallExpr)
			if !isCall {
				return nil
			}
			if selector, isSelector := call.Fun.(*ast.SelectorExpr); isSelector && selector.Sel.Name == "Mount" && len(call.Args) == 5 {
				return []ast.Expr{call.Args[3]}
			}
			return nil
		})...)
	}
	if read == 0 {
		t.Fatal("the walk read no file")
	}
	if len(faults) > 0 {
		t.Errorf("%d paths are not string literals:\n\t%s", len(faults), strings.Join(faults, "\n\t"))
	}
}

// nonLiteralPaths names each path that paths finds in file and that is not a string literal.
func nonLiteralPaths(t *testing.T, file string, paths func(ast.Node) []ast.Expr) []string {
	t.Helper()
	fileSet := token.NewFileSet()
	parsed, err := parser.ParseFile(fileSet, file, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	var faults []string
	ast.Inspect(parsed, func(node ast.Node) bool {
		if node == nil {
			return false
		}
		for _, path := range paths(node) {
			if literal, isLiteral := path.(*ast.BasicLit); !isLiteral || literal.Kind != token.STRING {
				faults = append(faults, fileSet.Position(path.Pos()).String()+": "+expressionText(path))
			}
		}
		return true
	})
	return faults
}

// expressionText is how expression reads in its source, near enough to find it there.
func expressionText(expression ast.Expr) string {
	switch expression := expression.(type) {
	case *ast.Ident:
		return expression.Name
	case *ast.SelectorExpr:
		return expressionText(expression.X) + "." + expression.Sel.Name
	case *ast.BinaryExpr:
		return expressionText(expression.X) + " " + expression.Op.String() + " " + expressionText(expression.Y)
	case *ast.BasicLit:
		return expression.Value
	}
	return "an expression"
}
