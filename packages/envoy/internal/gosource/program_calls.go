package gosource

import (
	"errors"
	"fmt"
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// Call is one call that a function of the program's package makes to a function outside it, or
// that has the effect itself, on a path from an entry function through the package's own
// functions. Key is the calling function's name, or a closure's place in a package variable, and
// the callee. Effect is how the call reaches a call with the effect, through any call, function
// value, field holding a function, or method of an interface, or "" where it reaches none.
// Reaches holds each target the call reaches through calls of named functions and methods alone,
// with how.
type Call struct {
	Key, At string
	Started bool
	Effect  string
	Reaches map[string]string
}

// Calls walks every function of the program's package that entry, a function of it, reaches,
// started or in line, and answers each call they make that has the effect statements finds or
// reaches it or one of targets, each an import path, a dot, an optional receiver type and a dot,
// and a function name: a call of a function outside the package, or a call with the effect itself.
// A variable or a call's result, called or passed as a function, is followed to each function
// the program assigns the variable or the called function returns, an element of a slice, map
// or channel to each function the program puts in it, and a parameter that a function outside
// the package stores in a field, a package variable, a slice, a map or a channel to the argument
// of each call of that function; this holds in the functions outside the package that a call
// reaches too, and Calls fails, naming each by file and line, on a function value of the
// package's own functions it cannot follow so.
func (p *Program) Calls(entry string, statements Statements, targets []string) ([]Call, error) {
	var start *ast.FuncDecl
	for node, pkg := range p.owners {
		if decl, ok := node.(*ast.FuncDecl); ok && pkg == p.main && decl.Recv == nil && decl.Name.Name == entry {
			start = decl
		}
	}
	if start == nil {
		return nil, fmt.Errorf("%s declares no function %s", p.main.pkg.Path(), entry)
	}
	sinks := p.sinks(statements)
	leaf := func(pkg *programPackage, call *ast.CallExpr) bool { return p.effect(pkg, call, statements, sinks) }
	leaves := map[ast.Node]string{}
	for node, pkg := range p.owners {
		ast.Inspect(bodyOf(node), func(x ast.Node) bool {
			if call, ok := x.(*ast.CallExpr); ok && leaves[node] == "" && leaf(pkg, call) {
				leaves[node] = exprText(call.Fun) + " at " + p.position(call.Pos())
			}
			return leaves[node] == ""
		})
	}
	reaches := map[string]reached{}
	for _, target := range targets {
		decl := p.named[target]
		if decl == nil {
			return nil, fmt.Errorf("the target %s is no function the program declares", target)
		}
		reaches[target] = reach(p.static, map[ast.Node]string{decl: target})
	}
	walk := &bootWalk{p: p, leaf: leaf, effects: reach(p.full, leaves), reaches: reaches, visited: map[bootVisit]bool{}, calls: map[string]*Call{}, unresolved: map[string]bool{}}
	walk.visit(start, false)
	if len(walk.unresolved) > 0 {
		return nil, errors.New(strings.Join(slices.Sorted(maps.Keys(walk.unresolved)), "\n"))
	}
	var calls []Call
	for _, id := range slices.Sorted(maps.Keys(walk.calls)) {
		calls = append(calls, *walk.calls[id])
	}
	return calls, nil
}

func (p *Program) position(pos token.Pos) string {
	at := p.fset.Position(pos)
	if rel, err := filepath.Rel(p.root, at.Filename); err == nil {
		at.Filename = filepath.ToSlash(rel)
	}
	return at.Filename + ":" + strconv.Itoa(at.Line)
}

func (p *Program) nodeName(node ast.Node) string {
	switch node := node.(type) {
	case *ast.FuncDecl:
		if f, ok := p.owners[node].info.Defs[node.Name].(*types.Func); ok {
			return strings.TrimPrefix(funcName(f), p.module+"/")
		}
	case *ast.FuncLit:
		return "the closure of " + p.labels[node] + " at " + p.position(node.Pos())
	}
	return "?"
}

type reached struct {
	next   map[ast.Node]ast.Node
	leaves map[ast.Node]string
}

func reach(graph map[ast.Node][]ast.Node, leaves map[ast.Node]string) reached {
	callers := map[ast.Node][]ast.Node{}
	for from, tos := range graph {
		for _, to := range tos {
			callers[to] = append(callers[to], from)
		}
	}
	r := reached{next: map[ast.Node]ast.Node{}, leaves: leaves}
	var queue []ast.Node
	for node := range leaves {
		queue = append(queue, node)
	}
	for len(queue) > 0 {
		node := queue[0]
		queue = queue[1:]
		for _, caller := range callers[node] {
			if !r.has(caller) {
				r.next[caller] = node
				queue = append(queue, caller)
			}
		}
	}
	return r
}

func (r reached) has(node ast.Node) bool {
	_, leaf := r.leaves[node]
	_, path := r.next[node]
	return leaf || path
}

func (p *Program) describe(r reached, node ast.Node) string {
	var steps []string
	for range 12 {
		if leaf, ok := r.leaves[node]; ok {
			return strings.Join(append(steps, p.nodeName(node), leaf), " → ")
		}
		steps = append(steps, p.nodeName(node))
		node = r.next[node]
	}
	return strings.Join(append(steps, "…"), " → ")
}

type bootVisit struct {
	node    ast.Node
	started bool
}

type bootWalk struct {
	p          *Program
	leaf       func(*programPackage, *ast.CallExpr) bool
	effects    reached
	reaches    map[string]reached
	visited    map[bootVisit]bool
	calls      map[string]*Call
	unresolved map[string]bool
}

func (w *bootWalk) visit(node ast.Node, started bool) {
	if w.visited[bootVisit{node, started}] {
		return
	}
	w.visited[bootVisit{node, started}] = true
	label := ""
	switch node := node.(type) {
	case *ast.FuncDecl:
		label = node.Name.Name
	case *ast.FuncLit:
		label = w.p.labels[node]
	}
	w.walk(w.p.owners[node], label, bodyOf(node), started)
}

func (w *bootWalk) walk(pkg *programPackage, label string, body ast.Node, started bool) {
	if body == nil {
		return
	}
	ast.Inspect(body, func(x ast.Node) bool {
		switch x := x.(type) {
		case *ast.GoStmt:
			w.call(pkg, label, x.Call, true)
			return false
		case *ast.CallExpr:
			w.call(pkg, label, x, started)
			return false
		case *ast.FuncLit:
			w.walk(pkg, label, x.Body, started)
			return false
		}
		return true
	})
}

func (w *bootWalk) operand(pkg *programPackage, label string, expr ast.Expr, started, lexical bool) []ast.Node {
	var values []ast.Node
	ast.Inspect(expr, func(x ast.Node) bool {
		switch x := x.(type) {
		case *ast.CallExpr:
			w.call(pkg, label, x, started)
			if funcTyped(pkg.info.Types[x].Type) {
				values = append(values, w.resolve(pkg, label, x)...)
			}
			return false
		case *ast.FuncLit:
			if lexical {
				w.walk(pkg, label, x.Body, started)
			} else {
				values = append(values, x)
			}
			return false
		case *ast.Ident:
			switch obj := pkg.info.Uses[x].(type) {
			case *types.Func:
				values = append(values, w.p.funcTargets(obj)...)
			case *types.Var:
				if _, ok := obj.Type().Underlying().(*types.Signature); ok && !obj.IsField() {
					values = append(values, w.resolve(pkg, label, x)...)
				}
			}
		}
		return true
	})
	return values
}

func (w *bootWalk) resolve(pkg *programPackage, label string, expr ast.Expr) []ast.Node {
	targets, unfollowed := w.p.funcValue(pkg, expr, 0, map[valueKey]bool{})
	for _, value := range unfollowed {
		problem := fmt.Sprintf("%s: %s: %s is a function value this reading cannot resolve to the functions it may hold",
			w.p.position(expr.Pos()), label, types.ExprString(expr))
		if value != expr {
			problem += fmt.Sprintf(": it cannot follow %s at %s", types.ExprString(value), w.p.position(value.Pos()))
		}
		w.unresolved[problem] = true
	}
	return targets
}

func (w *bootWalk) split(nodes []ast.Node) (inside, outside []ast.Node) {
	for _, node := range nodes {
		if w.p.owners[node] == w.p.main {
			inside = append(inside, node)
		} else {
			outside = append(outside, node)
		}
	}
	return inside, outside
}

func (w *bootWalk) call(pkg *programPackage, label string, call *ast.CallExpr, started bool) {
	if methodGo(call) && len(call.Args) == 1 {
		if lit, ok := ast.Unparen(call.Args[0]).(*ast.FuncLit); ok {
			w.walk(pkg, label, lit.Body, true)
			return
		}
		if made, ok := ast.Unparen(call.Args[0]).(*ast.CallExpr); ok {
			w.call(pkg, label, made, started)
		}
		inside, outside := w.split(w.resolve(pkg, label, call.Args[0]))
		for _, node := range inside {
			w.visit(node, true)
		}
		w.record(pkg, label, call.Args[0], call, outside, nil, true)
		return
	}
	switch fun := ast.Unparen(call.Fun).(type) {
	case *ast.FuncLit:
		w.walk(pkg, label, fun.Body, started)
	case *ast.SelectorExpr:
		w.operand(pkg, label, fun.X, started, true)
	case *ast.IndexExpr:
		w.operand(pkg, label, fun, started, true)
	case *ast.CallExpr:
		w.call(pkg, label, fun, started)
	}
	var targets []ast.Node
	if decl := w.p.staticDecl(pkg, call); decl != nil {
		targets = append(targets, decl)
	}
	targets = append(targets, w.p.fieldTargets(pkg, call)...)
	if id := calledIdent(call.Fun); id != nil {
		if f, ok := pkg.info.Uses[id].(*types.Func); ok {
			targets = append(targets, w.p.funcTargets(f)...)
		}
	}
	if fun := ast.Unparen(call.Fun); w.p.callsValue(pkg, fun) {
		targets = append(targets, w.resolve(pkg, label, fun)...)
	}
	inside, outside := w.split(targets)
	lexical := len(outside) == 0 && len(inside) > 0
	var values []ast.Node
	for _, arg := range call.Args {
		values = append(values, w.operand(pkg, label, arg, started, lexical)...)
	}
	if lexical {
		insideValues, outsideValues := w.split(values)
		inside, values = append(inside, insideValues...), outsideValues
	}
	for _, node := range inside {
		w.visit(node, started)
	}
	w.record(pkg, label, call.Fun, call, outside, values, started)
}

func (w *bootWalk) record(pkg *programPackage, label string, fun ast.Expr, call *ast.CallExpr, targets, values []ast.Node, started bool) {
	effect, reaches := "", map[string]string{}
	name := exprText(fun)
	at := w.p.position(call.Pos())
	if w.leaf(pkg, call) {
		effect = name + " at " + at
	}
	for _, node := range append(slices.Clone(targets), values...) {
		if effect == "" && w.effects.has(node) {
			effect = w.p.describe(w.effects, node)
		}
	}
	for _, node := range targets {
		for target, found := range w.reaches {
			if _, seen := reaches[target]; !seen && found.has(node) {
				reaches[target] = w.p.describe(found, node)
			}
		}
	}
	if effect == "" && len(reaches) == 0 {
		return
	}
	id := label + ": " + name + "\x00" + at
	c := w.calls[id]
	if c == nil {
		c = &Call{Key: label + ": " + name, At: at, Effect: effect, Reaches: reaches}
		w.calls[id] = c
	}
	c.Started = c.Started || started
}
