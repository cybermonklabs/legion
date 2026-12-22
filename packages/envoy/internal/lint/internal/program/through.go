package program

import (
	"go/ast"
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/lint/internal/report"
)

// What a body does with what its variables reach. A value a call is handed can change what its
// caller holds only through the memory a copy of it shares with the caller's (SharesMemory).
// ReadThrough reads in a body each write of a variable or of what it reaches, and each place what
// a variable reaches goes on: to a call, to another variable, to a place no variable of the body
// holds, to a result. recordThrough reads from it, for each declared function, what its body and
// each function of the module it hands a parameter to do with what the parameter reaches
// (Package.Through). The capability census reads both for the calls a judge makes between a
// translation's call and its later call (Translation.Later).

// ThroughRead is what a body, its function literals' bodies included, does with what its
// variables reach (ReadThrough).
type ThroughRead struct {
	Writes []VarWrite
	Flows  []VarFlow
}

// VarWrite is a place that writes Var or what it reaches: Target as the source writes it, and
// Value, the value it assigns, nil where it assigns no one value of its own (a step by ++ or --,
// the taking of an address, a range's, one of several results, a declaration with no value, an
// assignment with an operator, a write of a part). Defines marks Var's declaration and Addressed
// the taking of an address. Through marks a write of what Var reaches rather than of Var itself: a
// field, an element or a pointee of it, or what a builtin (copy, clear, delete, close) or a send
// writes. Shared marks a write another holder of Var's value sees: one reached through a pointer,
// a slice, a map or a channel, or a builtin's or a send's.
type VarWrite struct {
	At                                  token.Pos
	Var                                 *types.Var
	Target, Value                       ast.Expr
	Defines, Addressed, Through, Shared bool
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
// To, where Into marks a store into what To reaches (a field, an element or a pointee of it, or
// copy's destination) rather than a value To takes; for FlowHand into Call's parameter Param, -1
// for its receiver, as Arg, the argument or the receiver as the source writes it.
type VarFlow struct {
	Kind  FlowKind
	At    token.Pos
	From  []Carried
	To    *types.Var
	Into  bool
	Call  *ast.CallExpr
	Param int
	Arg   ast.Expr
}

// Carried is a variable whose reach a value can hold: directly, or through the result of each call
// of Via, which holds it only where that call's callee answers what it is handed at the parameter
// (CallArg).
type Carried struct {
	Var *types.Var
	Via []CallArg
}

// CallArg is a call's parameter, by its index in the callee's signature, -1 for the receiver.
type CallArg struct {
	Call  *ast.CallExpr
	Param int
}

// Holds reports whether a value holds what c.Var reaches, where returns says whether a call's
// callee answers what the parameter it is handed reaches.
func (c Carried) Holds(returns func(CallArg) bool) bool {
	return !slices.ContainsFunc(c.Via, func(via CallArg) bool { return !returns(via) })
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
	t := &throughReader{info: info, read: &ThroughRead{}, called: map[*ast.SelectorExpr]bool{}}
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
					t.link(name.Pos(), name, t.carried(value))
				}
			}
		case *ast.IncDecStmt:
			t.write(x.Pos(), x.X, VarWrite{})
		case *ast.RangeStmt:
			for _, target := range []ast.Expr{x.Key, x.Value} {
				if target != nil {
					t.write(x.Pos(), target, VarWrite{Defines: x.Tok == token.DEFINE})
					t.link(x.Pos(), target, t.carried(x.X))
				}
			}
		case *ast.UnaryExpr:
			if x.Op == token.AND {
				t.write(x.Pos(), x.X, VarWrite{Addressed: true})
			}
		case *ast.SendStmt:
			t.write(x.Pos(), x.Chan, VarWrite{Through: true, Shared: true})
			t.flow(VarFlow{Kind: FlowStore, At: x.Pos(), From: t.carried(x.Value)})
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
				t.flow(VarFlow{Kind: FlowStore, At: x.Pos(), From: t.receiver(x, selection)})
			}
		case *ast.ReturnStmt:
			kind := FlowReturn
			if literals > 0 {
				kind = FlowStore
			}
			for _, result := range x.Results {
				t.flow(VarFlow{Kind: kind, At: x.Pos(), From: t.carried(result)})
			}
		}
		return true
	})
	return t.read
}

