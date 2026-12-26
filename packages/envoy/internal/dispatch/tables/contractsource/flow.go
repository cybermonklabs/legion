package contractsource

import (
	"fmt"
	"go/ast"
	"go/constant"
	"go/token"
	"go/types"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"golang.org/x/tools/go/ssa"
	"golang.org/x/tools/go/types/typeutil"
)

type callable struct {
	function *ssa.Function
	bindings []ssa.Value
}

type slotResult struct {
	key   string
	known bool
}

// valueFlow answers SQL argument questions from declarations and callers, never from the absence
// of other literals. Anything it cannot enumerate is unknown.
type valueFlow struct {
	program           *Program
	functions         []*ssa.Function
	migrations        map[ssa.Value]bool
	calls             []ssa.CallInstruction
	staticCalls       map[*ssa.Function][]*ssa.CallCommon
	invokes           map[string][]*ssa.CallCommon
	stores            []*ssa.Store
	closures          map[*ssa.Function][]*ssa.MakeClosure
	escaped           map[*ssa.Function]bool
	functionUses      map[*ssa.Function][]ssa.Instruction
	escapedAddr       map[ssa.Value]bool
	globalRefs        map[*ssa.Global][]ssa.Instruction
	embedded          map[ssa.Value]string
	application       map[string]bool
	bindings          map[*ssa.Parameter][]ssa.Value
	slots             map[ssa.Value]*slotResult
	storeShapes       map[storeShape][]*ssa.Store
	storeTypes        typeutil.Map
	indexStoresByBase map[ssa.Value][]*ssa.Store
	storesOf          map[ssa.Value][]*ssa.Store
	registry          *registryIndex
	resolving         int
	storesAt          map[string][]*ssa.Store
	storesAnywhere    []*ssa.Store
	storedValues      map[ssa.Value]storedValue
	identities        map[ssa.Value]storedValue
}

// storedValue is one answer that no later question changes: what an address holds, or what a handle
// was created as.
type storedValue struct {
	values []ssa.Value
	known  bool
}

