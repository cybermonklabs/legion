package program

import (
	"go/ast"
	"go/token"
	"go/types"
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
// one below its operand. Field is the field of Var, a struct, whose part the write changes, -1
// for none. Defines marks Var's declaration and Addressed the taking of an address, which writes
// nothing itself. Through marks a write of a part of Var or of what it reaches rather than of Var
// itself.
type VarWrite struct {
	At                          token.Pos
	Var                         *types.Var
	Target, Value               ast.Expr
	Depth, Field                int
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
	// FlowWrite is a write through a value no variable of the body holds, a call's result or a
	// literal's: *f() = v, f().x = v, f()[i] = v, or a builtin's or a send's write through one.
	FlowWrite
)

// VarFlow is a place where what each of From reaches goes on, of Kind, at At: for FlowLink into
// To, where Into marks a store into a part of To or of what it reaches (a field, an element or a
// pointee, or copy's destination), Place below To's own storage (-1 where the read cannot count
// it) and through its field ToField (-1 for none), rather than a value To takes; for FlowHand into
// Call's parameter Param, -1 for its receiver, as Arg, the argument or the receiver as the source
// writes it; for FlowStore and FlowReturn, Arg is the value stored or returned; for FlowWrite, Arg
// is the target written. Bound is how far below the value handed, stored or returned a write
// through it can reach, by its type, and for FlowWrite how far below the value written through the
// write lies, unbounded where the read cannot count it.
type VarFlow struct {
	Kind           FlowKind
	At             token.Pos
	From           []Carried
	To             *types.Var
	Into           bool
	Place, ToField int
	Call           *ast.CallExpr
	Param          int
	Arg            ast.Expr
	Bound          int
}

// Carried is a variable whose memory a value can hold: from Reach below the variable's own storage
// (0 for the storage itself, as its address holds it), through its field Field where the variable
// is a struct (-1 for through any part of it), that memory lying Depth below the value (1 for the
// value's own pointee); Lands is the field of the value, a struct, whose part holds it (-1 for
// none). The value holds it directly, or through the result of each call of Via, which holds it
// only where that call's callee answers what it is handed at the parameter (CallArg).
type Carried struct {
	Var          *types.Var
	Via          []CallArg
	Reach, Depth int
	Field, Lands int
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
// further down. Through a call's result (Via) it can lie as near as Depth whatever depth is, since
// the callee can answer a pointer it finds at any depth below what it is handed.
func (c Carried) Below(depth int) int {
	if len(c.Via) > 0 {
		return c.Depth
	}
	return c.Depth + max(0, depth-c.Reach)
}

// Depths is how far below each variable's own storage memory of a set of roots can lie, through
// each field of a variable that is a struct, as ThroughRead.Depths reads it (Of).
type Depths struct {
	fields map[depthKey]int
	whole  map[*types.Var]int
}

// depthKey is a variable and its field, -1 for through any part of it.
type depthKey struct {
	variable *types.Var
	field    int
}

// Of is how far below variable's own storage memory of the roots can lie through its field field,
// -1 for through any part of it; false where none can.
func (d *Depths) Of(variable *types.Var, field int) (int, bool) {
	if field < 0 {
		depth, ok := d.whole[variable]
		return depth, ok
	}
	whole, wholeOK := d.fields[depthKey{variable, -1}]
	part, partOK := d.fields[depthKey{variable, field}]
	if wholeOK && partOK {
		return min(whole, part), true
	}
	if wholeOK {
		return whole, true
	}
	return part, partOK
}

// lower keeps depth for variable's field field where it is shallower than what d holds, and
// reports whether it was.
func (d *Depths) lower(variable *types.Var, field, depth int) bool {
	depth = min(depth, depthCap)
	key := depthKey{variable, field}
	if old, ok := d.fields[key]; ok && old <= depth {
		return false
	}
	d.fields[key] = depth
	if old, ok := d.whole[variable]; !ok || depth < old {
		d.whole[variable] = depth
	}
	return true
}

// Changes reports whether w changes memory of the roots depths reads: it writes no higher than
// that memory lies below its variable. The taking of an address changes the memory only of a
// root's own storage.
func (w VarWrite) Changes(depths *Depths) bool {
	depth, ok := depths.Of(w.Var, w.Field)
	if !ok {
		return false
	}
	if w.Addressed {
		return depth == 0
	}
	return depth <= w.Depth
}

// Reaching is the first of f.From whose value holds memory of the roots depths reads no further
// below it than a write through it can reach (VarFlow.Bound), through calls whose callees answer
// it (Carried.Holds), and how far below the value that memory lies; false for none.
func (f VarFlow) Reaching(depths *Depths, returns func(CallArg) bool) (Carried, int, bool) {
	for _, each := range f.From {
		if depth, ok := depths.Of(each.Var, each.Field); ok && each.Below(depth) <= f.Bound && each.Holds(returns) {
			return each, each.Below(depth), true
		}
	}
	return Carried{}, 0, false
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
	return readThrough(info, body, newTypeCache())
}

// readThrough reads body, keeping what it reads of types in known.
func readThrough(info *types.Info, body *ast.BlockStmt, known *typeCache) *ThroughRead {
	t := &throughReader{info: info, read: &ThroughRead{}, called: map[*ast.SelectorExpr]bool{}, known: known}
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
							t.flow(VarFlow{Kind: FlowLink, At: clause.Pos(), From: from, To: variable, ToField: -1})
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
// known keeps what it reads of types.
type throughReader struct {
	info   *types.Info
	read   *ThroughRead
	called map[*ast.SelectorExpr]bool
	known  *typeCache
}

func (t *throughReader) flow(flow VarFlow) {
	if len(flow.From) > 0 {
		t.read.Flows = append(t.read.Flows, flow)
	}
}

// bound is how far below the value of expression a write through it can reach (typeBound).
func (t *throughReader) bound(expression ast.Expr) int {
	return typeBound(t.info.TypeOf(expression), t.known.bounds)
}

// receiverBound is how far below the receiver a call of selector's method is handed a write
// through it can reach: the method's receiver's type, or the operand's for an interface's method.
func (t *throughReader) receiverBound(selector *ast.SelectorExpr, selection *types.Selection) int {
	if method, ok := selection.Obj().(*types.Func); ok && !types.IsInterface(method.Signature().Recv().Type()) {
		return typeBound(method.Signature().Recv().Type(), t.known.bounds)
	}
	return t.bound(selector.X)
}

// resultDepth is how far below a call's result of type result at least the memory lies that it
// holds of an operand of type operand: 1 where a pointer the result holds in its own storage
// (topShared) can be one the operand reaches (sharedTypes, typesMeet), and 2 where none can, so
// that what it holds of the operand lies below memory of its own.
func (t *throughReader) resultDepth(result, operand types.Type) int {
	if result == nil || operand == nil {
		return 1
	}
	key := [2]types.Type{result, operand}
	if depth, ok := t.known.results[key]; ok {
		return depth
	}
	depth := 2
	reached := sharedTypes(operand)
	for _, top := range topShared(result) {
		if slices.ContainsFunc(reached, func(each types.Type) bool { return typesMeet(top, each) }) {
			depth = 1
			break
		}
	}
	t.known.results[key] = depth
	return depth
}

// write keeps a write of target at at: of the variable target roots at (place), or through the
// value it reads from where no variable holds that (FlowWrite).
func (t *throughReader) write(at token.Pos, target ast.Expr, write VarWrite) {
	into := t.place(target)
	depth := into.depth
	if !into.exact {
		depth = unbounded
	}
	if into.root == nil {
		t.writeThrough(at, target, into, depth)
		return
	}
	_, bare := ast.Unparen(target).(*ast.Ident)
	write.At, write.Var, write.Target, write.Depth, write.Field = at, into.root, target, depth, into.field
	write.Through = write.Through || !bare
	if !bare {
		write.Value, write.Defines = nil, false
	}
	t.read.Writes = append(t.read.Writes, write)
}

// writeBelow keeps a write of what the value of target points to, a builtin's or a send's.
func (t *throughReader) writeBelow(at token.Pos, target ast.Expr) {
	into := t.place(target)
	depth := unbounded
	if into.exact {
		depth = into.depth + 1
	}
	if into.root == nil {
		t.writeThrough(at, target, into, depth)
		return
	}
	t.read.Writes = append(t.read.Writes, VarWrite{At: at, Var: into.root, Target: target, Depth: depth, Field: into.field, Through: true})
}

// writeThrough keeps a write of target, which lies depth below into.base, a value no variable of
// the body holds, where it writes below that value's own storage (FlowWrite).
func (t *throughReader) writeThrough(at token.Pos, target ast.Expr, into spot, depth int) {
	if into.base == nil || depth == 0 {
		return
	}
	t.flow(VarFlow{Kind: FlowWrite, At: at, From: t.carried(into.base), Arg: target, Bound: depth})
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
	into := t.place(target)
	_, bare := ast.Unparen(target).(*ast.Ident)
	if bare && into.root == nil {
		return
	}
	if into.root == nil || packageLevel(into.root) {
		stored := value
		if stored == nil {
			stored = target
		}
		t.flow(VarFlow{Kind: FlowStore, At: at, From: from, Arg: stored, Bound: t.bound(stored)})
		return
	}
	if bare {
		t.flow(VarFlow{Kind: FlowLink, At: at, From: from, To: into.root, ToField: -1})
		return
	}
	place := into.depth
	if !into.exact {
		place = -1
	}
	t.flow(VarFlow{Kind: FlowLink, At: at, From: from, To: into.root, Into: true, Place: place, ToField: into.field})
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
				t.flow(VarFlow{Kind: FlowLink, At: c.Pos(), From: t.carried(argument), To: param, ToField: -1})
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
					switch into := t.place(c.Args[0]); {
					case into.root == nil || packageLevel(into.root):
						t.flow(VarFlow{Kind: FlowStore, At: c.Pos(), From: from, Arg: c.Args[0], Bound: t.bound(c.Args[0])})
					case into.exact:
						t.flow(VarFlow{Kind: FlowLink, At: c.Pos(), From: from, To: into.root, Into: true, Place: into.depth + 1, ToField: into.field})
					default:
						t.flow(VarFlow{Kind: FlowLink, At: c.Pos(), From: from, To: into.root, Into: true, Place: -1, ToField: into.field})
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
				t.flow(VarFlow{Kind: FlowLink, At: c.Pos(), From: handed, To: param, ToField: -1})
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
// below it as target lies; where it roots at none, what the value it reads from holds (spot.base),
// as near below the address as below the pointer that reaches it holds it.
func (t *throughReader) address(target ast.Expr) []Carried {
	at := t.place(target)
	if at.root == nil {
		if at.base == nil {
			return nil
		}
		from := landed(t.carried(at.base))
		switch {
		case at.depth == 0:
			return wrap(from)
		case !at.exact:
			for index := range from {
				from[index].Depth = 1
			}
			return from
		}
		for range at.depth - 1 {
			from = deref(from)
		}
		return from
	}
	reach := at.depth
	if !at.exact {
		reach = 0
	}
	return []Carried{{Var: at.root, Reach: reach, Depth: 1, Field: at.field, Lands: -1}}
}

// spot is where a place lies (throughReader.place): the variable whose storage holds it, its
// field there where the variable is a struct and the place lies in that field's own storage (-1
// for none), how many indirections below that storage, and whether the read counts them; or,
// where no variable holds it, base, the value it is read from, a call's result or a literal, and
// how many indirections below that value's own storage it lies.
type spot struct {
	root         *types.Var
	base         ast.Expr
	field, depth int
	exact        bool
}

// place is where target's storage lies (spot): in the variable target names, a field of it or
// an element of an array it holds, at depth 0, and one more for what each pointer, slice or map
// read on the way holds; not exact for a slice of an array, whose elements the read cannot count.
func (t *throughReader) place(target ast.Expr) spot {
	info := t.info
	switch x := ast.Unparen(target).(type) {
	case *ast.Ident:
		variable, _ := info.ObjectOf(x).(*types.Var)
		if variable == nil || variable.IsField() {
			return spot{field: -1}
		}
		return spot{root: variable, field: -1, exact: true}
	case *ast.SelectorExpr:
		if variable, ok := info.Uses[x.Sel].(*types.Var); ok && !variable.IsField() {
			return spot{root: variable, field: -1, exact: true}
		}
		selection := info.Selections[x]
		if selection == nil || selection.Kind() != types.FieldVal {
			return spot{field: -1}
		}
		at := t.place(x.X)
		if _, bare := ast.Unparen(x.X).(*ast.Ident); bare && at.root != nil && at.field < 0 {
			if _, structure := at.root.Type().Underlying().(*types.Struct); structure {
				at.field = selection.Index()[0]
			}
		}
		at.depth += indirections(selection)
		return at
	case *ast.IndexExpr:
		typ := info.TypeOf(x.X)
		if typ == nil {
			return spot{field: -1}
		}
		if _, function := typ.Underlying().(*types.Signature); function {
			return spot{field: -1}
		}
		at := t.place(x.X)
		if _, array := typ.Underlying().(*types.Array); !array {
			at.depth++
		}
		return at
	case *ast.StarExpr:
		at := t.place(x.X)
		at.depth++
		return at
	case *ast.TypeAssertExpr:
		return t.place(x.X)
	case *ast.SliceExpr:
		at := t.place(x.X)
		if typ := info.TypeOf(x.X); typ != nil {
			if _, array := typ.Underlying().(*types.Array); array {
				at.exact = false
			}
		}
		return at
	}
	return spot{base: target, field: -1, exact: true}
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
	if at := t.place(expression); at.root != nil {
		reach := at.depth + 1
		if !at.exact {
			reach = 0
		}
		return []Carried{{Var: at.root, Reach: reach, Depth: 1, Field: at.field, Lands: -1}}
	}
	switch x := ast.Unparen(expression).(type) {
	case *ast.SelectorExpr:
		selection := info.Selections[x]
		switch {
		case selection == nil:
			return nil
		case selection.Kind() == types.FieldVal:
			from := landed(t.carried(x.X))
			for range indirections(selection) {
				from = deref(from)
			}
			return from
		case selection.Kind() == types.MethodVal:
			return landed(t.receiver(x, selection))
		}
		return landed(t.carried(x.X))
	case *ast.IndexExpr:
		typ := info.TypeOf(x.X)
		if typ == nil {
			return nil
		}
		switch typ.Underlying().(type) {
		case *types.Signature:
			return nil
		case *types.Array:
			return landed(t.carried(x.X))
		}
		return deref(t.carried(x.X))
	case *ast.StarExpr:
		return deref(t.carried(x.X))
	case *ast.TypeAssertExpr:
		return landed(t.carried(x.X))
	case *ast.UnaryExpr:
		switch x.Op {
		case token.AND:
			return t.address(x.X)
		case token.ARROW:
			return deref(t.carried(x.X))
		}
	case *ast.CompositeLit:
		typ := info.TypeOf(x)
		structure, _ := typ.Underlying().(*types.Struct)
		var all []Carried
		for index, element := range x.Elts {
			lands := -1
			if pair, ok := element.(*ast.KeyValueExpr); ok {
				all = append(all, landed(t.carried(pair.Key))...)
				element = pair.Value
				if key, ok := pair.Key.(*ast.Ident); ok && structure != nil {
					lands = fieldIndex(structure, key.Name)
				}
			} else if structure != nil {
				lands = index
			}
			for _, each := range t.carried(element) {
				each.Lands = lands
				all = append(all, each)
			}
		}
		switch typ.Underlying().(type) {
		case *types.Slice, *types.Map, *types.Pointer:
			return wrap(all)
		}
		return all
	case *ast.CallExpr:
		return t.callResult(x)
	}
	return nil
}

// fieldIndex is the index of structure's field name, -1 for none.
func fieldIndex(structure *types.Struct, name string) int {
	for index := range structure.NumFields() {
		if structure.Field(index).Name() == name {
			return index
		}
	}
	return -1
}

// landed is from held by a value that is no struct's field, or whose field the read does not
// tell (Carried.Lands).
func landed(from []Carried) []Carried {
	for index := range from {
		from[index].Lands = -1
	}
	return from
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
		each.Lands = -1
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
		each.Lands = -1
		out[index] = each
	}
	return out
}

// callResult is what c's result can hold: a conversion's operand, append's operands, and what
// each argument and the receiver of any other call carry, through c (Carried.Via), as near below
// the result as its type lets it hold an operand (resultDepth).
func (t *throughReader) callResult(c *ast.CallExpr) []Carried {
	info := t.info
	if value, ok := info.Types[c.Fun]; ok && value.IsType() {
		if len(c.Args) == 1 {
			return landed(t.carried(c.Args[0]))
		}
		return nil
	}
	fun := ast.Unparen(c.Fun)
	if ident, ok := fun.(*ast.Ident); ok {
		if builtin, ok := info.Uses[ident].(*types.Builtin); ok {
			var all []Carried
			if builtin.Name() == "append" {
				for index, argument := range c.Args {
					from := landed(t.carried(argument))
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
	result := info.TypeOf(c)
	via := func(param int, arg ast.Expr, from []Carried) []Carried {
		out := make([]Carried, len(from))
		depth := t.resultDepth(result, info.TypeOf(arg))
		for index, each := range from {
			out[index] = Carried{Var: each.Var, Via: append(slices.Clone(each.Via), CallArg{Call: c, Param: param, Arg: arg}), Reach: each.Reach, Depth: depth,
				Field: each.Field, Lands: -1}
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
	return (&throughReader{info: info}).place(target).root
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

// Depths reads, for each variable of the body whose storage, or what it reaches, can hold memory
// of roots, how far below its own storage that memory can lie (Depths), each root at the depth
// roots gives: 0 where its own storage is that memory, 1 where what it points to is. A variable
// that takes a value holds what the value holds (Carried.Below), in the field of it the value's
// part lands in (Carried.Lands); a store into a part of a variable holds it that much further
// below the variable (VarFlow.Place), and where that part is memory of the roots, what the stored
// value reaches becomes theirs too. A link through calls holds only where returns says each of
// those calls' callees answers what it is handed there (Carried.Holds).
func (t *ThroughRead) Depths(roots map[*types.Var]int, returns func(CallArg) bool) *Depths {
	depths := &Depths{fields: map[depthKey]int{}, whole: map[*types.Var]int{}}
	for variable, depth := range roots {
		depths.lower(variable, -1, depth)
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
				if depth, ok := depths.Of(each.Var, each.Field); ok && holds(each) {
					value, field := each.Below(depth), each.Lands
					if flow.Into {
						value, field = value+max(0, flow.Place), flow.ToField
					}
					grew = depths.lower(flow.To, field, value) || grew
				}
				if flow.Into {
					if depth, ok := depths.Of(flow.To, flow.ToField); ok && (flow.Place < 0 || depth <= flow.Place) && holds(each) {
						grew = depths.lower(each.Var, each.Field, each.Reach) || grew
					}
				}
			}
		}
	}
	return depths
}
