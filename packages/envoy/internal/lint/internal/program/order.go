package program

import (
	"go/ast"
	"iter"
	"math/bits"
)

// pathWalk reads one function body in path order, as the deleted copy-lock guard's statement
// walk read it (orderCheck, copy_lock_order_test.go): each statement from what can come before
// it, an if, a for, a range, a switch and a select each merging what their branches leave, a
// path ending at a return and at a call of panic, a go and a defer statement passed over, and a
// for's and a range's body read twice, the second time from what the first left. Where the guard
// carried the locks taken so far, the walk carries the calls read so far, and records at each
// call every call that can come before it on some path: a rule then asks of those calls what the
// guard asked of the locks, once it knows what each call runs.
type pathWalk struct {
	calls map[*ast.CallExpr]*call
	next  int
	now   bitset
}

// walkPaths reads n's body, setting each call's first and after.
func walkPaths(n *node) {
	w := &pathWalk{calls: map[*ast.CallExpr]*call{}}
	for _, c := range n.calls {
		w.calls[c.expr] = c
	}
	w.statements(n.body.List, nil)
}

// statements reads list from before, returning what can have been read after it and whether
// every path through it ends.
func (w *pathWalk) statements(list []ast.Stmt, before bitset) (bitset, bool) {
	for _, statement := range list {
		var ended bool
		before, ended = w.statement(statement, before)
		if ended {
			return before, true
		}
	}
	return before, false
}

func (w *pathWalk) statement(statement ast.Stmt, before bitset) (bitset, bool) {
	w.now = before
	switch s := statement.(type) {
	case *ast.ReturnStmt:
		for _, result := range s.Results {
			w.evaluate(result)
		}
		return w.now, true
	case *ast.BlockStmt:
		return w.statements(s.List, before)
	case *ast.LabeledStmt:
		return w.statement(s.Stmt, before)
	case *ast.GoStmt, *ast.DeferStmt, *ast.EmptyStmt:
		return before, false
	case *ast.ExprStmt:
		w.evaluate(s.X)
		if c, ok := s.X.(*ast.CallExpr); ok {
			if ident, ok := c.Fun.(*ast.Ident); ok && ident.Name == "panic" {
				return w.now, true
			}
		}
		return w.now, false
	case *ast.IfStmt:
		if s.Init != nil {
			before, _ = w.statement(s.Init, before)
		}
		w.now = before
		w.evaluate(s.Cond)
		before = w.now
		thenAfter, thenEnded := w.statements(s.Body.List, before)
		elseAfter, elseEnded := before, false
		if s.Else != nil {
			elseAfter, elseEnded = w.statement(s.Else, before)
		}
		return merged([]bitset{thenAfter, elseAfter}, []bool{thenEnded, elseEnded})
	case *ast.ForStmt:
		if s.Init != nil {
			before, _ = w.statement(s.Init, before)
		}
		w.now = before
		w.evaluate(s.Cond)
		before = w.now
		once, _ := w.statements(s.Body.List, before)
		if s.Post != nil {
			once, _ = w.statement(s.Post, once)
		}
		again, _ := w.statements(s.Body.List, before.union(once))
		return before.union(once).union(again), false
	case *ast.RangeStmt:
		w.evaluate(s.X)
		before = w.now
		once, _ := w.statements(s.Body.List, before)
		again, _ := w.statements(s.Body.List, before.union(once))
		return before.union(once).union(again), false
	case *ast.SwitchStmt:
		if s.Init != nil {
			before, _ = w.statement(s.Init, before)
		}
		w.now = before
		w.evaluate(s.Tag)
		return w.clauses(s.Body, w.now)
	case *ast.TypeSwitchStmt:
		if s.Init != nil {
			before, _ = w.statement(s.Init, before)
		}
		before, _ = w.statement(s.Assign, before)
		return w.clauses(s.Body, before)
	case *ast.SelectStmt:
		return w.clauses(s.Body, before)
	default:
		w.evaluate(statement)
		return w.now, false
	}
}

// clauses reads a switch's or a select's clauses, each from before; a switch with no default can
// also run none of them.
func (w *pathWalk) clauses(body *ast.BlockStmt, before bitset) (bitset, bool) {
	var afters []bitset
	var ended []bool
	exhaustive := false
	for _, clause := range body.List {
		start := before
		var list []ast.Stmt
		switch typed := clause.(type) {
		case *ast.CaseClause:
			exhaustive = exhaustive || typed.List == nil
			w.now = start
			for _, expression := range typed.List {
				w.evaluate(expression)
			}
			start, list = w.now, typed.Body
		case *ast.CommClause:
			exhaustive = exhaustive || typed.Comm == nil
			if typed.Comm != nil {
				start, _ = w.statement(typed.Comm, start)
			}
			list = typed.Body
		}
		after, end := w.statements(list, start)
		afters, ended = append(afters, after), append(ended, end)
	}
	if !exhaustive {
		afters, ended = append(afters, before), append(ended, false)
	}
	return merged(afters, ended)
}

// merged is what the paths that do not end leave, and whether all of them end.
func merged(afters []bitset, ended []bool) (bitset, bool) {
	var result bitset
	all := true
	for index, after := range afters {
		if ended[index] {
			continue
		}
		all = false
		result = result.union(after)
	}
	return result, all
}

// evaluate reads the calls in node in the order they run: a call's receiver and arguments before
// the call. A function literal runs only where it is called or passed.
func (w *pathWalk) evaluate(node ast.Node) {
	if node == nil {
		return
	}
	ast.Inspect(node, func(child ast.Node) bool {
		switch n := child.(type) {
		case *ast.FuncLit:
			return false
		case *ast.CallExpr:
			switch fun := ast.Unparen(n.Fun).(type) {
			case *ast.SelectorExpr:
				w.evaluate(fun.X)
			case *ast.FuncLit:
			default:
				w.evaluate(fun)
			}
			for _, argument := range n.Args {
				w.evaluate(argument)
			}
			w.call(n)
			return false
		}
		return true
	})
}

// call records what can come before c and adds c to what has been read.
func (w *pathWalk) call(expression *ast.CallExpr) {
	c := w.calls[expression]
	if c == nil {
		return
	}
	if c.first < 0 {
		c.first = w.next
		w.next++
	}
	c.after = c.after.union(w.now)
	w.now = w.now.with(c.first)
}

// bitset is a set of small non-negative integers. A set is never changed once made, since the
// walk's states share them.
type bitset []uint64

// union is the set of s and t.
func (s bitset) union(t bitset) bitset {
	switch {
	case len(t) == 0:
		return s
	case len(s) == 0:
		return t
	}
	out := make(bitset, max(len(s), len(t)))
	copy(out, s)
	for index, word := range t {
		out[index] |= word
	}
	return out
}

// with is s and i.
func (s bitset) with(i int) bitset {
	out := make(bitset, max(len(s), i/64+1))
	copy(out, s)
	out[i/64] |= 1 << (i % 64)
	return out
}

// all is each member of s, in ascending order.
func (s bitset) all() iter.Seq[int] {
	return func(yield func(int) bool) {
		for index, word := range s {
			for word != 0 {
				bit := bits.TrailingZeros64(word)
				if !yield(index*64 + bit) {
					return
				}
				word &^= 1 << bit
			}
		}
	}
}
