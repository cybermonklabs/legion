package program

import (
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"
)

// What a body does with what its variables reach. A value a call is handed can change what its
// caller holds only through the memory a copy of it shares with the caller's (SharesMemory), and
// only as far below the value as its type reaches (VarFlow.Bound). ReadThrough reads in a body
// each write of a variable or of what it reaches, with how far below the variable's own storage it
// writes, and each place what a variable reaches goes on: to a call, to another variable, to a
// place no variable of the body holds, to a result, with how far below the value that memory lies
// (Carried). ThroughRead.Depths reads from those how far below each variable's storage the memory
// of a set of roots can lie, so that a write into a value the body makes itself, which only holds
// that memory further down, changes none of it. recordThrough reads from it, for each declared
// function, what its body and each function of the module it hands a parameter to do with what
// the parameter reaches (Package.Through). The capability census reads both for the calls a judge
// makes between a translation's call and its later call (Translation.Later).

// unbounded is a depth past any the read counts: a write whose place it cannot count, and how far
// below a value a type that reaches itself, an interface or a func lets a write reach.
const unbounded = 1 << 20

// depthCap is the deepest a variable's depth is kept at: a deeper one is kept at it, which holds
// more memory, not less, and so ends ThroughRead.Depths.
const depthCap = 8

// ThroughRead is what a body, its function literals' bodies included, does with what its
// variables reach (ReadThrough).
type ThroughRead struct {
	Writes []VarWrite
	Flows  []VarFlow
}

// VarWrite is a place that writes Var or what it reaches: Target as the source writes it, and
// Value, the value it assigns, nil where it assigns no one value of its own (a step by ++ or --,
// the taking of an address, a range's, one of several results, a declaration with no value, an
// assignment with an operator, a write of a part). Depth is how many indirections lie between
// Var's own storage and the storage the write changes: 0 for Var, or a field or an element of an
// array it holds, one more for each pointer, slice, map or channel read on the way, unbounded
// where the read cannot count them; a builtin's (copy, clear, delete, close) or a send's write is
// one below its operand. Defines marks Var's declaration and Addressed the taking of an address,
// which writes nothing itself. Through marks a write of a part of Var or of what it reaches
// rather than of Var itself.
type VarWrite struct {
	At                          token.Pos
	Var                         *types.Var
	Target, Value               ast.Expr
	Depth                       int
	Defines, Addressed, Through bool
}

// FlowKind is where what a variable reaches goes at a VarFlow.
type FlowKind int

const (
	// FlowHand is a call handed it, as an argument or as its receiver.
	FlowHand FlowKind = iota + 1
	// FlowLink is a variable of the body, To, that comes to reach it: assigned it, or a field, an
	// element or a pointee of it assigned it, or a range's variable over it, or a literal's
	// parameter the literal is called in place with it.
	FlowLink
	// FlowStore is a place no variable of the body holds: a package-level variable, a channel, a
	// method value that keeps its receiver, a result of a function literal, a part of a call's
	// result.
	FlowStore
	// FlowReturn is a result of the body's function.
	FlowReturn
)

// VarFlow is a place where what each of From reaches goes on, of Kind, at At: for FlowLink into
// To, where Into marks a store into a part of To or of what it reaches (a field, an element or a
// pointee, or copy's destination), Place below To's own storage (-1 where the read cannot count
// it), rather than a value To takes; for FlowHand into Call's parameter Param, -1 for its
// receiver, as Arg, the argument or the receiver as the source writes it; for FlowStore and
// FlowReturn, Arg is the value stored or returned. Bound is how far below the value handed, stored
// or returned a write through it can reach, by its type.
type VarFlow struct {
	Kind  FlowKind
	At    token.Pos
	From  []Carried
	To    *types.Var
	Into  bool
	Place int
	Call  *ast.CallExpr
	Param int
	Arg   ast.Expr
	Bound int
}

// Carried is a variable whose memory a value can hold: from Reach below the variable's own storage
// (0 for the storage itself, as its address holds it), that memory lying Depth below the value (1
// for the value's own pointee); directly, or through the result of each call of Via, which holds
// it only where that call's callee answers what it is handed at the parameter (CallArg).
type Carried struct {
	Var          *types.Var
	Via          []CallArg
	Reach, Depth int
}