func newValueFlow(program *Program, inventory ExecutionInventory) (*valueFlow, error) {
	flow := &valueFlow{
		program: program, closures: map[*ssa.Function][]*ssa.MakeClosure{},
		escaped: map[*ssa.Function]bool{}, escapedAddr: map[ssa.Value]bool{},
		functionUses: map[*ssa.Function][]ssa.Instruction{},
		globalRefs:   map[*ssa.Global][]ssa.Instruction{},
		embedded:     map[ssa.Value]string{}, migrations: map[ssa.Value]bool{}, application: map[string]bool{},
		bindings: map[*ssa.Parameter][]ssa.Value{}, slots: map[ssa.Value]*slotResult{},
		staticCalls: map[*ssa.Function][]*ssa.CallCommon{}, invokes: map[string][]*ssa.CallCommon{},
		storedValues: map[ssa.Value]storedValue{}, identities: map[ssa.Value]storedValue{},
	}
	pkgs, err := inventoryPackages(program)
	if err != nil {
		return nil, err
	}
	for _, pkg := range pkgs {
		if pkg.Module == nil || !pkg.Module.Main {
			continue
		}
		flow.application[pkg.PkgPath] = true
		for _, file := range pkg.Syntax {
			for _, global := range embeddedMigrations(program, pkg, file) {
				flow.migrations[global] = true
			}
			for _, declaration := range file.Decls {
				decl, ok := declaration.(*ast.GenDecl)
				if !ok || decl.Tok != token.VAR {
					continue
				}
				for _, spec := range decl.Specs {
					value := spec.(*ast.ValueSpec)
					comments := value.Doc
					if comments == nil {
						comments = decl.Doc
					}
					if comments == nil || len(value.Names) != 1 {
						continue
					}
					for _, comment := range comments.List {
						pattern, ok := strings.CutPrefix(comment.Text, "//go:embed ")
						if !ok || len(strings.Fields(pattern)) != 1 {
							continue
						}
						pattern = strings.TrimSpace(pattern)
						if unquoted, err := strconv.Unquote(pattern); err == nil {
							pattern = unquoted
						}
						matches, err := filepath.Glob(filepath.Join(filepath.Dir(pkg.Fset.PositionFor(file.Pos(), false).Filename), pattern))
						if err != nil || len(matches) != 1 {
							continue
						}
						data, err := os.ReadFile(matches[0])
						if err != nil {
							continue
						}
						global, ok := program.SSA.Package(pkg.Types).Members[value.Names[0].Name].(*ssa.Global)
						if ok && types.Identical(global.Type().Underlying().(*types.Pointer).Elem(), types.Typ[types.String]) {
							flow.embedded[global] = string(data)
						}
					}
				}
			}
		}
	}
	var operands []*ssa.Value
	flow.functions = flow.instances(inventory.Functions)
	for _, fn := range flow.functions {
		for _, block := range fn.Blocks {
			for _, instruction := range block.Instrs {
				if _, debug := instruction.(*ssa.DebugRef); debug {
					continue
				}
				var callee ssa.Value
				if call, ok := instruction.(ssa.CallInstruction); ok {
					flow.calls = append(flow.calls, call)
					common := call.Common()
					callee = common.Value
					if common.IsInvoke() {
						name := common.Method.Name()
						flow.invokes[name] = append(flow.invokes[name], common)
					} else if target := common.StaticCallee(); target != nil {
						flow.staticCalls[target] = append(flow.staticCalls[target], common)
						if origin := target.Origin(); origin != nil {
							flow.staticCalls[origin] = append(flow.staticCalls[origin], common)
						}
					}
				}
				store, _ := instruction.(*ssa.Store)
				if store != nil {
					flow.stores = append(flow.stores, store)
				}
				closure, _ := instruction.(*ssa.MakeClosure)
				if closure != nil {
					if target, ok := closure.Fn.(*ssa.Function); ok {
						flow.closures[target] = append(flow.closures[target], closure)
						if closureEscapes(closure) {
							flow.escaped[target] = true
						}
					}
				}
				operands = instruction.Operands(operands[:0])
				for _, operand := range operands {
					val := *operand
					if target, ok := val.(*ssa.Function); ok {
						if (closure == nil || val != closure.Fn) && (val != callee || slices.Contains(callArguments(instruction), val)) {
							flow.escaped[target] = true
							flow.functionUses[target] = append(flow.functionUses[target], instruction)
							if origin := target.Origin(); origin != nil {
								flow.escaped[origin] = true
								flow.functionUses[origin] = append(flow.functionUses[origin], instruction)
							}
						}
					}
					if global, ok := val.(*ssa.Global); ok {
						refs := flow.globalRefs[global]
						if len(refs) == 0 || refs[len(refs)-1] != instruction {
							flow.globalRefs[global] = append(refs, instruction)
						}
						if !safeAddressUse(instruction, global) {
							flow.escapedAddr[global] = true
						}
					}
				}
			}
		}
	}
	flow.indexStores()
	return flow, nil
}

func safeAddressUse(instruction ssa.Instruction, address ssa.Value) bool {
	switch inst := instruction.(type) {
	case *ssa.DebugRef, *ssa.FieldAddr, *ssa.IndexAddr, *ssa.MakeClosure:
		return true
	case *ssa.Store:
		return inst.Addr == address
	case *ssa.UnOp:
		return inst.Op == token.MUL
	}
	return false
}

func closureEscapes(closure *ssa.MakeClosure) bool {
	refs := closure.Referrers()
	if refs == nil {
		return true
	}
	for _, reference := range *refs {
		if _, debug := reference.(*ssa.DebugRef); debug {
			continue
		}
		call, ok := reference.(ssa.CallInstruction)
		if !ok || call.Common().Value != closure {
			return true
		}
	}
	return false
}

func (flow *valueFlow) addressEscapes(address ssa.Value, seen map[ssa.Value]bool) bool {
	if address == nil || seen[address] {
		return false
	}
	seen[address] = true
	if flow.escapedAddr[address] {
		return true
	}
	refs := address.Referrers()
	if refs == nil {
		return false
	}
	for _, reference := range *refs {
		switch inst := reference.(type) {
		case *ssa.DebugRef:
		case *ssa.Store:
			if inst.Addr != address {
				return true
			}
		case *ssa.UnOp:
			if inst.Op != token.MUL {
				return true
			}
		case *ssa.MakeClosure:
			target, ok := inst.Fn.(*ssa.Function)
			if !ok {
				return true
			}
			for i, binding := range inst.Bindings {
				if binding == address && i < len(target.FreeVars) {
					if flow.addressEscapes(target.FreeVars[i], seen) {
						return true
					}
				}
			}
		case *ssa.FieldAddr, *ssa.IndexAddr:
			if v, ok := inst.(ssa.Value); ok && flow.addressEscapes(v, seen) {
				return true
			}
		default:
			return true
		}
	}
	return false
}