// throughReader reads one body; called marks each method selector a call's function is.
type throughReader struct {
	info   *types.Info
	read   *ThroughRead
	called map[*ast.SelectorExpr]bool
}

func (t *throughReader) flow(flow VarFlow) {
	if len(flow.From) > 0 {
		t.read.Flows = append(t.read.Flows, flow)
	}
}

// write keeps a write of target at at, where target roots at a variable (ThroughRoot).
func (t *throughReader) write(at token.Pos, target ast.Expr, write VarWrite) {
	root := ThroughRoot(t.info, target)
	if root == nil {
		return
	}
	_, bare := ast.Unparen(target).(*ast.Ident)
	write.At, write.Var, write.Target = at, root, target
	write.Through = write.Through || !bare
	write.Shared = write.Shared || !write.Addressed && t.indirect(target)
	if !bare {
		write.Value, write.Defines = nil, false
	}
	t.read.Writes = append(t.read.Writes, write)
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
			t.link(x.Pos(), target, t.carried(value))
		}
	}
}

// link keeps from going into target: a link to the variable target roots at, a store where that
// is a package-level variable or none, as a part of a call's result. A target whose type shares
// no memory takes a copy, which shares nothing, and so does a name that declares no variable of
// its own (a type switch's, whose clauses declare one each).
func (t *throughReader) link(at token.Pos, target ast.Expr, from []Carried) {
	if len(from) == 0 || !SharesMemory(t.info.TypeOf(target)) {
		return
	}
	root := ThroughRoot(t.info, target)
	if _, bare := ast.Unparen(target).(*ast.Ident); bare && root == nil {
		return
	}
	if root == nil || packageLevel(root) {
		t.flow(VarFlow{Kind: FlowStore, At: at, From: from})
		return
	}
	_, bare := ast.Unparen(target).(*ast.Ident)
	t.flow(VarFlow{Kind: FlowLink, At: at, From: from, To: root, Into: !bare})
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
					t.write(c.Pos(), c.Args[0], VarWrite{Through: true, Shared: true})
					if root := ThroughRoot(info, c.Args[0]); root != nil && !packageLevel(root) {
						t.flow(VarFlow{Kind: FlowLink, At: c.Pos(), From: t.carried(c.Args[1]), To: root, Into: true})
					} else {
						t.flow(VarFlow{Kind: FlowStore, At: c.Pos(), From: t.carried(c.Args[1])})
					}
				}
			case "clear", "delete", "close":
				if len(c.Args) > 0 {
					t.write(c.Pos(), c.Args[0], VarWrite{Through: true, Shared: true})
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
			t.flow(VarFlow{Kind: FlowHand, At: c.Pos(), From: receiver, Call: c, Param: -1, Arg: selector.X})
		}
	}
	for index, argument := range c.Args {
		from := t.carried(argument)
		handed = append(handed, from...)
		t.flow(VarFlow{Kind: FlowHand, At: c.Pos(), From: from, Call: c, Param: throughParam(info, c, index), Arg: argument})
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
			if root := ThroughRoot(t.info, selector.X); root != nil {
				return []Carried{{Var: root}}
			}
			return nil
		}
	}
	return t.carried(selector.X)
}

// carried is each variable whose reach expression can hold, a copy of it shares no memory.
func (t *throughReader) carried(expression ast.Expr) []Carried {
	info := t.info
	if typ := info.TypeOf(expression); typ != nil && !SharesMemory(typ) {
		return nil
	}
	switch x := ast.Unparen(expression).(type) {
	case *ast.Ident:
		if variable, ok := info.ObjectOf(x).(*types.Var); ok && !variable.IsField() {
			return []Carried{{Var: variable}}
		}
	case *ast.SelectorExpr:
		if variable, ok := info.Uses[x.Sel].(*types.Var); ok && !variable.IsField() {
			return []Carried{{Var: variable}}
		}
		if selection := info.Selections[x]; selection != nil {
			return t.carried(x.X)
		}
	case *ast.IndexExpr:
		if _, function := info.TypeOf(x.X).(*types.Signature); !function {
			return t.carried(x.X)
		}
	case *ast.SliceExpr:
		return t.carried(x.X)
	case *ast.StarExpr:
		return t.carried(x.X)
	case *ast.TypeAssertExpr:
		return t.carried(x.X)
	case *ast.UnaryExpr:
		switch x.Op {
		case token.AND:
			if root := ThroughRoot(info, x.X); root != nil {
				return []Carried{{Var: root}}
			}
			return t.carried(x.X)
		case token.ARROW:
			return t.carried(x.X)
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
		return all
	case *ast.CallExpr:
		return t.callResult(x)
	}
	return nil
}

// callResult is what c's result can hold: a conversion's operand, append's operands, and what
// each argument and the receiver of any other call carry, through c (Carried.Via).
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
				for _, argument := range c.Args {
					all = append(all, t.carried(argument)...)
				}
			}
			return all
		}
	}
	via := func(param int, from []Carried) []Carried {
		out := make([]Carried, len(from))
		for index, each := range from {
			out[index] = Carried{Var: each.Var, Via: append(slices.Clone(each.Via), CallArg{Call: c, Param: param})}
		}
		return out
	}
	var all []Carried
	if selector, ok := fun.(*ast.SelectorExpr); ok {
		if selection := info.Selections[selector]; selection != nil && selection.Kind() == types.MethodVal {
			all = append(all, via(-1, t.receiver(selector, selection))...)
		}
	}
	for index, argument := range c.Args {
		all = append(all, via(throughParam(info, c, index), t.carried(argument))...)
	}
	return all
}