// CallArg is a call's parameter, by its index in the callee's signature, -1 for the receiver, and
// the operand Arg the call is handed there.
type CallArg struct {
	Call  *ast.CallExpr
	Param int
	Arg   ast.Expr
}

// Holds reports whether a value holds what c.Var reaches, where returns says whether a call's
// callee answers what the parameter it is handed reaches.
func (c Carried) Holds(returns func(CallArg) bool) bool {
	return !slices.ContainsFunc(c.Via, func(via CallArg) bool { return !returns(via) })
}

// Below is how far below the value memory lies that c.Var holds depth below its own storage, or
// further down.
func (c Carried) Below(depth int) int {
	return c.Depth + max(0, depth-c.Reach)
}

// Changes reports whether w changes memory of the roots depths reads (ThroughRead.Depths): it
// writes no higher than that memory lies below its variable. The taking of an address changes the
// memory only of a root's own storage.
func (w VarWrite) Changes(depths map[*types.Var]int) bool {
	depth, ok := depths[w.Var]
	if !ok {
		return false
	}
	if w.Addressed {
		return depth == 0
	}
	return depth <= w.Depth
}

// Reaching is the first of f.From whose value holds memory of the roots depths reads
// (ThroughRead.Depths) no further below it than a write through it can reach (VarFlow.Bound),
// through calls whose callees answer it (Carried.Holds); false for none.
func (f VarFlow) Reaching(depths map[*types.Var]int, returns func(CallArg) bool) (Carried, bool) {
	for _, each := range f.From {
		if depth, ok := depths[each.Var]; ok && each.Below(depth) <= f.Bound && each.Holds(returns) {
			return each, true
		}
	}
	return Carried{}, false
}

// SharesMemory reports whether a copy of a value of type t can reach memory the value reaches: t
// holds a pointer, a slice, a map, a channel, a func, an interface or an unsafe.Pointer, itself or
// through a field or an element of an array. A string is immutable, so it shares none.
func SharesMemory(t types.Type) bool {
	return sharesMemory(t, map[types.Type]bool{})
}

func sharesMemory(t types.Type, seen map[types.Type]bool) bool {
	if t == nil {
		return true
	}
	if seen[t] {
		return false
	}
	seen[t] = true
	switch u := t.Underlying().(type) {
	case *types.Basic:
		return u.Kind() == types.UnsafePointer
	case *types.Struct:
		for field := range u.Fields() {
			if sharesMemory(field.Type(), seen) {
				return true
			}
		}
		return false
	case *types.Array:
		return sharesMemory(u.Elem(), seen)
	case *types.Tuple:
		for each := range u.Variables() {
			if sharesMemory(each.Type(), seen) {
				return true
			}
		}
		return false
	}
	return true
}

// ReadThrough reads body (ThroughRead).
func ReadThrough(info *types.Info, body *ast.BlockStmt) *ThroughRead {
	return readThrough(info, body, map[types.Type]int{})
}