// valueOnlyCalled reports whether every flow of a function value ends in direct calls we can
// analyze, without escaping to unknown callers or storage.
func (flow *valueFlow) valueOnlyCalled(value ssa.Value, seen map[ssa.Value]bool) (called bool, ok bool) {
	if value == nil || seen[value] {
		return false, true
	}
	seen[value] = true
	refs := value.Referrers()
	if refs == nil {
		return false, false
	}
	for _, reference := range *refs {
		switch inst := reference.(type) {
		case *ssa.DebugRef:
		case ssa.CallInstruction:
			common := inst.Common()
			if common.Value == value {
				called = true
				continue
			}
			callee := common.StaticCallee()
			if callee == nil || !flow.isApplication(callee) || flow.escaped[callee] {
				return false, false
			}
			for i, arg := range common.Args {
				if arg != value {
					continue
				}
				if i >= len(callee.Params) {
					return false, false
				}
				subCalled, subOK := flow.valueOnlyCalled(callee.Params[i], seen)
				if !subOK {
					return false, false
				}
				called = called || subCalled
			}
		case *ssa.MakeClosure:
			target, isFn := inst.Fn.(*ssa.Function)
			if !isFn {
				return false, false
			}
			for i, binding := range inst.Bindings {
				if binding != value {
					continue
				}
				if i >= len(target.FreeVars) {
					return false, false
				}
				subCalled, subOK := flow.valueOnlyCalled(target.FreeVars[i], seen)
				if !subOK {
					return false, false
				}
				called = called || subCalled
			}
		case *ssa.Store:
			if inst.Val != value {
				return false, false
			}
			subCalled, subOK := flow.addressLoadsOnlyCalled(inst.Addr, seen, map[ssa.Value]bool{})
			if !subOK {
				return false, false
			}
			called = called || subCalled
		case *ssa.Phi:
			subCalled, subOK := flow.valueOnlyCalled(inst, seen)
			if !subOK {
				return false, false
			}
			called = called || subCalled
		default:
			return false, false
		}
	}
	return called, true
}

// addressLoadsOnlyCalled follows every load of a non-escaping local or captured variable slot,
// including loads through closure free variables. Other address forms stay unknown so a second
// FieldAddr or IndexAddr on the same aggregate cannot hide an escape.
func (flow *valueFlow) addressLoadsOnlyCalled(address ssa.Value, seen, addrSeen map[ssa.Value]bool) (called bool, ok bool) {
	if address == nil || addrSeen[address] {
		return false, true
	}
	addrSeen[address] = true
	switch addr := address.(type) {
	case *ssa.Alloc:
	case *ssa.FreeVar:
		bindings := flow.captures(addr)
		if len(bindings) == 0 {
			return false, false
		}
		for _, binding := range bindings {
			subCalled, subOK := flow.addressLoadsOnlyCalled(binding, seen, addrSeen)
			if !subOK {
				return false, false
			}
			called = called || subCalled
		}
	default:
		return false, false
	}
	if flow.addressEscapes(address, map[ssa.Value]bool{}) {
		return false, false
	}
	refs := address.Referrers()
	if refs == nil {
		return false, false
	}
	for _, reference := range *refs {
		switch inst := reference.(type) {
		case *ssa.DebugRef:
		case *ssa.Store:
			if inst.Addr != address {
				return false, false
			}
		case *ssa.UnOp:
			if inst.Op != token.MUL {
				return false, false
			}
			subCalled, subOK := flow.valueOnlyCalled(inst, seen)
			if !subOK {
				return false, false
			}
			called = called || subCalled
		case *ssa.MakeClosure:
			target, isFn := inst.Fn.(*ssa.Function)
			if !isFn {
				return false, false
			}
			for i, binding := range inst.Bindings {
				if binding != address {
					continue
				}
				if i >= len(target.FreeVars) {
					return false, false
				}
				subCalled, subOK := flow.addressLoadsOnlyCalled(target.FreeVars[i], seen, addrSeen)
				if !subOK {
					return false, false
				}
				called = called || subCalled
			}
		default:
			return false, false
		}
	}
	return called, true
}

