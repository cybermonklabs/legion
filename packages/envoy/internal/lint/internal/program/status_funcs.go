package program

import (
	"go/ast"
	"go/token"
	"go/types"
	"slices"
)

// Where a func value comes from as the sink reads it (FuncOrigins): a function literal or a
// function, through the pointers and the slices, arrays and maps of func values that hold it, and
// the variables a function literal captures, read in the function that declares them.

// FuncValue is the function expression names, a func value passed to a call: a function literal
// (lit), a named function or a method of a concrete type (fn), either read through a local the
// body assigns once; both nil for any other func value.
func (s *Sink) FuncValue(expression ast.Expr) (lit *ast.FuncLit, fn *types.Func) {
	switch x := ast.Unparen(expression).(type) {
	case *ast.IndexExpr:
		if s.generic(x.X) {
			return s.FuncValue(x.X)
		}
	case *ast.IndexListExpr:
		if s.generic(x.X) {
			return s.FuncValue(x.X)
		}
	case *ast.FuncLit:
		return x, nil
	case *ast.Ident:
		if named, ok := s.info.Uses[x].(*types.Func); ok {
			return nil, named
		}
		if variable := s.localOf(x); variable != nil {
			if held := s.assignmentsOf(variable); !held.unread && len(held.values) == 1 && held.values[0].value != nil {
				return s.FuncValue(held.values[0].value)
			}
		}
	case *ast.SelectorExpr:
		selection, ok := s.info.Selections[x]
		if !ok {
			if named, ok := s.info.Uses[x.Sel].(*types.Func); ok {
				return nil, named
			}
			return nil, nil
		}
		method, ok := selection.Obj().(*types.Func)
		if ok && selection.Kind() != types.FieldVal && !types.IsInterface(selection.Recv()) {
			return nil, method
		}
	}
	return nil, nil
}

// funcValues is where expression, a func value of the body, comes from (FuncOrigins).
func (s *Sink) funcValues(expression ast.Expr, seen map[*types.Var]bool) []Origin {
	unread := []Origin{s.unreadOf(expression)}
	switch x := ast.Unparen(expression).(type) {
	case *ast.FuncLit:
		return []Origin{{Kind: ReadFunc, Expr: x}}
	case *ast.Ident:
		switch object := s.info.Uses[x].(type) {
		case *types.Nil:
			return []Origin{{Kind: ReadNil}}
		case *types.Func:
			return []Origin{{Kind: ReadFunc, Expr: x}}
		case *types.Var:
			origins := s.variable(object, x.Pos(), readsFunc, seen)
			for index := range origins {
				if origins[index].Kind == ReadUnread && origins[index].Name == "" {
					origins[index].Name = unread[0].Name
				}
			}
			return origins
		}
	case *ast.SelectorExpr:
		selection, ok := s.info.Selections[x]
		if !ok {
			switch object := s.info.Uses[x.Sel].(type) {
			case *types.Func:
				return []Origin{{Kind: ReadFunc, Expr: x}}
			case *types.Var:
				return s.variable(object, x.Pos(), readsFunc, seen)
			}
			return unread
		}
		switch {
		case selection.Kind() == types.FieldVal:
			return []Origin{{Kind: ReadStored, Var: selection.Obj().(*types.Var)}}
		case types.IsInterface(selection.Recv()) && selection.Kind() != types.MethodVal:
			return unread
		}
		return []Origin{{Kind: ReadFunc, Expr: x}}
	case *ast.IndexExpr:
		if s.generic(x.X) {
			return s.funcValues(x.X, seen)
		}
		return s.elements(x.X, seen)
	case *ast.IndexListExpr:
		if s.generic(x.X) {
			return s.funcValues(x.X, seen)
		}
	case *ast.CallExpr:
		if value, ok := s.info.Types[x.Fun]; ok && value.IsType() {
			if len(x.Args) == 1 {
				return s.funcValues(x.Args[0], seen)
			}
			return unread
		}
		return []Origin{s.result(x, 0, readsFunc, seen)}
	case *ast.StarExpr:
		if origins := s.pointees(x.X, map[*types.Var]bool{}); origins != nil {
			return origins
		}
	case *ast.TypeAssertExpr:
		if c, ok := ast.Unparen(x.X).(*ast.CallExpr); ok && x.Type != nil {
			if key := contextLoad(s.info, c); key != "" {
				return []Origin{{Kind: ReadStored, Name: key}}
			}
		}
	}
	return unread
}