// readThrough reads body, keeping each type's bound in bounds (typeBound).
func readThrough(info *types.Info, body *ast.BlockStmt, bounds map[types.Type]int) *ThroughRead {
	t := &throughReader{info: info, read: &ThroughRead{}, called: map[*ast.SelectorExpr]bool{}, bounds: bounds}
	var held []ast.Node
	literals := 0
	ast.Inspect(body, func(visited ast.Node) bool {
		if visited == nil {
			if _, ok := held[len(held)-1].(*ast.FuncLit); ok {
				literals--
			}
			held = held[:len(held)-1]
			return true
		}
		held = append(held, visited)
		switch x := visited.(type) {
		case *ast.FuncLit:
			literals++
		case *ast.AssignStmt:
			t.assign(x)
		case *ast.ValueSpec:
			for index, name := range x.Names {
				var value ast.Expr
				if len(x.Names) == len(x.Values) {
					value = x.Values[index]
				}
				t.write(name.Pos(), name, VarWrite{Value: value, Defines: true})
				if value != nil {
					t.link(name.Pos(), name, value, t.carried(value))
				}
			}
		case *ast.IncDecStmt:
			t.write(x.Pos(), x.X, VarWrite{})
		case *ast.RangeStmt:
			from := t.carried(x.X)
			if typ := info.TypeOf(x.X); typ != nil {
				switch u := typ.Underlying().(type) {
				case *types.Slice, *types.Map, *types.Chan:
					from = deref(from)
				case *types.Pointer:
					if _, array := u.Elem().Underlying().(*types.Array); array {
						from = deref(from)
					}
				}
			}
			for _, target := range []ast.Expr{x.Key, x.Value} {
				if target != nil {
					t.write(x.Pos(), target, VarWrite{Defines: x.Tok == token.DEFINE})
					t.link(x.Pos(), target, nil, from)
				}
			}
		case *ast.UnaryExpr:
			if x.Op == token.AND {
				t.write(x.Pos(), x.X, VarWrite{Addressed: true})
			}
		case *ast.SendStmt:
			t.writeBelow(x.Pos(), x.Chan)
			t.flow(VarFlow{Kind: FlowStore, At: x.Pos(), From: t.carried(x.Value), Arg: x.Value, Bound: t.bound(x.Value)})
		case *ast.TypeSwitchStmt:
			// Each clause declares a variable of its own (types.Info.Implicits), which holds what
			// the switched operand reaches.
			if assign, ok := x.Assign.(*ast.AssignStmt); ok && len(assign.Rhs) == 1 {
				if assert, ok := ast.Unparen(assign.Rhs[0]).(*ast.TypeAssertExpr); ok {
					from := t.carried(assert.X)
					for _, clause := range x.Body.List {
						if variable, ok := info.Implicits[clause].(*types.Var); ok && SharesMemory(variable.Type()) {
							t.flow(VarFlow{Kind: FlowLink, At: clause.Pos(), From: from, To: variable})
						}
					}
				}
			}
		case *ast.CallExpr:
			t.call(x)
		case *ast.SelectorExpr:
			if selection := info.Selections[x]; selection != nil && selection.Kind() == types.MethodVal && !t.called[x] {
				t.flow(VarFlow{Kind: FlowStore, At: x.Pos(), From: t.receiver(x, selection), Arg: x.X, Bound: t.receiverBound(x, selection)})
			}
		case *ast.ReturnStmt:
			kind := FlowReturn
			if literals > 0 {
				kind = FlowStore
			}
			for _, result := range x.Results {
				t.flow(VarFlow{Kind: kind, At: x.Pos(), From: t.carried(result), Arg: result, Bound: t.bound(result)})
			}
		}
		return true
	})
	return t.read
}

// throughReader reads one body; called marks each method selector a call's function is, and
// bounds keeps each type's bound (typeBound).
type throughReader struct {
	info   *types.Info
	read   *ThroughRead
	called map[*ast.SelectorExpr]bool
	bounds map[types.Type]int
}

func (t *throughReader) flow(flow VarFlow) {
	if len(flow.From) > 0 {
		t.read.Flows = append(t.read.Flows, flow)
	}
}

// bound is how far below the value of expression a write through it can reach (typeBound).
func (t *throughReader) bound(expression ast.Expr) int {
	return typeBound(t.info.TypeOf(expression), t.bounds)
}

// receiverBound is how far below the receiver a call of selector's method is handed a write
// through it can reach: the method's receiver's type, or the operand's for an interface's method.
func (t *throughReader) receiverBound(selector *ast.SelectorExpr, selection *types.Selection) int {
	if method, ok := selection.Obj().(*types.Func); ok && !types.IsInterface(method.Signature().Recv().Type()) {
		return typeBound(method.Signature().Recv().Type(), t.bounds)
	}
	return t.bound(selector.X)
}

// write keeps a write of target at at, where target roots at a variable (place).
func (t *throughReader) write(at token.Pos, target ast.Expr, write VarWrite) {
	root, depth, exact := t.place(target)
	if root == nil {
		return
	}
	if !exact {
		depth = unbounded
	}
	_, bare := ast.Unparen(target).(*ast.Ident)
	write.At, write.Var, write.Target, write.Depth = at, root, target, depth
	write.Through = write.Through || !bare
	if !bare {
		write.Value, write.Defines = nil, false
	}
	t.read.Writes = append(t.read.Writes, write)
}

