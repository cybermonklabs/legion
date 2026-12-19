//go:build !race

// The route pass's values: what a function value or a package-level variable the walk meets may
// hold. resolve traces a function value to every function the module stores for it, and
// globalNode reads what a package's initializer computes a variable from. Both serve the walk in
// route_pass_graph_test.go and declare no test; the build tag is that file's, for the same reason.

package api

import (
	"go/token"
	"go/types"
	"maps"
	"slices"
	"strings"

	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/ssa/ssautil"
)

// routePassFuncValue reports whether value is a function value.
func routePassFuncValue(value ssa.Value) bool {
	_, ok := value.Type().Underlying().(*types.Signature)
	return ok
}

// resolve is every function of the module value, a function value, may hold, and why it cannot
// be traced, empty where it can. It traces a value flow-insensitively, as a call graph's builder
// does for a function value:
//   - a function or a closure is itself; a builtin, a nil and a parameter hold no module function
//     the walk has not reached, since every function value handed to a call is resolved where it
//     is handed (routePass.read);
//   - a captured value is every value a closure of its function is made with, wherever the module
//     makes one (routePass.closures), so a closure reached through a place a field holds brings
//     what its maker captured;
//   - a value loaded from a place is every function value the module's code stores there
//     (routePass.stored): a package-level or local variable, a struct field, or a place of its
//     type, a slice's or a map's element among them;
//   - a value a call answers is every value the callee returns there, where the callee is the
//     module's, and nothing where it is past the module (context.WithCancel's CancelFunc), which
//     can hold only what the module handed it;
//   - anything else, a value asserted from an interface among them, cannot be traced.
func (pass *routePass) resolve(value ssa.Value, seen map[ssa.Value]bool) ([]*ssa.Function, string) {
	if seen[value] {
		return nil, ""
	}
	seen[value] = true
	switch value := value.(type) {
	case *ssa.Function:
		return []*ssa.Function{value}, ""
	case *ssa.MakeClosure:
		return []*ssa.Function{value.Fn.(*ssa.Function)}, ""
	case *ssa.Builtin, *ssa.Const, *ssa.Parameter:
		return nil, ""
	case *ssa.FreeVar:
		return pass.resolveAll(pass.bindings(value), seen)
	case *ssa.ChangeType:
		return pass.resolve(value.X, seen)
	case *ssa.Phi:
		return pass.resolveAll(value.Edges, seen)
	case *ssa.UnOp:
		if value.Op == token.MUL {
			return pass.resolveAll(pass.storedAt(value.X), seen)
		}
	case *ssa.Field:
		if field := routePassField(value.X.Type(), value.Field); field != nil {
			return pass.resolveAll(pass.stored[field], seen)
		}
	case *ssa.Index, *ssa.Lookup:
		return pass.resolveAll(pass.stored[routePassTypeKey(value.Type())], seen)
	case *ssa.Extract:
		return pass.resolveResult(value.Tuple, value.Index, seen)
	case *ssa.Call:
		return pass.resolveResult(value, 0, seen)
	}
	return nil, "whose value the pass cannot trace"
}

// resolveAll is resolve over values.
func (pass *routePass) resolveAll(values []ssa.Value, seen map[ssa.Value]bool) ([]*ssa.Function, string) {
	var fns []*ssa.Function
	for _, value := range values {
		resolved, why := pass.resolve(value, seen)
		if why != "" {
			return nil, why
		}
		fns = append(fns, resolved...)
	}
	return fns, ""
}

