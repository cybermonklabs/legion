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
						takeLiteralCall(taken, node.Call.Fun)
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
						takeLiteralCall(taken, node.Args[0])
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
						if taken[call] {
							continue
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
	case *ast.IndexExpr:
		name, err := callee(e.X)
		if err != nil {
			return "", err
		}
		index, err := callee(e.Index)
		return name + "[" + index + "]", err
	case *ast.FuncLit:
		if call := literalCall(e); call != nil {
			return startKey(call)
		}
		return "", fmt.Errorf("function literal has no identifiable call")
	}
	return "", fmt.Errorf("cannot name %T", expr)
}

// takeLiteralCall marks the call a started function literal is named by (literalCall) as taken, so
// the walk into the literal does not count that call as a second start at the same place.
func takeLiteralCall(taken map[*ast.CallExpr]bool, fn ast.Expr) {
	if lit, ok := fn.(*ast.FuncLit); ok {
		if call := literalCall(lit); call != nil {
			taken[call] = true
		}
	}
}

// literalCall is the call a function literal's start is named by: its last call at the top level,
// or, for a literal whose whole work is a loop, such as a retry loop, its loop's first call, the
// work each round tries. It is nil where the literal holds neither.
func literalCall(lit *ast.FuncLit) *ast.CallExpr {
	var last *ast.CallExpr
	for _, stmt := range lit.Body.List {
		if call := statementCall(stmt); call != nil {
			last = call
		}
	}
	if last != nil {
		return last
	}
	for _, stmt := range lit.Body.List {
		if loop, ok := stmt.(*ast.ForStmt); ok {
			for _, inner := range loop.Body.List {
				if call := statementCall(inner); call != nil {
					return call
				}
			}
		}
	}
	return nil
}

// statementCall is the call stmt makes at its top level - an expression, the right side of an
// assignment or an if's initialiser - or nil for none, or for a call of close or panic.
func statementCall(stmt ast.Stmt) *ast.CallExpr {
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
		return nil
	}
	if id, ok := call.Fun.(*ast.Ident); ok && (id.Name == "close" || id.Name == "panic") {
		return nil
	}
	return call
}