// writeBelow keeps a write of what the value of target points to, a builtin's or a send's.
func (t *throughReader) writeBelow(at token.Pos, target ast.Expr) {
	root, depth, exact := t.place(target)
	if root == nil {
		return
	}
	if exact {
		depth++
	} else {
		depth = unbounded
	}
	t.read.Writes = append(t.read.Writes, VarWrite{At: at, Var: root, Target: target, Depth: depth, Through: true})
}

func (t *throughReader) assign(x *ast.AssignStmt) {
	for index, target := range x.Lhs {
		if ident, ok := ast.Unparen(target).(*ast.Ident); ok && ident.Name == "_" {
			continue
		}
		var value ast.Expr
		switch {
		case len(x.Lhs) == len(x.Rhs):
			value = x.Rhs[index]
		case len(x.Rhs) == 1:
			value = x.Rhs[0]
		}
		write := VarWrite{}
		if ident, ok := ast.Unparen(target).(*ast.Ident); ok {
			defined := t.info.Defs[ident]
			write.Defines = defined != nil && defined == t.info.ObjectOf(ident)
		}
		plain := x.Tok == token.ASSIGN || x.Tok == token.DEFINE
		if plain && len(x.Lhs) == len(x.Rhs) {
			write.Value = value
		}
		t.write(x.Pos(), target, write)
		if plain && value != nil {
			stored := value
			if len(x.Lhs) != len(x.Rhs) {
				stored = nil
			}
			t.link(x.Pos(), target, stored, t.carried(value))
		}
	}
}

// link keeps from, the value value (nil where it is one of several results), going into target:
// a link to the variable target roots at, into a part of it where target names one, or a store
// where that is a package-level variable or none, as a part of a call's result. A target whose
// type shares no memory takes a copy, which shares nothing, and so does a name that declares no
// variable of its own (a type switch's, whose clauses declare one each).
func (t *throughReader) link(at token.Pos, target, value ast.Expr, from []Carried) {
	if len(from) == 0 || !SharesMemory(t.info.TypeOf(target)) {
		return
	}
	root, depth, exact := t.place(target)
	_, bare := ast.Unparen(target).(*ast.Ident)
	if bare && root == nil {
		return
	}
	if root == nil || packageLevel(root) {
		stored := value
		if stored == nil {
			stored = target
		}
		t.flow(VarFlow{Kind: FlowStore, At: at, From: from, Arg: stored, Bound: t.bound(stored)})
		return
	}
	if bare {
		t.flow(VarFlow{Kind: FlowLink, At: at, From: from, To: root})
		return
	}
	if !exact {
		depth = -1
	}
	t.flow(VarFlow{Kind: FlowLink, At: at, From: from, To: root, Into: true, Place: depth})
}

func (t *throughReader) call(c *ast.CallExpr) {
	info := t.info
	if value, ok := info.Types[c.Fun]; ok && value.IsType() {
		return
	}
	fun := ast.Unparen(c.Fun)
	if lit, ok := fun.(*ast.FuncLit); ok {
		signature, _ := info.TypeOf(lit).(*types.Signature)
		for index, argument := range c.Args {
			if param := paramVar(signature, index); param != nil && SharesMemory(param.Type()) {
				t.flow(VarFlow{Kind: FlowLink, At: c.Pos(), From: t.carried(argument), To: param})
			}
		}
		return
	}
	if ident, ok := fun.(*ast.Ident); ok {
		if builtin, ok := info.Uses[ident].(*types.Builtin); ok {
			switch builtin.Name() {
			case "copy":
				if len(c.Args) == 2 {
					t.writeBelow(c.Pos(), c.Args[0])
					from := deref(t.carried(c.Args[1]))
					root, depth, exact := t.place(c.Args[0])
					switch {
					case root == nil || packageLevel(root):
						t.flow(VarFlow{Kind: FlowStore, At: c.Pos(), From: from, Arg: c.Args[0], Bound: t.bound(c.Args[0])})
					case exact:
						t.flow(VarFlow{Kind: FlowLink, At: c.Pos(), From: from, To: root, Into: true, Place: depth + 1})
					default:
						t.flow(VarFlow{Kind: FlowLink, At: c.Pos(), From: from, To: root, Into: true, Place: -1})
					}
				}
			case "clear", "delete", "close":
				if len(c.Args) > 0 {
					t.writeBelow(c.Pos(), c.Args[0])
				}
			}
			return
		}
	}
	var handed []Carried
	if selector, ok := fun.(*ast.SelectorExpr); ok {
		if selection := info.Selections[selector]; selection != nil && selection.Kind() == types.MethodVal {
			t.called[selector] = true
			receiver := t.receiver(selector, selection)
			handed = append(handed, receiver...)
			t.flow(VarFlow{Kind: FlowHand, At: c.Pos(), From: receiver, Call: c, Param: -1, Arg: selector.X, Bound: t.receiverBound(selector, selection)})
		}
	}
	for index, argument := range c.Args {
		from := t.carried(argument)
		handed = append(handed, from...)
		t.flow(VarFlow{Kind: FlowHand, At: c.Pos(), From: from, Call: c, Param: throughParam(info, c, index), Arg: argument, Bound: t.bound(argument)})
	}
	// The callee can call a literal it is handed with what it holds of its other operands.
	for _, argument := range c.Args {
		lit, ok := ast.Unparen(argument).(*ast.FuncLit)
		if !ok {
			continue
		}
		signature, _ := info.TypeOf(lit).(*types.Signature)
		for param := range signature.Params().Variables() {
			if SharesMemory(param.Type()) {
				t.flow(VarFlow{Kind: FlowLink, At: c.Pos(), From: handed, To: param})
			}
		}
	}
}