// resolveResult is resolve of the index-th value tuple answers: a call's result, or a map's.
func (pass *routePass) resolveResult(tuple ssa.Value, index int, seen map[ssa.Value]bool) ([]*ssa.Function, string) {
	switch tuple := tuple.(type) {
	case *ssa.Lookup:
		if mapping, ok := tuple.X.Type().Underlying().(*types.Map); ok {
			return pass.resolveAll(pass.stored[routePassTypeKey(mapping.Elem())], seen)
		}
		return nil, ""
	case *ssa.Call:
		var callees []*ssa.Function
		switch {
		case tuple.Call.StaticCallee() != nil:
			callees = []*ssa.Function{tuple.Call.StaticCallee()}
		case tuple.Call.IsInvoke():
			if !routePassModuleInterface(tuple.Call.Method) {
				return nil, ""
			}
			callees = pass.implementationsOf(tuple.Call.Method)
		default:
			resolved, why := pass.resolve(tuple.Call.Value, seen)
			if why != "" {
				return nil, why
			}
			callees = resolved
		}
		var results []ssa.Value
		for _, callee := range callees {
			if len(callee.Blocks) == 0 && callee.Origin() != nil {
				callee = callee.Origin()
			}
			if !routePassFollows(callee) {
				continue
			}
			for _, block := range callee.Blocks {
				if ret, ok := block.Instrs[len(block.Instrs)-1].(*ssa.Return); ok && index < len(ret.Results) {
					results = append(results, ret.Results[index])
				}
			}
		}
		return pass.resolveAll(results, seen)
	}
	return nil, "whose value the pass cannot trace"
}

// storedAt is every function value the module's code stores at addr.
func (pass *routePass) storedAt(addr ssa.Value) []ssa.Value {
	switch addr := addr.(type) {
	case *ssa.Global:
		return pass.stored[addr]
	case *ssa.Alloc:
		return pass.stored[addr]
	case *ssa.FieldAddr:
		if field := routePassField(addr.X.Type(), addr.Field); field != nil {
			return pass.stored[field]
		}
	case *ssa.FreeVar:
		// A captured variable: the place each closure of its function is made with.
		var values []ssa.Value
		for _, binding := range pass.bindings(addr) {
			values = append(values, pass.storedAt(binding)...)
		}
		return values
	}
	if pointer, ok := addr.Type().Underlying().(*types.Pointer); ok {
		return pass.stored[routePassTypeKey(pointer.Elem())]
	}
	return nil
}

// bindings is the value each closure of free's function is made with for free, wherever the
// module makes one.
func (pass *routePass) bindings(free *ssa.FreeVar) []ssa.Value {
	at := slices.Index(free.Parent().FreeVars, free)
	if at < 0 {
		return nil
	}
	var values []ssa.Value
	for _, closure := range pass.closures[free.Parent()] {
		values = append(values, closure.Bindings[at])
	}
	return values
}

// routePassField is the origin of the field-th field of the struct typ holds or points to, nil
// where it holds none.
func routePassField(typ types.Type, field int) *types.Var {
	if pointer, ok := typ.Underlying().(*types.Pointer); ok {
		typ = pointer.Elem()
	}
	structure, ok := typ.Underlying().(*types.Struct)
	if !ok || field >= structure.NumFields() {
		return nil
	}
	return structure.Field(field).Origin()
}

// routePassTypeKey is the key of every place of typ that is no variable and no field: a slice's,
// an array's or a map's element, or a place a pointer of no known origin points to.
func routePassTypeKey(typ types.Type) string {
	return "type " + types.TypeString(typ, nil)
}

// indexStores reads, once, every store of a function value in the module's code (routePass.stored)
// and every closure it makes (routePass.closures). It reads the module's functions in name order,
// so that two runs credit the same function for each table.
func (pass *routePass) indexStores() {
	functions := slices.SortedFunc(maps.Keys(ssautil.AllFunctions(pass.prog)), func(a, b *ssa.Function) int {
		return strings.Compare(a.String(), b.String())
	})
	for _, fn := range functions {
		if fn.Pkg == nil || !strings.HasPrefix(fn.Pkg.Pkg.Path()+"/", routePassModulePrefix) {
			continue
		}
		for _, block := range fn.Blocks {
			for _, instruction := range block.Instrs {
				switch instruction := instruction.(type) {
				case *ssa.MakeClosure:
					closure := instruction.Fn.(*ssa.Function)
					pass.closures[closure] = append(pass.closures[closure], instruction)
				case *ssa.Store:
					if !routePassFuncValue(instruction.Val) {
						continue
					}
					var key any
					switch addr := instruction.Addr.(type) {
					case *ssa.Global:
						key = addr
					case *ssa.Alloc:
						key = addr
					case *ssa.FieldAddr:
						if field := routePassField(addr.X.Type(), addr.Field); field != nil {
							key = field
						}
					}
					if key == nil {
						key = routePassTypeKey(instruction.Val.Type())
					}
					pass.stored[key] = append(pass.stored[key], instruction.Val)
				case *ssa.MapUpdate:
					if routePassFuncValue(instruction.Value) {
						key := routePassTypeKey(instruction.Value.Type())
						pass.stored[key] = append(pass.stored[key], instruction.Value)
					}
				}
			}
		}
	}
}

