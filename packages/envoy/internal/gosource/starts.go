package gosource

import (
	"fmt"
	"go/ast"
	"go/token"
	"path/filepath"
	"strconv"
	"strings"
)

type Start struct {
	Key, At, Via string
}

type StartOptions struct {
	Classes    []string
	Goroutines bool
	reaches    func(*ast.File, *ast.CallExpr) (string, error)
}

func Starts(fset *token.FileSet, files []*ast.File, options StartOptions) ([]Start, error) {
	var starts []Start
	for _, file := range files {
		comments := map[int]string{}
		for _, group := range file.Comments {
			lines := strings.Split(strings.TrimSpace(group.Text()), "\n")
			comments[fset.Position(group.End()).Line] = lines[len(lines)-1]
		}
		for _, decl := range file.Decls {
			fn, ok := decl.(*ast.FuncDecl)
			if !ok || fn.Body == nil {
				continue
			}
			var failed error
			add := func(key string, pos token.Pos, via string, err error) {
				p := fset.Position(pos)
				if err != nil {
					failed = fmt.Errorf("%s: unresolved start: %w", p, err)
					return
				}
				starts = append(starts, Start{Key: fn.Name.Name + ": " + key, At: filepath.Base(p.Filename) + ":" + strconv.Itoa(p.Line), Via: via})
			}
			taken := map[*ast.CallExpr]bool{}
			ast.Inspect(fn.Body, func(node ast.Node) bool {
				if failed != nil {
					return false
				}
				switch node := node.(type) {
				case *ast.GoStmt:
					if options.Goroutines {
						taken[node.Call] = true
						key, err := startKey(node.Call)
						add(key, node.Pos(), "", err)
					}
				case *ast.CallExpr:
					if taken[node] {
						break
					}
					if options.Goroutines && methodGo(node) {
						if len(node.Args) != 1 {
							add("", node.Pos(), "", fmt.Errorf("method Go takes %d arguments, want one function", len(node.Args)))
							break
						}
						key, err := callee(node.Args[0])
						add(key, node.Pos(), "", err)
						break
					}
					if options.reaches != nil {
						via, err := options.reaches(file, node)
						if err != nil {
							failed = err
							return false
						}
						if via != "" {
							key, err := startKey(node)
							add(key, node.Pos(), via, err)
						}
					}
				case *ast.BlockStmt:
					for _, stmt := range node.List {
						if options.Goroutines && holdsStart(stmt) {
							continue
						}
						comment := comments[fset.Position(stmt.Pos()).Line-1]
						selected := false
						for _, class := range options.Classes {
							selected = selected || strings.HasPrefix(comment, class)
						}
						if !selected {
							continue
						}
						call := firstCall(stmt)
						if call == nil {
							add("", stmt.Pos(), "", fmt.Errorf("%q statement calls nothing", comment))
							break
						}
						taken[call] = true
						key, err := startKey(call)
						add(key, stmt.Pos(), "", err)
					}
				}
				return failed == nil
			})
			if failed != nil {
				return nil, failed
			}
		}
	}
	return starts, nil
}

func methodGo(call *ast.CallExpr) bool {
	selector, ok := call.Fun.(*ast.SelectorExpr)
	return ok && selector.Sel.Name == "Go"
}

func holdsStart(node ast.Node) bool {
	found := false
	ast.Inspect(node, func(node ast.Node) bool {
		switch node := node.(type) {
		case *ast.GoStmt:
			found = true
		case *ast.CallExpr:
			found = methodGo(node)
		}
		return !found
	})
	return found
}

func firstCall(node ast.Node) *ast.CallExpr {
	var call *ast.CallExpr
	ast.Inspect(node, func(node ast.Node) bool {
		if candidate, ok := node.(*ast.CallExpr); ok && call == nil {
			call = candidate
		}
		return call == nil
	})
	return call
}

func startKey(call *ast.CallExpr) (string, error) {
	name, err := callee(call.Fun)
	if err != nil {
		return "", err
	}
	var pass ast.Expr
	switch {
	case strings.HasPrefix(name, "duty.RunWoken") && len(call.Args) > 1:
		pass = call.Args[1]
		if literal, ok := pass.(*ast.CompositeLit); ok {
			pass = nil
			for _, element := range literal.Elts {
				if field, ok := element.(*ast.KeyValueExpr); ok {
					if key, ok := field.Key.(*ast.Ident); ok && key.Name == "Pass" {
						pass = field.Value
					}
				}
			}
			if pass == nil {
				return "", fmt.Errorf("%s has no Pass", name)
			}
		}
	case strings.HasPrefix(name, "duty.RunLeased") && len(call.Args) > 0:
		pass = call.Args[len(call.Args)-1]
	}
	if pass != nil {
		key, err := callee(pass)
		return name + "(" + key + ")", err
	}
	return name, nil
}

func callee(expr ast.Expr) (string, error) {
	switch e := expr.(type) {
	case *ast.Ident:
		return e.Name, nil
	case *ast.SelectorExpr:
		name, err := callee(e.X)
		return name + "." + e.Sel.Name, err
	case *ast.ParenExpr:
		return callee(e.X)
	case *ast.UnaryExpr:
		return callee(e.X)
	case *ast.StarExpr:
		return callee(e.X)
	case *ast.CompositeLit:
		return callee(e.Type)
	case *ast.CallExpr:
		name, err := callee(e.Fun)
		return name + "()", err
	case *ast.FuncLit:
		var last *ast.CallExpr
		for _, stmt := range e.Body.List {
			var call *ast.CallExpr
			switch stmt := stmt.(type) {
			case *ast.ExprStmt:
				call, _ = stmt.X.(*ast.CallExpr)
			case *ast.AssignStmt:
				if len(stmt.Rhs) == 1 {
					call, _ = stmt.Rhs[0].(*ast.CallExpr)
				}
			case *ast.IfStmt:
				if init, ok := stmt.Init.(*ast.AssignStmt); ok && len(init.Rhs) == 1 {
					call, _ = init.Rhs[0].(*ast.CallExpr)
				}
			}
			if call == nil {
				continue
			}
			if id, ok := call.Fun.(*ast.Ident); ok && (id.Name == "close" || id.Name == "panic") {
				continue
			}
			last = call
		}
		if last == nil {
			return "", fmt.Errorf("function literal has no identifiable call")
		}
		return startKey(last)
	}
	return "", fmt.Errorf("cannot name %T", expr)
}