// indirect reports whether a write of target reaches memory through a pointer, a slice, a map or
// what an interface holds, which another holder of the root variable's value shares.
func (t *throughReader) indirect(target ast.Expr) bool {
	for {
		switch x := ast.Unparen(target).(type) {
		case *ast.SelectorExpr:
			selection := t.info.Selections[x]
			if selection == nil {
				return false
			}
			if selection.Indirect() {
				return true
			}
			target = x.X
		case *ast.IndexExpr:
			if typ := t.info.TypeOf(x.X); typ != nil {
				switch typ.Underlying().(type) {
				case *types.Slice, *types.Map, *types.Pointer:
					return true
				}
			}
			target = x.X
		case *ast.SliceExpr, *ast.StarExpr, *ast.TypeAssertExpr:
			return true
		default:
			return false
		}
	}
}

// ThroughRoot is the variable a write of target writes: the variable target names, or the one
// whose field, element or pointee it names; nil for none.
func ThroughRoot(info *types.Info, target ast.Expr) *types.Var {
	for {
		switch x := ast.Unparen(target).(type) {
		case *ast.Ident:
			variable, _ := info.ObjectOf(x).(*types.Var)
			if variable != nil && variable.IsField() {
				return nil
			}
			return variable
		case *ast.SelectorExpr:
			if variable, ok := info.Uses[x.Sel].(*types.Var); ok && !variable.IsField() {
				return variable
			}
			if selection := info.Selections[x]; selection == nil || selection.Kind() != types.FieldVal {
				return nil
			}
			target = x.X
		case *ast.IndexExpr:
			target = x.X
		case *ast.SliceExpr:
			target = x.X
		case *ast.StarExpr:
			target = x.X
		case *ast.TypeAssertExpr:
			target = x.X
		default:
			return nil
		}
	}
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

// ThroughCallee is what c runs, as a read of what it is handed: fn, a function or a method it
// names, which is no interface's; or iface, the named interface whose method it calls,
// "<path>.<name>"; neither for a call of a func value, of a type parameter's method or of a
// method of an interface no name names, whose callees the read cannot tell.
func ThroughCallee(info *types.Info, c *ast.CallExpr) (fn *types.Func, iface string) {
	fn = calledFunc(info, c)
	if fn == nil {
		return nil, ""
	}
	receiver := fn.Signature().Recv()
	if receiver == nil || !types.IsInterface(receiver.Type()) {
		return fn, ""
	}
	selector, ok := ast.Unparen(withoutInstance(c.Fun)).(*ast.SelectorExpr)
	if !ok {
		return nil, ""
	}
	operand := info.TypeOf(selector.X)
	if _, param := types.Unalias(operand).(*types.TypeParam); param || operand == nil || !types.IsInterface(operand) {
		return nil, ""
	}
	return nil, namedName(operand)
}

// Reach is each variable of the body that can hold what one of from reaches: from, each variable
// a link gives what a variable of the set holds, and each variable a link stores into what a
// variable of the set reaches (VarFlow.Into), since a write through it then writes that; a link
// through calls holds only where returns says each of those calls' callees answers what it is
// handed there (Carried.Holds). A variable assigned what two others hold joins neither to the
// other.
func (t *ThroughRead) Reach(from []*types.Var, returns func(CallArg) bool) map[*types.Var]bool {
	reach := map[*types.Var]bool{}
	for _, variable := range from {
		reach[variable] = true
	}
	for grew := true; grew; {
		grew = false
		for _, flow := range t.Flows {
			if flow.Kind != FlowLink {
				continue
			}
			for _, each := range flow.From {
				if !each.Holds(returns) {
					continue
				}
				if reach[each.Var] && !reach[flow.To] {
					reach[flow.To], grew = true, true
				}
				if flow.Into && reach[flow.To] && !reach[each.Var] {
					reach[each.Var], grew = true, true
				}
			}
		}
	}
	return reach
}

// ThroughOf is what fn, a function of the module, does with what its parameter param reaches
// (ThroughParam, -1 for the receiver), and the package whose Strings and Files that names; a
// function no package of the closure declares is read as one that writes through it.
func (p *Program) ThroughOf(fn *types.Func, param int) (ThroughParam, *Package) {
	pkg := p.Package(fn.Pkg().Path())
	if pkg == nil {
		return ThroughParam{Param: param, Writes: true, At: Pos{File: -1}}, nil
	}
	return pkg.throughOf(functionName(fn), param), pkg
}

// throughOf is the record of pkg's function name for its parameter param; none where
// Package.Through holds none.
func (pkg *Package) throughOf(name string, param int) ThroughParam {
	index, found := slices.BinarySearchFunc(pkg.Through, name, func(fn ThroughFunc, name string) int { return strings.Compare(fn.Name, name) })
	if !found {
		return ThroughParam{Param: param}
	}
	for _, each := range pkg.Through[index].Params {
		if each.Param == param {
			return each
		}
	}
	return ThroughParam{Param: param}
}

// throughState is what recordThrough has read so far of a parameter of one function.
type throughState struct {
	writes  bool
	at      token.Pos
	opens   map[string]bool
	returns bool
}

func (s throughState) equal(other throughState) bool {
	return s.writes == other.writes && s.at == other.at && s.returns == other.returns && maps.Equal(s.opens, other.opens)
}

// throughFunc is one declared function of the package as recordThrough reads it: its body's read,
// its receiver and parameters (receiver first, nil where it has none), and their states.
type throughFunc struct {
	n      *node
	read   *ThroughRead
	params []*types.Var
	states []throughState
}

// recordThrough writes Package.Through: what each declared function's body, and each function of
// the module it hands a parameter to, does with what the parameter reaches, read to a fixed point
// across the package's functions and from closure's records of the packages it imports. A function
// the package declares with no body writes through each of its parameters.
func (b *builder) recordThrough(closure map[string]*Package) {
	info := b.pass.TypesInfo
	funcs := map[*types.Func]*throughFunc{}
	var order []*throughFunc
	for _, n := range b.nodes {
		if n.object == nil || n.object.Name() == "init" && n.sig.Recv() == nil {
			continue
		}
		f := &throughFunc{n: n, read: ReadThrough(info, n.body)}
		f.params = append(f.params, n.sig.Recv())
		for param := range n.sig.Params().Variables() {
			f.params = append(f.params, param)
		}
		f.states = make([]throughState, len(f.params))
		funcs[n.object] = f
		order = append(order, f)
	}
	var unbodied []ThroughFunc
	for _, file := range b.sources {
		for _, declared := range file.Decls {
			decl, ok := declared.(*ast.FuncDecl)
			if !ok || decl.Body != nil {
				continue
			}
			object, ok := info.Defs[decl.Name].(*types.Func)
			if !ok {
				continue
			}
			fn := ThroughFunc{Name: functionName(object)}
			sig := object.Signature()
			if receiver := sig.Recv(); receiver != nil && SharesMemory(receiver.Type()) {
				fn.Params = append(fn.Params, ThroughParam{Param: -1, Writes: true, At: b.pos(decl.Pos())})
			}
			for index := range sig.Params().Len() {
				if SharesMemory(sig.Params().At(index).Type()) {
					fn.Params = append(fn.Params, ThroughParam{Param: index, Writes: true, At: b.pos(decl.Pos())})
				}
			}
			if len(fn.Params) > 0 {
				unbodied = append(unbodied, fn)
			}
		}
	}
	// of is what fn does with what its parameter param reaches: from this package's states read so
	// far, or from the closure's record of its own package.
	of := func(fn *types.Func, param int) (writes bool, opens []string, returns bool) {
		if fn.Pkg() == nil {
			return true, nil, true
		}
		if fn.Pkg().Path() == b.pkg.Path {
			f := funcs[fn]
			if f == nil {
				return true, nil, true
			}
			if param+1 >= len(f.states) {
				return true, nil, true
			}
			state := f.states[param+1]
			return state.writes, slices.Collect(maps.Keys(state.opens)), state.returns
		}
		pkg := closure[fn.Pkg().Path()]
		if pkg == nil {
			return true, nil, true
		}
		record := pkg.throughOf(functionName(fn), param)
		for _, open := range record.Opens {
			opens = append(opens, pkg.Strings[open])
		}
		return record.Writes, opens, record.Returns
	}
	returns := func(arg CallArg) bool {
		fn, _ := ThroughCallee(info, arg.Call)
		if fn == nil || fn.Pkg() == nil || !report.InModule(fn.Pkg().Path()) {
			return true
		}
		_, _, answers := of(fn, arg.Param)
		return answers
	}
	callers := map[*types.Func][]*throughFunc{}
	for _, f := range order {
		for _, flow := range f.read.Flows {
			calls := []*ast.CallExpr{flow.Call}
			for _, from := range flow.From {
				for _, via := range from.Via {
					calls = append(calls, via.Call)
				}
			}
			for _, c := range calls {
				if c == nil {
					continue
				}
				if fn, _ := ThroughCallee(info, c); fn != nil && funcs[fn] != nil && !slices.Contains(callers[fn], f) {
					callers[fn] = append(callers[fn], f)
				}
			}
		}
	}
	queue := slices.Clone(order)
	queued := map[*throughFunc]bool{}
	for _, f := range order {
		queued[f] = true
	}
	for len(queue) > 0 {
		f := queue[0]
		queue = queue[1:]
		queued[f] = false
		changed := false
		for slot, param := range f.params {
			if param == nil || !SharesMemory(param.Type()) {
				continue
			}
			state := throughState{opens: map[string]bool{}}
			write := func(at token.Pos) {
				if !state.writes || at < state.at {
					state.at = at
				}
				state.writes = true
			}
			reach := f.read.Reach([]*types.Var{param}, returns)
			member := func(from Carried) bool { return reach[from.Var] && from.Holds(returns) }
			for _, each := range f.read.Writes {
				if each.Shared && reach[each.Var] {
					write(each.At)
				}
			}
			for _, flow := range f.read.Flows {
				if !slices.ContainsFunc(flow.From, member) {
					continue
				}
				switch flow.Kind {
				case FlowStore:
					write(flow.At)
				case FlowReturn:
					state.returns = true
				case FlowHand:
					fn, iface := ThroughCallee(info, flow.Call)
					switch {
					case iface != "":
						state.opens[iface] = true
					case fn == nil:
						write(flow.At)
					case fn.Pkg() == nil || !report.InModule(fn.Pkg().Path()):
						state.opens[TextName(fn)] = true
					default:
						writes, opens, _ := of(fn, flow.Param)
						if writes {
							write(flow.At)
						}
						for _, open := range opens {
							state.opens[open] = true
						}
					}
				}
			}
			if !state.equal(f.states[slot]) {
				f.states[slot] = state
				changed = true
			}
		}
		if changed {
			for _, caller := range callers[f.n.object] {
				if !queued[caller] {
					queued[caller] = true
					queue = append(queue, caller)
				}
			}
		}
	}
	through := unbodied
	for _, f := range order {
		fn := ThroughFunc{Name: f.n.name}
		for slot, state := range f.states {
			if !state.writes && !state.returns && len(state.opens) == 0 {
				continue
			}
			record := ThroughParam{Param: slot - 1, Writes: state.writes, Returns: state.returns, At: Pos{File: -1}}
			if state.writes {
				record.At = b.pos(state.at)
			}
			for _, open := range slices.Sorted(maps.Keys(state.opens)) {
				record.Opens = append(record.Opens, b.str(open))
			}
			fn.Params = append(fn.Params, record)
		}
		if len(fn.Params) > 0 {
			through = append(through, fn)
		}
	}
	slices.SortFunc(through, func(x, y ThroughFunc) int { return strings.Compare(x.Name, y.Name) })
	b.pkg.Through = through
}