// receiver is what a call of selector's method is handed as its receiver: the address of the
// operand where the method takes a pointer and the operand is none, else the operand.
func (t *throughReader) receiver(selector *ast.SelectorExpr, selection *types.Selection) []Carried {
	method, ok := selection.Obj().(*types.Func)
	if ok {
		_, pointerReceiver := method.Signature().Recv().Type().(*types.Pointer)
		_, pointerOperand := selection.Recv().Underlying().(*types.Pointer)
		if pointerReceiver && !pointerOperand {
			return t.address(selector.X)
		}
	}
	return t.carried(selector.X)
}

// address is what the address of target holds: the storage of the variable it roots at, as far
// below it as target lies; nothing where it roots at none.
func (t *throughReader) address(target ast.Expr) []Carried {
	root, depth, exact := t.place(target)
	if root == nil {
		return nil
	}
	if !exact {
		depth = 0
	}
	return []Carried{{Var: root, Reach: depth, Depth: 1}}
}

// place is the variable whose storage target's storage lies in, depth indirections below it:
// target itself for a variable, a field of it or an element of an array it holds, one more for
// what each pointer, slice or map read on the way holds; exact is false where the read cannot
// count them (a slice of an array).
func (t *throughReader) place(target ast.Expr) (root *types.Var, depth int, exact bool) {
	info := t.info
	switch x := ast.Unparen(target).(type) {
	case *ast.Ident:
		variable, _ := info.ObjectOf(x).(*types.Var)
		if variable == nil || variable.IsField() {
			return nil, 0, false
		}
		return variable, 0, true
	case *ast.SelectorExpr:
		if variable, ok := info.Uses[x.Sel].(*types.Var); ok && !variable.IsField() {
			return variable, 0, true
		}
		selection := info.Selections[x]
		if selection == nil || selection.Kind() != types.FieldVal {
			return nil, 0, false
		}
		root, depth, exact = t.place(x.X)
		return root, depth + indirections(selection), exact
	case *ast.IndexExpr:
		typ := info.TypeOf(x.X)
		if typ == nil {
			return nil, 0, false
		}
		if _, function := typ.Underlying().(*types.Signature); function {
			return nil, 0, false
		}
		root, depth, exact = t.place(x.X)
		if _, array := typ.Underlying().(*types.Array); !array {
			depth++
		}
		return root, depth, exact
	case *ast.StarExpr:
		root, depth, exact = t.place(x.X)
		return root, depth + 1, exact
	case *ast.TypeAssertExpr:
		return t.place(x.X)
	case *ast.SliceExpr:
		root, depth, exact = t.place(x.X)
		if typ := info.TypeOf(x.X); typ != nil {
			if _, array := typ.Underlying().(*types.Array); array {
				exact = false
			}
		}
		return root, depth, exact
	}
	return nil, 0, false
}