// globalNode is a package-level variable's part of a walk: what its package's initializer does to
// compute its value. That is every instruction of the package's init functions that stores into
// the variable, every instruction whose value such an instruction reads (back to the constants and
// calls a value is made of), and every instruction that fills an aggregate so made (a field or an
// element stored, a map entry set, a call handed it), so a statement assembled at initialization
// from constants and access clauses, `"select … from issues i where " + access.ProjectClause(…)`,
// and a table of statements, are read where a handler reads the variable.
func (pass *routePass) globalNode(global *ssa.Global) *routePassNode {
	if node, ok := pass.globals[global]; ok {
		return node
	}
	node := &routePassNode{}
	pass.globals[global] = node
	if global.Pkg != nil {
		users := pass.initUsers(global.Pkg)
		taken := map[ssa.Instruction]bool{}
		related := map[ssa.Value]bool{}
		var take func(ssa.Instruction)
		var relate func(ssa.Value)
		relate = func(value ssa.Value) {
			if value == nil || related[value] {
				return
			}
			related[value] = true
			if instruction, ok := value.(ssa.Instruction); ok {
				take(instruction)
			}
			var referrers []ssa.Instruction
			if other, ok := value.(*ssa.Global); ok {
				referrers = users[other]
			} else if refs := value.Referrers(); refs != nil {
				referrers = *refs
			}
			for _, referrer := range referrers {
				switch user := referrer.(type) {
				case *ssa.Store:
					if user.Addr == value {
						take(user)
					}
				case *ssa.MapUpdate:
					if user.Map == value {
						take(user)
					}
				case *ssa.FieldAddr, *ssa.IndexAddr, *ssa.Slice:
					take(referrer)
					relate(referrer.(ssa.Value))
				case ssa.CallInstruction:
					take(referrer)
				}
			}
		}
		take = func(instruction ssa.Instruction) {
			if taken[instruction] {
				return
			}
			taken[instruction] = true
			var operands []*ssa.Value
			for _, operand := range instruction.Operands(operands) {
				if *operand == nil {
					continue
				}
				if _, isGlobal := (*operand).(*ssa.Global); isGlobal && *operand != global {
					continue
				}
				relate(*operand)
			}
		}
		relate(global)
		instructions := make([]ssa.Instruction, 0, len(taken))
		for instruction := range taken {
			instructions = append(instructions, instruction)
		}
		pass.read(node, instructions)
		node.globals = slices.DeleteFunc(node.globals, func(other *ssa.Global) bool { return other == global })
		// A call the initializer makes runs once, before any request, so no request reads through it.
		node.unresolved = nil
	}
	return node
}

// initUsers is, for each package-level variable of pkg, the instructions of pkg's init functions
// that name it, read once per package.
func (pass *routePass) initUsers(pkg *ssa.Package) map[*ssa.Global][]ssa.Instruction {
	if users, ok := pass.inits[pkg]; ok {
		return users
	}
	users := map[*ssa.Global][]ssa.Instruction{}
	var operands []*ssa.Value
	for name, member := range pkg.Members {
		fn, ok := member.(*ssa.Function)
		if !ok || (name != "init" && !strings.HasPrefix(name, "init#")) {
			continue
		}
		for _, block := range fn.Blocks {
			for _, instruction := range block.Instrs {
				operands = instruction.Operands(operands[:0])
				for _, operand := range operands {
					if global, ok := (*operand).(*ssa.Global); ok {
						users[global] = append(users[global], instruction)
					}
				}
			}
		}
	}
	pass.inits[pkg] = users
	return users
}