// pointees is what expression, a pointer to a func value, points at, where every value the body
// gives it is a Load of a package-level variable or a field of a sync/atomic.Pointer (atomicLoad):
// what that variable or field holds (ReadStored), which the writes of its Store, Swap and
// CompareAndSwap give it (readStores); through a local the body gives such pointers alone, a nil
// pointer among them, whose dereference answers nothing. It is nil where any value is another.
func (s *Sink) pointees(expression ast.Expr, seen map[*types.Var]bool) []Origin {
	switch x := ast.Unparen(expression).(type) {
	case *ast.CallExpr:
		pointer := atomicLoad(s.info, x)
		if pointer == nil {
			return nil
		}
		if variable := storeVar(s.info, pointer); variable != nil && (packageLevel(variable) || variable.IsField()) {
			return []Origin{{Kind: ReadStored, Var: variable}}
		}
	case *ast.Ident:
		variable, ok := s.info.Uses[x].(*types.Var)
		if !ok || packageLevel(variable) || seen[variable] {
			return nil
		}
		seen[variable] = true
		held := s.assignmentsOf(variable)
		if held.unread || len(held.values) == 0 {
			return nil
		}
		origins := []Origin{}
		for _, each := range held.values {
			switch {
			case each.zero:
			case each.value != nil:
				more := s.pointees(each.value, seen)
				if more == nil {
					return nil
				}
				origins = append(origins, more...)
			default:
				return nil
			}
		}
		return origins
	}
	return nil
}

// elements is where each element of expression, a slice, an array or a map of func values of the
// body, comes from: each element of a literal, an append or a slicing; none of a make's, whose
// elements are nil until an append; through a variable (elementsOf); a field or a package-level
// variable, or an element of one of a nested slice or map type (ReadStored); and what slices.Clone
// or slices.Clip copies (copiedSlice). Any other is unread.
func (s *Sink) elements(expression ast.Expr, seen map[*types.Var]bool) []Origin {
	unread := []Origin{s.unreadOf(expression)}
	switch x := ast.Unparen(expression).(type) {
	case *ast.CompositeLit:
		var origins []Origin
		for _, element := range x.Elts {
			if pair, ok := element.(*ast.KeyValueExpr); ok {
				element = pair.Value
			}
			origins = append(origins, s.funcValues(element, seen)...)
		}
		return origins
	case *ast.Ident:
		variable, ok := s.info.Uses[x].(*types.Var)
		if !ok {
			if _, isNil := s.info.Uses[x].(*types.Nil); isNil {
				return []Origin{{Kind: ReadNil}}
			}
			return unread
		}
		return s.elementsOf(variable, unread, seen)
	case *ast.SelectorExpr:
		if selection, ok := s.info.Selections[x]; ok && selection.Kind() == types.FieldVal {
			return []Origin{{Kind: ReadStored, Var: selection.Obj().(*types.Var)}}
		}
		if variable, ok := s.info.Uses[x.Sel].(*types.Var); ok && packageLevel(variable) {
			return []Origin{{Kind: ReadStored, Var: variable}}
		}
	case *ast.IndexExpr:
		if root := storedRoot(s.info, x); root != nil && (root.IsField() || packageLevel(root)) && nested(root.Type()) {
			return []Origin{{Kind: ReadStored, Var: root}}
		}
	case *ast.SliceExpr:
		return s.elements(x.X, seen)
	case *ast.CallExpr:
		if copied := copiedSlice(s.info, x); copied != nil {
			return s.elements(copied, seen)
		}
		if s.builtin(x) == "make" {
			return []Origin{{Kind: ReadNil}}
		}
		if s.builtin(x) != "append" || len(x.Args) == 0 {
			return unread
		}
		origins := s.elements(x.Args[0], seen)
		if x.Ellipsis.IsValid() {
			if len(x.Args) != 2 {
				return unread
			}
			return append(origins, s.elements(x.Args[1], seen)...)
		}
		for _, element := range x.Args[1:] {
			origins = append(origins, s.funcValues(element, seen)...)
		}
		return origins
	}
	return unread
}