// instances lists the application's functions, with each one that it makes from a function with type
// parameters or from a method used as a value. The inventory holds only the source of such a one.
func (flow *valueFlow) instances(functions []*ssa.Function) []*ssa.Function {
	var result []*ssa.Function
	seen := map[*ssa.Function]bool{}
	add := func(fn *ssa.Function) {
		if !seen[fn] && flow.isApplication(fn) {
			seen[fn] = true
			result = append(result, fn)
		}
	}
	for _, fn := range functions {
		add(fn)
	}
	for index := 0; index < len(result); index++ {
		for _, block := range result[index].Blocks {
			for _, instruction := range block.Instrs {
				for _, operand := range instruction.Operands(nil) {
					if fn, ok := (*operand).(*ssa.Function); ok && (instantiated(fn) || boundMethod(fn)) {
						add(fn)
					}
				}
			}
		}
	}
	return result
}

func topLevel(fn *ssa.Function) *ssa.Function {
	for fn.Parent() != nil {
		fn = fn.Parent()
	}
	return fn
}

// dead lists the functions of a complete program that nothing runs: only functions of the list, or
// nothing at all, call one, and nothing uses it as a value. A method can be called by its name.
func (flow *valueFlow) dead() map[*ssa.Function]bool {
	dead := map[*ssa.Function]bool{}
	if !flow.program.complete() {
		return dead
	}
	callers := map[*ssa.Function][]*ssa.Function{}
	for _, call := range flow.calls {
		if target := call.Common().StaticCallee(); target != nil {
			callers[target] = append(callers[target], topLevel(call.Parent()))
			if origin := target.Origin(); origin != nil {
				callers[origin] = append(callers[origin], topLevel(call.Parent()))
			}
		}
	}
	for changed := true; changed; {
		changed = false
		for _, fn := range flow.functions {
			if dead[fn] || fn.Parent() != nil || fn.Signature.Recv() != nil || fn.Synthetic != "" && fn.Origin() == nil || flow.escaped[fn] ||
				fn.Name() == "main" || strings.HasPrefix(fn.Name(), "init") && fn.Object() == nil {
				continue
			}
			if !slices.ContainsFunc(callers[fn], func(caller *ssa.Function) bool { return !dead[caller] }) {
				dead[fn], changed = true, true
			}
		}
	}
	return dead
}

// boundMethod reports the function that the compiler makes for a method used as a value.
func boundMethod(fn *ssa.Function) bool {
	return fn.Synthetic != "" && fn.Object() != nil && fn.Object().Pkg() != nil && (strings.HasSuffix(fn.Name(), "$bound") || strings.HasSuffix(fn.Name(), "$thunk"))
}

func instantiated(fn *ssa.Function) bool {
	for fn.Parent() != nil {
		fn = fn.Parent()
	}
	return fn.Origin() != nil
}

func (flow *valueFlow) isApplication(fn *ssa.Function) bool {
	for fn != nil {
		if origin := fn.Origin(); fn.Pkg == nil && origin != nil {
			fn = origin
		}
		if fn.Pkg == nil && boundMethod(fn) {
			return flow.application[fn.Object().Pkg().Path()]
		}
		if fn.Pkg != nil {
			return flow.application[fn.Pkg.Pkg.Path()]
		}
		fn = fn.Parent()
	}
	return false
}

func (flow *valueFlow) captures(value *ssa.FreeVar) []ssa.Value {
	index := slices.Index(value.Parent().FreeVars, value)
	if index < 0 {
		return nil
	}
	var values []ssa.Value
	for _, closure := range flow.closures[value.Parent()] {
		if index < len(closure.Bindings) {
			values = append(values, closure.Bindings[index])
		}
	}
	return values
}

// parameters is the union over every caller, unknown once the function can be reached by a call
// that this scan cannot see.
func (flow *valueFlow) parameters(value *ssa.Parameter) ([]ssa.Value, bool) {
	if bound, ok := flow.bindings[value]; ok {
		return bound, true
	}
	fn := value.Parent()
	index := slices.Index(fn.Params, value)
	calls, known := flow.callers(fn)
	if index < 0 || !known {
		return nil, false
	}
	var values []ssa.Value
	for _, common := range calls {
		if index >= len(common.Args) {
			return nil, false
		}
		values = append(values, common.Args[index])
	}
	return values, len(values) != 0
}

func (flow *valueFlow) callers(fn *ssa.Function) ([]*ssa.CallCommon, bool) {
	if flow.invoked(fn) || fn.Parent() == nil && fn.Pkg != nil && fn.Pkg.Pkg.Name() != "main" && ast.IsExported(fn.Name()) {
		return nil, false
	}
	if !flow.escaped[fn] {
		return flow.staticCalls[fn], true
	}
	dispatched, known := flow.registryCalls(fn)
	return slices.Concat(flow.staticCalls[fn], dispatched), known
}