// indirections is how many pointers selection reads on its way to its field.
func indirections(selection *types.Selection) int {
	count := 0
	typ := selection.Recv()
	for _, index := range selection.Index() {
		if pointer, ok := typ.Underlying().(*types.Pointer); ok {
			count++
			typ = pointer.Elem()
		}
		structure, ok := typ.Underlying().(*types.Struct)
		if !ok {
			return count
		}
		typ = structure.Field(index).Type()
	}
	return count
}

// carried is each variable whose memory the value of expression can hold (Carried); none where a
// copy of the value shares no memory.
func (t *throughReader) carried(expression ast.Expr) []Carried {
	info := t.info
	if typ := info.TypeOf(expression); typ != nil && !SharesMemory(typ) {
		return nil
	}
	if slice, ok := ast.Unparen(expression).(*ast.SliceExpr); ok {
		if typ := info.TypeOf(slice.X); typ != nil {
			if _, array := typ.Underlying().(*types.Array); array {
				return t.address(slice.X)
			}
		}
		return t.carried(slice.X)
	}
	if root, depth, exact := t.place(expression); root != nil {
		if !exact {
			depth = -1
		}
		return []Carried{{Var: root, Reach: depth + 1, Depth: 1}}
	}
	switch x := ast.Unparen(expression).(type) {
	case *ast.SelectorExpr:
		selection := info.Selections[x]
		switch {
		case selection == nil:
			return nil
		case selection.Kind() == types.FieldVal:
			from := t.carried(x.X)
			for range indirections(selection) {
				from = deref(from)
			}
			return from
		case selection.Kind() == types.MethodVal:
			return t.receiver(x, selection)
		}
		return t.carried(x.X)
	case *ast.IndexExpr:
		typ := info.TypeOf(x.X)
		if typ == nil {
			return nil
		}
		switch typ.Underlying().(type) {
		case *types.Signature:
			return nil
		case *types.Array:
			return t.carried(x.X)
		}
		return deref(t.carried(x.X))
	case *ast.StarExpr:
		return deref(t.carried(x.X))
	case *ast.TypeAssertExpr:
		return t.carried(x.X)
	case *ast.UnaryExpr:
		switch x.Op {
		case token.AND:
			if root, _, _ := t.place(x.X); root != nil {
				return t.address(x.X)
			}
			return wrap(t.carried(x.X))
		case token.ARROW:
			return deref(t.carried(x.X))
		}
	case *ast.CompositeLit:
		var all []Carried
		for _, element := range x.Elts {
			if pair, ok := element.(*ast.KeyValueExpr); ok {
				all = append(all, t.carried(pair.Key)...)
				element = pair.Value
			}
			all = append(all, t.carried(element)...)
		}
		if typ := info.TypeOf(x); typ != nil {
			switch typ.Underlying().(type) {
			case *types.Slice, *types.Map, *types.Pointer:
				return wrap(all)
			}
		}
		return all
	case *ast.CallExpr:
		return t.callResult(x)
	}
	return nil
}

// deref is what an element, a pointee or a received value of a value that holds from holds.
func deref(from []Carried) []Carried {
	out := make([]Carried, len(from))
	for index, each := range from {
		if each.Depth > 1 {
			each.Depth--
		} else {
			each.Reach++
		}
		out[index] = each
	}
	return out
}

// wrap is what a value holds that keeps a value that holds from in fresh storage of its own: a
// pointer to a composite literal, or a slice or a map literal.
func wrap(from []Carried) []Carried {
	out := make([]Carried, len(from))
	for index, each := range from {
		each.Depth++
		out[index] = each
	}
	return out
}