// elementsOf is where each element of variable comes from (elements): a package-level variable
// (ReadStored), the function's own variadic parameter, which the body never assigns
// (ReadVariadic), a variable a function literal captures, read in the function that declares it
// (ReadCapture, CapturedElements), and each value the body gives a local; unread, as unread names
// it, for any other parameter, and for a local the body writes an element of by its index.
func (s *Sink) elementsOf(variable *types.Var, unread []Origin, seen map[*types.Var]bool) []Origin {
	last := len(s.params) - 1
	switch {
	case packageLevel(variable):
		return []Origin{{Kind: ReadStored, Var: variable}}
	case s.variadic && last >= 0 && s.params[last] == variable && s.unassigned(last):
		return []Origin{{Kind: ReadVariadic, Value: last}}
	case variable.Pos() < s.body.Pos() || variable.Pos() >= s.body.End():
		if slices.Contains(s.params, variable) || slices.Contains(s.results, variable) || variable == s.recv {
			return unread
		}
		return []Origin{{Kind: ReadCapture, Var: variable, Elements: true}}
	case seen[variable]:
		return nil
	}
	seen[variable] = true
	held := s.assignmentsOf(variable)
	if held.unread {
		return unread
	}
	var origins []Origin
	for _, each := range held.values {
		switch {
		case each.zero:
		case each.value != nil:
			origins = append(origins, s.elements(each.value, seen)...)
		default:
			return unread
		}
	}
	return origins
}

// SpreadFuncs is where each element of expression, a slice of func values spread into a variadic
// call, comes from (elements).
func (s *Sink) SpreadFuncs(expression ast.Expr) []Origin {
	return s.elements(expression, map[*types.Var]bool{})
}

// copiedSlice is the slice c copies, a call of slices.Clone or slices.Clip, which holds the
// elements its argument does; nil for any other call.
func copiedSlice(info *types.Info, c *ast.CallExpr) ast.Expr {
	fun := ast.Unparen(c.Fun)
	if instance, ok := fun.(*ast.IndexExpr); ok {
		fun = ast.Unparen(instance.X)
	}
	selector, ok := fun.(*ast.SelectorExpr)
	if !ok || len(c.Args) != 1 {
		return nil
	}
	fn, ok := info.Uses[selector.Sel].(*types.Func)
	if !ok || fn.Pkg() == nil || fn.Pkg().Path() != "slices" || fn.Name() != "Clone" && fn.Name() != "Clip" {
		return nil
	}
	return c.Args[0]
}

// Captured is where variable, a parameter, the receiver or a local of the body that a function
// literal at at captures, comes from as a func value (FuncOrigins); ok is false where the body
// assigns it at or after at in a function literal, or takes its address. Where the body's own
// statements assign it at or after at, the literal can run after any of its values, so every
// value the body gives it counts, a call's result as that call's, as the body's own reads count
// them; otherwise the values before at. The one assignment at at it reads is of that literal
// itself (var walk func(); walk = func() { walk() }): the literal runs only once the assignment
// is done, so the variable holds it then.
func (s *Sink) Captured(variable *types.Var, at token.Pos) ([]Origin, bool) {
	held := s.assignmentsOf(variable)
	if held.unread {
		return nil, false
	}
	var own *ast.FuncLit
	readAt := at
	for _, each := range held.values {
		var assigned ast.Node
		switch {
		case each.value != nil:
			assigned = each.value
		case each.call != nil:
			assigned = each.call
		case each.element != nil:
			assigned = each.element
		}
		if lit, ok := ast.Unparen(each.value).(*ast.FuncLit); ok && lit.Pos() == at && own == nil {
			own = lit
			continue
		}
		if assigned == nil || assigned.End() <= at {
			continue
		}
		if inFuncLit(s.body, assigned.Pos()) {
			return nil, false
		}
		readAt = s.body.End()
	}
	origins := s.variable(variable, readAt, readsFunc, map[*types.Var]bool{})
	if own != nil {
		origins = append(origins, Origin{Kind: ReadFunc, Expr: own})
	}
	return origins, true
}