func callArguments(instruction ssa.Instruction) []ssa.Value {
	if call, ok := instruction.(ssa.CallInstruction); ok {
		return call.Common().Args
	}
	return nil
}

// invoked reports whether an interface call in the application can reach fn.
func (flow *valueFlow) invoked(fn *ssa.Function) bool {
	if fn.Signature.Recv() == nil || len(fn.Params) == 0 {
		return false
	}
	for _, common := range flow.invokes[fn.Name()] {
		if iface, ok := common.Value.Type().Underlying().(*types.Interface); ok && types.Implements(fn.Params[0].Type(), iface) {
			return true
		}
	}
	return false
}

// slot names the storage an address denotes, so a load can find the stores that reach it.
func (flow *valueFlow) slot(address ssa.Value) (string, bool) {
	if result, ok := flow.slots[address]; ok {
		return result.key, result.known
	}
	result := &slotResult{}
	flow.slots[address] = result
	flow.resolving++
	defer func() { flow.resolving-- }()
	switch address := address.(type) {
	case *ssa.FieldAddr:
		base, known := flow.slot(address.X)
		result.key, result.known = fmt.Sprintf("%s.%d", base, address.Field), known
	case *ssa.IndexAddr:
		base, known := flow.slot(address.X)
		if index, ok := address.Index.(*ssa.Const); ok && index.Value != nil {
			result.key, result.known = base+"["+index.Value.ExactString()+"]", known
		}
	case *ssa.Global, *ssa.Alloc, *ssa.MakeMap, *ssa.Call, *ssa.Extract, *ssa.Const:
		result.key, result.known = fmt.Sprintf("%p", address), true
	default:
		if sources, ok := flow.sources(address); ok {
			var key string
			for _, source := range sources {
				current, known := flow.slot(source)
				if !known || key != "" && key != current {
					return "", false
				}
				key = current
			}
			result.key, result.known = key, key != ""
		} else {
			result.key, result.known = fmt.Sprintf("%p", address), true
		}
	}
	return result.key, result.known
}

// storesTo lists the stores to the place that an address of known slot names, or reports that one of
// the address's type can be to any place. The index waits until no slot is being resolved, because a
// slot that is has no key yet.
func (flow *valueFlow) storesTo(address ssa.Value, key string) ([]*ssa.Store, bool) {
	candidates, anywhere := flow.candidateStores, flow.storesAnywhere
	if flow.storesAt == nil && flow.resolving == 0 {
		flow.resolving++
		index := map[string][]*ssa.Store{}
		for _, store := range flow.stores {
			if other, known := flow.slot(store.Addr); known {
				index[other] = append(index[other], store)
			} else {
				anywhere = append(anywhere, store)
			}
		}
		flow.resolving--
		flow.storesAt, flow.storesAnywhere = index, anywhere
	}
	if flow.storesAt != nil {
		for _, store := range anywhere {
			if types.Identical(store.Addr.Type(), address.Type()) {
				return nil, false
			}
		}
		return flow.storesAt[key], true
	}
	var stores []*ssa.Store
	for _, store := range candidates(address) {
		other, known := flow.slot(store.Addr)
		if !known && types.Identical(store.Addr.Type(), address.Type()) {
			return nil, false
		}
		if known && other == key {
			stores = append(stores, store)
		}
	}
	return stores, true
}

func (flow *valueFlow) stored(address ssa.Value) ([]ssa.Value, bool) {
	if held, ok := flow.storedValues[address]; ok {
		return held.values, held.known
	}
	values, known := flow.readStored(address)
	if flow.resolving == 0 {
		flow.storedValues[address] = storedValue{slices.Clip(values), known}
	}
	return values, known
}

func (flow *valueFlow) readStored(address ssa.Value) ([]ssa.Value, bool) {
	if free, ok := address.(*ssa.FreeVar); ok {
		var values []ssa.Value
		for _, binding := range flow.captures(free) {
			part, known := flow.stored(binding)
			if !known {
				return nil, false
			}
			values = append(values, part...)
		}
		return values, len(values) != 0
	}
	if flow.addressEscapes(address, map[ssa.Value]bool{}) {
		return nil, false
	}
	stores, private := flow.privateStores(address)
	if !private {
		key, known := flow.slot(address)
		if !known {
			return nil, false
		}
		stores, known = flow.storesTo(address, key)
		if !known || flow.storedAround(address) {
			return nil, false
		}
	}
	var values []ssa.Value
	for _, store := range stores {
		values = append(values, store.Val)
	}
	return values, len(values) != 0
}

