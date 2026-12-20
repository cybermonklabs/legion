package app_test

import (
	"fmt"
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
// is served at, and a named constant hides it from a search of the tree. It fails as well where no
// route file matches the file-name rule, for a file in which it checks no path, and for a call of
// routing.Mount whose arguments are not the five it reads the path as the fourth of, so a change of
// any of those forms cannot leave it passing with nothing checked.
func TestEveryRoutePatternIsALiteral(t *testing.T) {
	t.Parallel()
	routeFiles, err := filepath.Glob(filepath.Join(apiDir, "route_*+*.go"))
	if err != nil {
		t.Fatal(err)
	}
	if len(routeFiles) == 0 {
		t.Fatalf("no file of %s matches route_*+*.go, so the walk would read no route file", apiDir)
	}
	var faults []string
	check := func(file, what string, paths func(ast.Node) ([]ast.Expr, string)) {
		found, inFile := nonLiteralPaths(t, file, paths)
		faults = append(faults, found...)
		if inFile == 0 {
			faults = append(faults, file+": holds no "+what+" the walk checks")
		}
	}
	for _, file := range routeFiles {
		if strings.HasSuffix(file, "_test.go") {
			continue
		}
		check(file, "Pattern", func(node ast.Node) ([]ast.Expr, string) {
			pair, isPair := node.(*ast.KeyValueExpr)
			if !isPair {
				return nil, ""
			}
			if key, isKey := pair.Key.(*ast.Ident); isKey && key.Name == "Pattern" {
				return []ast.Expr{pair.Value}, ""
			}
			return nil, ""
		})
	}
	for _, file := range []string{
		filepath.Join(apiDir, "mounted_paths.go"),
		filepath.Join("..", "routes", "mounted_paths.go"),
		filepath.Join("..", "..", "..", "cmd", "dispatch", "mounted_paths.go"),
	} {
		check(file, "routing.Mount path", func(node ast.Node) ([]ast.Expr, string) {
			call, isCall := node.(*ast.CallExpr)
			if !isCall {
				return nil, ""
			}
			selector, isSelector := call.Fun.(*ast.SelectorExpr)
			if !isSelector || selector.Sel.Name != "Mount" {
				return nil, ""
			}
			if pkg, isIdent := selector.X.(*ast.Ident); !isIdent || pkg.Name != "routing" {
				return nil, ""
			}
			if len(call.Args) != 5 {
				return nil, fmt.Sprintf("routing.Mount takes %d arguments here, and the walk reads the path as the fourth of five", len(call.Args))
			}
			return []ast.Expr{call.Args[3]}, ""
		})
	}
	if len(faults) > 0 {
		t.Errorf("%d paths are not string literals or were not checked:\n\t%s", len(faults), strings.Join(faults, "\n\t"))
	}
}

// nonLiteralPaths names each path that paths finds in file and that is not a string literal, and
// each node of file that paths cannot read a path of (the words paths gives), and counts the paths
// it checked.
func nonLiteralPaths(t *testing.T, file string, paths func(ast.Node) ([]ast.Expr, string)) ([]string, int) {
	t.Helper()
	fileSet := token.NewFileSet()
	parsed, err := parser.ParseFile(fileSet, file, nil, parser.SkipObjectResolution)
	if err != nil {
		t.Fatal(err)
	}
	var faults []string
	checked := 0
	ast.Inspect(parsed, func(node ast.Node) bool {
		if node == nil {
			return false
		}
		found, unread := paths(node)
		if unread != "" {
			faults = append(faults, fileSet.Position(node.Pos()).String()+": "+unread)
		}
		for _, path := range found {
			checked++
			if literal, isLiteral := path.(*ast.BasicLit); !isLiteral || literal.Kind != token.STRING {
				faults = append(faults, fileSet.Position(path.Pos()).String()+": "+expressionText(path))
			}
		}
		return true
	})
	return faults, checked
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