// inFuncLit reports whether at, a place in root, is inside a function literal root holds.
func inFuncLit(root ast.Node, at token.Pos) bool {
	inside := false
	ast.Inspect(root, func(visited ast.Node) bool {
		if inside || visited == nil || at < visited.Pos() || at >= visited.End() {
			return false
		}
		if _, literal := visited.(*ast.FuncLit); literal {
			inside = true
			return false
		}
		return true
	})
	return inside
}

// CapturedError is where variable, a parameter, a named result or a local of the body that a
// function literal captures as an error, comes from: every value the body gives it, in its own
// statements and in its literals', since the literal can run after any of them; ok is false where
// the body gives it a value it cannot follow or takes its address.
func (s *Sink) CapturedError(variable *types.Var) ([]Origin, bool) {
	if s.assignmentsOf(variable).unread {
		return nil, false
	}
	return s.variable(variable, s.body.End(), readsError, map[*types.Var]bool{}), true
}

// CapturedElements is where each element of variable, a slice, an array or a map of func values
// of the body that a function literal at at captures, comes from (elementsOf); ok is false where
// Captured's would be.
func (s *Sink) CapturedElements(variable *types.Var, at token.Pos) ([]Origin, bool) {
	held := s.assignmentsOf(variable)
	if held.unread {
		return nil, false
	}
	for _, each := range held.values {
		switch {
		case each.value != nil && each.value.End() > at, each.call != nil && each.call.End() > at, each.element != nil && each.element.End() > at:
			return nil, false
		}
	}
	return s.elementsOf(variable, []Origin{{Kind: ReadUnread, Name: "elements of " + variable.Name()}}, map[*types.Var]bool{}), true
}

// FuncReceiver is the receiver c, a call of a method of a func type, calls it on; nil for any
// other call.
func FuncReceiver(info *types.Info, c *ast.CallExpr) ast.Expr {
	selector, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr)
	if !ok {
		return nil
	}
	selection, ok := info.Selections[selector]
	if !ok || selection.Kind() != types.MethodVal {
		return nil
	}
	if _, isFunc := selection.Recv().Underlying().(*types.Signature); !isFunc {
		return nil
	}
	return selector.X
}

// generic reports whether expression names a generic function an index instantiates.
func (s *Sink) generic(expression ast.Expr) bool {
	var ident *ast.Ident
	switch x := ast.Unparen(expression).(type) {
	case *ast.Ident:
		ident = x
	case *ast.SelectorExpr:
		ident = x.Sel
	default:
		return false
	}
	_, instantiated := s.info.Instances[ident]
	return instantiated
}

// localOf is the local of the body expression names, nil for any other expression.
func (s *Sink) localOf(expression ast.Expr) *types.Var {
	ident, ok := ast.Unparen(expression).(*ast.Ident)
	if !ok {
		return nil
	}
	variable, ok := s.info.Uses[ident].(*types.Var)
	if !ok || packageLevel(variable) || variable.Pos() < s.body.Pos() || variable.Pos() >= s.body.End() {
		return nil
	}
	return variable
}

// literalElements is each element of expression where it is a slice or an array literal.
func (s *Sink) literalElements(expression ast.Expr) ([]ast.Expr, bool) {
	literal, ok := ast.Unparen(expression).(*ast.CompositeLit)
	if !ok {
		return nil, false
	}
	switch s.info.TypeOf(literal).Underlying().(type) {
	case *types.Slice, *types.Array:
	default:
		return nil, false
	}
	elements := make([]ast.Expr, len(literal.Elts))
	for index, element := range literal.Elts {
		if pair, ok := element.(*ast.KeyValueExpr); ok {
			element = pair.Value
		}
		elements[index] = element
	}
	return elements, true
}