// privateStores lists the stores to a package's variable that has no parts, and whose address nothing
// takes. No store through another address can write it.
func (flow *valueFlow) privateStores(address ssa.Value) ([]*ssa.Store, bool) {
	global, ok := address.(*ssa.Global)
	if !ok || flow.escapedAddr[global] {
		return nil, false
	}
	switch global.Type().(*types.Pointer).Elem().Underlying().(type) {
	case *types.Struct, *types.Array:
		return nil, false
	}
	return flow.writes(global), true
}

// storedAround reports a store of a whole struct or array that the address is inside, which writes
// the address without naming it.
func (flow *valueFlow) storedAround(address ssa.Value) bool {
	for {
		switch inside := address.(type) {
		case *ssa.FieldAddr:
			address = inside.X
		case *ssa.IndexAddr:
			address = inside.X
		default:
			return false
		}
		if _, pointer := address.Type().Underlying().(*types.Pointer); !pointer {
			return false
		}
		key, known := flow.slot(address)
		if !known {
			return true
		}
		if stores, known := flow.storesTo(address, key); !known || len(stores) != 0 {
			return true
		}
	}
}

func (flow *valueFlow) sources(value ssa.Value) ([]ssa.Value, bool) {
	switch value := value.(type) {
	case *ssa.Phi:
		return value.Edges, true
	case *ssa.ChangeType:
		return []ssa.Value{value.X}, true
	case *ssa.Convert:
		return []ssa.Value{value.X}, textType(value.X.Type()) == textType(value.Type())
	case *ssa.ChangeInterface:
		return []ssa.Value{value.X}, true
	case *ssa.MakeInterface:
		return []ssa.Value{value.X}, true
	case *ssa.FreeVar:
		values := flow.captures(value)
		return values, len(values) != 0
	case *ssa.Parameter:
		return flow.parameters(value)
	case *ssa.UnOp:
		if value.Op == token.MUL {
			values, known := flow.stored(value.X)
			if known && textType(value.Type()) && !flow.initialized(value) {
				values = append(slices.Clip(values), ssa.NewConst(constant.MakeString(""), value.Type()))
			}
			return values, known
		}
	case *ssa.Call:
		return flow.returns(value.Common(), 0)
	case *ssa.Extract:
		if call, ok := value.Tuple.(*ssa.Call); ok {
			return flow.returns(call.Common(), value.Index)
		}
	}
	return nil, false
}

// initialized reports whether a store always runs before the load, so that the load never reads the
// zero value.
func (flow *valueFlow) initialized(load *ssa.UnOp) bool {
	if slices.ContainsFunc(flow.writes(load.X), func(store *ssa.Store) bool { return runsBefore(store, load) }) {
		return true
	}
	key, known := flow.slot(load.X)
	if !known {
		return false
	}
	stores, known := flow.storesTo(load.X, key)
	if !known {
		return false
	}
	return slices.ContainsFunc(stores, func(store *ssa.Store) bool { return runsBefore(store, load) })
}

// writes lists the stores whose address is this very value.
func (flow *valueFlow) writes(address ssa.Value) []*ssa.Store {
	if flow.storesOf == nil {
		flow.storesOf = map[ssa.Value][]*ssa.Store{}
		for _, store := range flow.stores {
			flow.storesOf[store.Addr] = append(flow.storesOf[store.Addr], store)
		}
	}
	return flow.storesOf[address]
}

// runsBefore reports a store that each run of the program makes before the load. Go sets a package
// variable that has an initializer before anything reads it.
func runsBefore(store *ssa.Store, load *ssa.UnOp) bool {
	if store.Parent() != load.Parent() {
		return store.Parent().Synthetic == "package initializer"
	}
	if store.Block() != load.Block() {
		return store.Block().Dominates(load.Block())
	}
	return slices.Index(store.Block().Instrs, ssa.Instruction(store)) < slices.Index(load.Block().Instrs, ssa.Instruction(load))
}

func (flow *valueFlow) returns(common *ssa.CallCommon, index int) ([]ssa.Value, bool) {
	if common.IsInvoke() {
		return nil, false
	}
	target := common.StaticCallee()
	if target == nil || !flow.isApplication(target) {
		return nil, false
	}
	var values []ssa.Value
	for _, block := range target.Blocks {
		for _, instruction := range block.Instrs {
			if returned, ok := instruction.(*ssa.Return); ok && index < len(returned.Results) {
				values = append(values, returned.Results[index])
			}
		}
	}
	return values, len(values) != 0
}