// callResult is what c's result can hold: a conversion's operand, append's operands, and what
// each argument and the receiver of any other call carry, through c (Carried.Via), no further
// below the result than its own pointee.
func (t *throughReader) callResult(c *ast.CallExpr) []Carried {
	info := t.info
	if value, ok := info.Types[c.Fun]; ok && value.IsType() {
		if len(c.Args) == 1 {
			return t.carried(c.Args[0])
		}
		return nil
	}
	fun := ast.Unparen(c.Fun)
	if ident, ok := fun.(*ast.Ident); ok {
		if builtin, ok := info.Uses[ident].(*types.Builtin); ok {
			var all []Carried
			if builtin.Name() == "append" {
				for index, argument := range c.Args {
					from := t.carried(argument)
					switch {
					case index == 0:
					case index == len(c.Args)-1 && c.Ellipsis.IsValid():
						from = wrap(deref(from))
					default:
						from = wrap(from)
					}
					all = append(all, from...)
				}
			}
			return all
		}
	}
	via := func(param int, arg ast.Expr, from []Carried) []Carried {
		out := make([]Carried, len(from))
		for index, each := range from {
			out[index] = Carried{Var: each.Var, Via: append(slices.Clone(each.Via), CallArg{Call: c, Param: param, Arg: arg}), Reach: each.Reach, Depth: 1}
		}
		return out
	}
	var all []Carried
	if selector, ok := fun.(*ast.SelectorExpr); ok {
		if selection := info.Selections[selector]; selection != nil && selection.Kind() == types.MethodVal {
			all = append(all, via(-1, selector.X, t.receiver(selector, selection))...)
		}
	}
	for index, argument := range c.Args {
		all = append(all, via(throughParam(info, c, index), argument, t.carried(argument))...)
	}
	return all
}

// ThroughRoot is the variable a write of target writes: the variable target names, or the one
// whose field, element or pointee it names; nil for none.
func ThroughRoot(info *types.Info, target ast.Expr) *types.Var {
	root, _, _ := (&throughReader{info: info}).place(target)
	return root
}

// paramVar is signature's parameter that argument index takes, its variadic one past its last.
func paramVar(signature *types.Signature, index int) *types.Var {
	if signature == nil || signature.Params().Len() == 0 {
		return nil
	}
	params := signature.Params()
	if index >= params.Len() {
		if !signature.Variadic() {
			return nil
		}
		index = params.Len() - 1
	}
	return params.At(index)
}

// throughParam is the index in its callee's signature of the parameter c's argument index takes:
// -1 for the receiver a method expression takes first, the variadic parameter past the last.
func throughParam(info *types.Info, c *ast.CallExpr, index int) int {
	shift := 0
	if selector, ok := ast.Unparen(c.Fun).(*ast.SelectorExpr); ok {
		if selection := info.Selections[selector]; selection != nil && selection.Kind() == types.MethodExpr {
			shift = 1
		}
	}
	if index < shift {
		return -1
	}
	index -= shift
	if typ := info.TypeOf(c.Fun); typ != nil {
		// A method expression's type takes the receiver as its first parameter.
		if signature, ok := typ.Underlying().(*types.Signature); ok && signature.Variadic() {
			return min(index, signature.Params().Len()-1-shift)
		}
	}
	return index
}

// Depths is, for each variable of the body whose storage, or what it reaches, can hold memory of
// roots, how far below its own storage that memory can lie, each root at the depth roots gives:
// 0 where its own storage is that memory, 1 where what it points to is. A variable that takes a
// value holds what the value holds (Carried.Below); a store into a part of a variable holds it
// that much further below the variable (VarFlow.Place), and where that part is memory of the
// roots, what the stored value reaches becomes theirs too. A link through calls holds only where
// returns says each of those calls' callees answers what it is handed there (Carried.Holds).
func (t *ThroughRead) Depths(roots map[*types.Var]int, returns func(CallArg) bool) map[*types.Var]int {
	depths := maps.Clone(roots)
	lower := func(variable *types.Var, depth int) bool {
		depth = min(depth, depthCap)
		if old, ok := depths[variable]; ok && old <= depth {
			return false
		}
		depths[variable] = depth
		return true
	}
	held := map[*Carried]bool{}
	holds := func(each *Carried) bool {
		if len(each.Via) == 0 {
			return true
		}
		answer, ok := held[each]
		if !ok {
			answer = each.Holds(returns)
			held[each] = answer
		}
		return answer
	}
	for grew := true; grew; {
		grew = false
		for index := range t.Flows {
			flow := &t.Flows[index]
			if flow.Kind != FlowLink {
				continue
			}
			for at := range flow.From {
				each := &flow.From[at]
				if depth, ok := depths[each.Var]; ok && holds(each) {
					value := each.Below(depth)
					if flow.Into {
						value += max(0, flow.Place)
					}
					grew = lower(flow.To, value) || grew
				}
				if flow.Into {
					if depth, ok := depths[flow.To]; ok && (flow.Place < 0 || depth <= flow.Place) && holds(each) {
						grew = lower(each.Var, each.Reach) || grew
					}
				}
			}
		}
	}
	return depths
}