// texts is the finite set of strings value can hold, including concatenations of finite parts.
func (flow *valueFlow) texts(value ssa.Value, seen map[ssa.Value]bool) ([]string, bool) {
	if value == nil || seen[value] {
		return nil, false
	}
	seen[value] = true
	defer delete(seen, value)
	if text, ok := constantSQL(value); ok {
		return []string{text}, true
	}
	if load, ok := value.(*ssa.UnOp); ok && load.Op == token.MUL {
		if text, ok := flow.embedded[load.X]; ok {
			if flow.addressEscapes(load.X, map[ssa.Value]bool{}) {
				return nil, false
			}
			stored, hasStores := flow.stored(load.X)
			if !hasStores {
				return []string{text}, true
			}
			texts := []string{text}
			for _, source := range stored {
				part, known := flow.texts(source, seen)
				if !known {
					return nil, false
				}
				texts = append(texts, part...)
			}
			return sortedUnique(texts), true
		}
	}
	if binary, ok := value.(*ssa.BinOp); ok && binary.Op == token.ADD {
		left, known := flow.texts(binary.X, seen)
		if !known {
			return nil, false
		}
		right, known := flow.texts(binary.Y, seen)
		if !known || len(left)*len(right) > 64 {
			return nil, false
		}
		var texts []string
		for _, a := range left {
			for _, b := range right {
				texts = append(texts, a+b)
			}
		}
		return sortedUnique(texts), true
	}
	sources, known := flow.sources(value)
	if !known || len(sources) == 0 {
		return nil, false
	}
	var texts []string
	for _, source := range sources {
		part, known := flow.texts(source, seen)
		if !known {
			return nil, false
		}
		texts = append(texts, part...)
	}
	return sortedUnique(texts), true
}

func (flow *valueFlow) callees(value ssa.Value, seen map[ssa.Value]bool) ([]callable, bool) {
	if value == nil || seen[value] {
		return nil, false
	}
	seen[value] = true
	defer delete(seen, value)
	switch value := value.(type) {
	case *ssa.Function:
		return []callable{{function: value}}, true
	case *ssa.MakeClosure:
		fn, ok := value.Fn.(*ssa.Function)
		return []callable{{function: fn, bindings: value.Bindings}}, ok
	}
	sources, known := flow.sources(value)
	if !known || len(sources) == 0 {
		return nil, false
	}
	var result []callable
	for _, source := range sources {
		part, known := flow.callees(source, seen)
		if !known {
			return nil, false
		}
		result = append(result, part...)
	}
	return result, true
}

// identity names the value a handle was created as; a driver constructor's result is its own
// identity, and PgConn() keeps its connection's.
func (flow *valueFlow) identity(value ssa.Value, seen map[ssa.Value]bool) (ssa.Value, bool) {
	if value == nil || seen[value] {
		return nil, false
	}
	if held, ok := flow.identities[value]; ok {
		return held.values[0], held.known
	}
	identity, known := flow.readIdentity(value, seen)
	if len(seen) == 0 && flow.resolving == 0 {
		flow.identities[value] = storedValue{[]ssa.Value{identity}, known}
	}
	return identity, known
}

func (flow *valueFlow) readIdentity(value ssa.Value, seen map[ssa.Value]bool) (ssa.Value, bool) {
	seen[value] = true
	defer delete(seen, value)
	switch value := value.(type) {
	case *ssa.Call:
		if id, ok := driverCallee(value.Common()); ok {
			if id.Name == "PgConn" && len(value.Common().Args) != 0 {
				return flow.identity(value.Common().Args[0], seen)
			}
			return value, true
		}
	case *ssa.Extract:
		if call, ok := value.Tuple.(*ssa.Call); ok && value.Index == 0 {
			if _, ok := driverCallee(call.Common()); ok {
				return call, true
			}
		}
	}
	sources, follows := flow.sources(value)
	if !follows {
		return value, true
	}
	var identity ssa.Value
	for _, source := range sources {
		current, known := flow.identity(source, seen)
		if !known || identity != nil && identity != current {
			return nil, false
		}
		identity = current
	}
	return identity, identity != nil
}

func driverCallee(common *ssa.CallCommon) (PrimitiveFunction, bool) {
	callee := common.StaticCallee()
	if callee == nil {
		return PrimitiveFunction{}, false
	}
	obj, ok := callee.Object().(*types.Func)
	if !ok || obj.Pkg() == nil || !apiPackage(obj.Pkg().Path()) {
		return PrimitiveFunction{}, false
	}
	return inventoryFunction(obj), true
}

// elements reads, in order, a slice literal or variadic argument list built at one place. Besides
// the consumer that it is read for, each use of the slice must only read it.
func (flow *valueFlow) elements(value ssa.Value, consumer ssa.Instruction) ([]ssa.Value, bool) {
	for {
		change, ok := value.(*ssa.ChangeType)
		if !ok {
			break
		}
		value = change.X
	}
	if literal, ok := value.(*ssa.Const); ok && literal.IsNil() {
		return nil, true
	}
	slice, ok := value.(*ssa.Slice)
	if !ok || slice.Low != nil || slice.High != nil || !flow.keepsElements(slice, consumer) {
		return nil, false
	}
	pointer, ok := slice.X.Type().Underlying().(*types.Pointer)
	if !ok {
		return nil, false
	}
	array, ok := pointer.Elem().Underlying().(*types.Array)
	if !ok || array.Len() > 1024 {
		return nil, false
	}
	values := make([]ssa.Value, int(array.Len()))
	for _, store := range flow.indexStoresByBase[slice.X] {
		address, ok := store.Addr.(*ssa.IndexAddr)
		if !ok || address.X != slice.X {
			continue
		}
		index, ok := address.Index.(*ssa.Const)
		if !ok || index.Value == nil {
			return nil, false
		}
		i, ok := constant.Int64Val(index.Value)
		if !ok || i < 0 || i >= int64(len(values)) || values[i] != nil {
			return nil, false
		}
		values[i] = store.Val
	}
	if slices.Contains(values, nil) {
		return nil, false
	}
	return values, true
}

func (flow *valueFlow) keepsElements(slice ssa.Value, consumer ssa.Instruction) bool {
	for _, use := range *slice.Referrers() {
		if use != consumer && !flow.readsElements(use, slice, map[ssa.Value]bool{}) {
			return false
		}
	}
	return true
}

// readsElements reports a use of a list, or of a map, that neither writes its elements nor keeps
// the list where something else can.
func (flow *valueFlow) readsElements(use ssa.Instruction, list ssa.Value, open map[ssa.Value]bool) bool {
	each := func(value ssa.Value) bool {
		if open[value] {
			return true
		}
		open[value] = true
		return !slices.ContainsFunc(*value.Referrers(), func(use ssa.Instruction) bool { return !flow.readsElements(use, value, open) })
	}
	switch use := use.(type) {
	case *ssa.DebugRef, *ssa.Range, *ssa.Lookup:
		return true
	case *ssa.IndexAddr:
		return !slices.ContainsFunc(*use.Referrers(), func(element ssa.Instruction) bool {
			load, ok := element.(*ssa.UnOp)
			_, debug := element.(*ssa.DebugRef)
			return !debug && (!ok || load.Op != token.MUL)
		})
	case *ssa.Slice:
		return each(use)
	case *ssa.Phi:
		return each(use)
	case *ssa.ChangeType:
		return each(use)
	case *ssa.Call:
		arguments := use.Common().Args
		if builtin, ok := use.Common().Value.(*ssa.Builtin); ok {
			return builtin.Name() == "len" || builtin.Name() == "cap" || (builtin.Name() == "append" || builtin.Name() == "copy") && arguments[0] != list
		}
		target := use.Common().StaticCallee()
		if target == nil {
			return false
		}
		if flow.isApplication(target) && len(target.Blocks) != 0 {
			for index, argument := range arguments {
				if argument == list && !each(target.Params[index]) {
					return false
				}
			}
			return true
		}
		return onlyReads(libraryIdentity(target))
	}
	return false
}

// onlyReads names the library functions that write no element of a list that they are given.
func onlyReads(id PrimitiveFunction) bool {
	switch id.Package {
	case "strings":
		return id.Receiver == ""
	case "fmt":
		return !strings.Contains(strings.ToLower(id.Name), "scan")
	case "slices":
		return slices.Contains([]string{"Contains", "ContainsFunc", "Index", "IndexFunc", "Clone", "Equal", "BinarySearch", "Max", "Min"}, id.Name)
	}
	return apiPackage(id.Package)
}

func constantSQL(value ssa.Value) (string, bool) {
	literal, ok := value.(*ssa.Const)
	if !ok || literal.Value == nil || literal.Value.Kind() != constant.String {
		return "", false
	}
	return constant.StringVal(literal.Value), true
}
